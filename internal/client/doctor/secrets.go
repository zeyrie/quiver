package doctor

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
	"github.com/tailscale/hujson"

	"github.com/zeyrie/quiver/internal/client/fsx"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
	"github.com/zeyrie/quiver/internal/client/tomlguard"
)

// SecretFinding is where a plain-text secret seems to be. It never holds the value or any part of it.
type SecretFinding struct {
	File    string // absolute path
	KeyPath string // as walk builds it: keys joined with ".", array elements "#N"
	Kind    string // one of the Kind* constants below
}

// ConfigProblem is a config file that couldn't be scanned; Message is fixed text, never parser output (TOML and
// JSON parser errors can quote the offending line).
type ConfigProblem struct {
	File    string
	Message string
}

// ConfigFile is one agent config file and its format ("json" or "toml").
type ConfigFile struct {
	Path   string
	Format string
}

// Formats.
const (
	FormatJSON = "json"
	FormatTOML = "toml"
)

// Config problem messages (fixed text: never parser output).
const (
	ProblemUnreadable = "can't read it"
	ProblemNotRegular = "isn't a regular file; not scanned"
	ProblemNotJSON    = "isn't valid JSON"
	ProblemNotTOML    = "isn't valid TOML"
	ProblemTooLarge   = "is larger than 16 MiB; not scanned"
	ProblemTooDeep    = "is too deeply nested; not scanned"
)

// maxConfigSize is the largest agent config file doctor scans.
const maxConfigSize = 16 << 20

// maxKeyPathBytes bounds a key path in a finding.
const maxKeyPathBytes = 512

// Kind sentences: exported so tests and docs use the same text. No product or vendor names.
const ( // #nosec G101 -- these are messages about secrets, not credentials
	KindQuiverToken   = "looks like a quiver token" // #nosec G101 -- a message about a leaked token, not a credential
	KindAPIKey        = "looks like an API key"     // #nosec G101 -- a message about a leaked key, not a credential
	KindAccessToken   = "looks like an access token"
	KindCloudKey      = "looks like a cloud access key"
	KindPrivateKey    = "looks like a private key"
	KindBearerHeader  = "bearer token in a header value"
	KindBasicAuth     = "basic-auth credentials in a header value"
	KindURLCredential = "password in a URL"
	KindJWT           = "looks like a signed web token"
	KindURLQuery      = "secret in a URL query parameter"
	KindArgument      = "secret passed as a command-line argument"
	KindHighEntropy   = "high-entropy value in a secret-looking field"
)

// SecretFix is the fix text for a plain-text secret finding.
const SecretFix = "remove it from the file, keep it in an environment variable or a file reference instead, and rotate it"

// ConfigFiles lists the agent config files doctor scans (docs/06, "Editing config files"): OpenCode's
// opencode.json and opencode.jsonc (whichever exist), ~/.claude.json, ~/.claude/settings.json and
// ~/.codex/config.toml, each with its format.
func ConfigFiles(tp targetkit.Paths) []ConfigFile {
	var out []ConfigFile
	for _, f := range tp.OpenCodeConfigFiles() {
		out = append(out, ConfigFile{Path: f, Format: FormatJSON})
	}
	out = append(out,
		ConfigFile{Path: tp.ClaudeJSON(), Format: FormatJSON},
		ConfigFile{Path: filepath.Join(tp.ClaudeDir(), "settings.json"), Format: FormatJSON},
		ConfigFile{Path: filepath.Join(tp.CodexDir(), "config.toml"), Format: FormatTOML},
	)
	return out
}

// finding is one match while scanning: internal, so the value never leaves the scanner.
type finding struct {
	keyPath string
	kind    string
}

// ScanSecrets scans the config files for plain-text secrets. Missing files are skipped silently. A file that
// can't be read or parsed is a ConfigProblem with fixed text; the parser's error (which can quote the line) is
// never returned. Secret values live only in local variables here: findings hold the key path, never a value,
// a prefix, a suffix or a length. Output is sorted by file, then key path.
func ScanSecrets(files []ConfigFile) ([]SecretFinding, []ConfigProblem) {
	var found []SecretFinding
	var problems []ConfigProblem
	for _, cf := range files {
		raw, problem, present := readConfig(cf.Path)
		if !present {
			continue // missing
		}
		if problem != "" {
			problems = append(problems, ConfigProblem{File: cf.Path, Message: problem})
			continue
		}
		var fs []finding
		var problem2 string
		switch cf.Format {
		case FormatTOML:
			fs, problem2 = scanTOML(raw)
		default:
			fs, problem2 = scanJSON(raw)
		}
		if problem2 != "" {
			problems = append(problems, ConfigProblem{File: cf.Path, Message: problem2})
			continue
		}
		for _, f := range fs {
			found = append(found, SecretFinding{File: cf.Path, KeyPath: f.keyPath, Kind: f.kind})
		}
	}
	sort.SliceStable(found, func(i, j int) bool {
		if found[i].File != found[j].File {
			return found[i].File < found[j].File
		}
		return found[i].KeyPath < found[j].KeyPath
	})
	sort.SliceStable(problems, func(i, j int) bool { return problems[i].File < problems[j].File })
	return found, problems
}

// HasPlainTextSecret reports whether v, a parsed JSON or TOML value (one MCP server's table, say), holds a
// value the secrets check would report, by the same rules as ScanSecrets. It keeps nothing: the findings,
// which never hold values anyway, are dropped. JSON numbers (float64 after encoding/json, json.Number from
// doctor's decoder) are ignored by walk, so either decoding gives the same answer.
func HasPlainTextSecret(v any) bool {
	var out []finding
	walk(nil, v, &out)
	return len(out) > 0
}

// readConfig reads one config file, at most 16 MiB, through fsx.ReadRegular (a FIFO or device where a config
// file should be is refused without reading). present is false for a missing file; problem is a fixed
// ConfigProblem message when it can't be scanned. The data is returned only for scanning and isn't kept.
func readConfig(path string) (data []byte, problem string, present bool) {
	data, err := fsx.ReadRegular(path, maxConfigSize)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, "", false
	case errors.Is(err, fsx.ErrNotRegular):
		return nil, ProblemNotRegular, true
	case errors.Is(err, fsx.ErrTooLarge):
		return nil, ProblemTooLarge, true
	case err != nil:
		return nil, ProblemUnreadable, true
	}
	return data, "", true
}

// scanJSON parses a JSON or JSONC document (comments and trailing commas allowed) into a tree and walks it.
// It returns a fixed config problem message, or "" when the document was scanned. hujson stops at its own
// maximum depth, so deeply nested input fails to parse instead of recursing.
func scanJSON(data []byte) ([]finding, string) {
	// Fixed messages only: hujson's and encoding/json's errors can quote the input (a secret), so they are
	// discarded here.
	std, err := hujson.Standardize(data)
	if err != nil {
		return nil, ProblemNotJSON
	}
	dec := json.NewDecoder(bytes.NewReader(std))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, ProblemNotJSON
	}
	// Nothing but whitespace may follow the document.
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, ProblemNotJSON
	}
	var out []finding
	walk(nil, v, &out)
	return out, ""
}

// scanTOML parses a TOML document into a tree and walks it. A file with more open brackets than tomlguard
// allows isn't parsed (BurntSushi recurses per level and would crash on a million brackets).
func scanTOML(data []byte) ([]finding, string) {
	if tomlguard.TooDeep(data) {
		return nil, ProblemTooDeep
	}
	// Fixed messages only: BurntSushi's ParseError can quote the offending line, so it is discarded here.
	var doc map[string]any
	if _, err := toml.Decode(string(data), &doc); err != nil {
		return nil, ProblemNotTOML
	}
	var out []finding
	walk(nil, doc, &out)
	return out, ""
}

// walk visits every value in v, building its key path: object keys joined with ".", array elements "#N" (0-based,
// as in docs/06's a.#1.b). A key that is empty or contains ".", "#", whitespace or a quote is written with
// strconv.Quote. Maps are visited in sorted key order.
func walk(path []string, v any, out *[]finding) {
	switch val := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			walk(append(path, k), val[k], out)
		}
	case []any:
		for i, e := range val {
			walk(append(path, "#"+strconv.Itoa(i)), e, out)
		}
		walkArgs(path, val, out)
	case []string:
		for i, e := range val {
			walk(append(path, "#"+strconv.Itoa(i)), e, out)
		}
		items := make([]any, len(val))
		for i, s := range val {
			items[i] = s
		}
		walkArgs(path, items, out)
	case []map[string]any:
		for i, e := range val {
			walk(append(path, "#"+strconv.Itoa(i)), e, out)
		}
	case string:
		key := ""
		if len(path) > 0 {
			key = path[len(path)-1]
		}
		if kind, ok := classify(key, strings.TrimSpace(val)); ok {
			*out = append(*out, finding{keyPath: joinKeyPath(path), kind: kind})
		}
	}
}

// joinKeyPath joins the path segments as walk names them, truncating to 512 bytes on a rune boundary.
func joinKeyPath(path []string) string {
	var b strings.Builder
	for i, seg := range path {
		if i > 0 {
			b.WriteByte('.')
		}
		switch {
		case secretSegment(seg):
			// A key that is itself a secret (a token used as a key, a URL with a password, a secret query
			// parameter): its text never reaches a finding, the report or the output.
			seg = "<redacted>"
		case needsQuote(seg):
			seg = strconv.Quote(seg)
		}
		b.WriteString(seg)
	}
	return truncateBytes(b.String(), maxKeyPathBytes)
}

// secretSegment reports whether a key path segment is itself a secret: it matches a secret shape (including a
// URL with credentials and a signed web token), has a secret URL query parameter, or is a high-entropy value
// (a random token used as an object key).
func secretSegment(seg string) bool {
	if strings.HasPrefix(seg, "#") {
		return false // an array index
	}
	if kind, tok := matchShape(seg); kind != "" && tok != "" {
		return true
	}
	if _, ok := matchURLQuery(seg); ok {
		return true
	}
	return highEntropyEntitled("key", seg)
}

func needsQuote(seg string) bool {
	if seg == "" {
		return true
	}
	if strings.HasPrefix(seg, "#") { // array elements are "#N", never quoted (docs/06: a.#1.b)
		return false
	}
	for _, r := range seg {
		if r == '.' || r == '#' || r == '"' || r == '\'' || r == '`' || isSpace(r) {
			return true
		}
	}
	return false
}

func isSpace(r rune) bool { return unicode.IsSpace(r) }

// truncateBytes cuts s to at most n bytes without splitting a UTF-8 sequence (it drops an incomplete trailing
// sequence).
func truncateBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// Tilde shortens a path under home to ~/… for display and reports.
func Tilde(home, p string) string {
	if home != "" {
		if rel, err := filepath.Rel(home, p); err == nil && !strings.HasPrefix(rel, "..") {
			if rel == "." {
				return "~"
			}
			return "~/" + rel
		}
	}
	return p
}

// Reference prefixes and env-var references are never secrets: quiver's own {file:…} and {env:…} refs, ${…}
// expansion, and a bare $NAME.
var envRef = func(value string) bool {
	if len(value) < 2 || value[0] != '$' {
		return false
	}
	first := true
	for _, r := range value[1:] {
		if first {
			first = false
			if r != '_' && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') {
				return false
			}
			continue
		}
		if r != '_' && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return false
		}
	}
	return !first
}

// placeholderWords make a value a placeholder rather than a secret.
var placeholderWords = []string{"your", "example", "changeme", "placeholder", "xxxx", "replace", "<", ">"}

// isReference reports whether value is a reference to a secret elsewhere rather than a secret: quiver's own
// {file:…} and {env:…}, ${…} expansion, or a bare $NAME.
func isReference(value string) bool {
	return strings.Contains(value, "{file:") || strings.Contains(value, "{env:") || strings.Contains(value, "${") || envRef(value)
}

// isPlaceholder reports whether s looks like a placeholder rather than a secret: fewer than 6 distinct
// characters, one of placeholderWords, or angle brackets.
func isPlaceholder(s string) bool {
	if distinct(s) < 6 || strings.ContainsAny(s, "<>") {
		return true
	}
	lower := strings.ToLower(s)
	for _, w := range placeholderWords {
		if strings.Contains(lower, w) {
			return true
		}
	}
	return false
}

// likelyEnvName reports whether value reads as an environment variable name (MY_SERVICE_TOKEN) rather than a
// value: envName's shape, and an underscore or fewer than 24 characters. A long all-caps value with no
// underscore (40 characters of upper-case base32, say) is random text, not a name, and is still checked.
func likelyEnvName(value string) bool {
	return envName(value) && (strings.Contains(value, "_") || len(value) < 24)
}

// envName is an environment variable NAME (not a value): ^[A-Z][A-Z0-9_]*$.
func envName(value string) bool {
	if value == "" {
		return false
	}
	for i, r := range value {
		if i == 0 {
			if r < 'A' || r > 'Z' {
				return false
			}
			continue
		}
		if r != '_' && (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// secretField matches normalised key names that usually hold a credential.
var secretFieldWords = []string{"token", "secret", "password", "passwd", "passphrase", "apikey", "accesskey", "privatekey", "authorization", "credential", "bearer"}

// hashKeyWords are last key words whose values name a hash, id or revision rather than a secret: values under
// them are never reported by the entropy rule, and such a key doesn't make a value secret by itself. Only the
// last word counts: token_id and tokenHash don't, token_valid and api_key_valid do.
var hashKeyWords = map[string]bool{
	"hash": true, "digest": true, "commit": true, "checksum": true, "sha": true, "sha1": true, "sha256": true,
	"sha512": true, "id": true, "uuid": true, "etag": true, "rev": true, "revision": true,
}

// lastKeyWord is the lower-cased last word of key (keyWords), or "".
func lastKeyWord(key string) string {
	words := keyWords(key)
	if len(words) == 0 {
		return ""
	}
	return strings.ToLower(words[len(words)-1])
}

// hashKey reports whether key's last word is a hash/id word (hashKeyWords).
func hashKey(key string) bool { return hashKeyWords[lastKeyWord(key)] }

// secretKey reports whether key (the last object key the value is under) looks like it holds a credential:
// lower-case, with "_", "-" and "." removed, it contains a secret word, or one of its words (split at
// separators and camelCase boundaries) is "key" (key, apiKey, api_key, x-api-key, signingKey: not monkey,
// hotkey, keyboard or keymap). Keys whose last word is a hash/id word (token_id, tokenHash, api_key_sha256)
// and keys naming a public key never hold a private secret.
func secretKey(key string) bool {
	k := strings.NewReplacer("_", "", "-", "", ".", "").Replace(strings.ToLower(key))
	if k == "pubkey" || (strings.HasPrefix(k, "public") && strings.HasSuffix(k, "key")) {
		return false
	}
	if hashKey(key) {
		return false
	}
	for _, w := range secretFieldWords {
		if strings.Contains(k, w) {
			return true
		}
	}
	for _, w := range keyWords(key) {
		if strings.EqualFold(w, "key") {
			return true
		}
	}
	return false
}

// keyWords splits a raw key into words at "_", "-", ".", whitespace and camelCase boundaries (apiKey → api,
// Key; APIKey → API, Key; x-api-key → x, api, key).
func keyWords(key string) []string {
	var words []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			words = append(words, string(cur))
			cur = cur[:0]
		}
	}
	rs := []rune(key)
	for i, r := range rs {
		if r == '_' || r == '-' || r == '.' || unicode.IsSpace(r) {
			flush()
			continue
		}
		if unicode.IsUpper(r) && len(cur) > 0 {
			prev := rs[i-1]
			nextLower := i+1 < len(rs) && unicode.IsLower(rs[i+1])
			if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextLower) {
				flush()
			}
		}
		cur = append(cur, r)
	}
	flush()
	return words
}

// classify decides whether a trimmed value under key is a plain-text secret, and which kind.
func classify(key, value string) (kind string, ok bool) {
	// 1. References are never secrets.
	if isReference(value) {
		return "", false
	}
	// 2. Known shapes, any key, first shape whose token passes the placeholder (sk-xxxxxxxx…,
	// sk-your-key-here-xxxx…) and reference (Bearer $MY_TOKEN) checks wins.
	if kind, _ := matchShape(value); kind != "" {
		return kind, true
	}
	// 2b. A secret in a URL query parameter.
	if _, ok := matchURLQuery(value); ok {
		return KindURLQuery, true
	}
	// 3. High entropy in a secret-looking field.
	if secretKey(key) && highEntropyEntitled(key, value) {
		return KindHighEntropy, true
	}
	return "", false
}

// shape is one pattern for a known token format. The whole match is the value's token part; for the shapes
// whose regex carries a boundary or a prefix outside the token (a URL, a header), tokenGroup says which group
// counts for the distinct-character check (-1: the whole match).
type shape struct {
	kind   string
	re     *regexp.Regexp
	group  int
	prefix string // literal prefix the regex needs, to skip the regex when it isn't there
}

var shapes = []shape{
	{KindQuiverToken, regexp.MustCompile(`(?:^|[^A-Za-z0-9])qv_(?:dev|pat|mcp)_[A-Za-z2-7]{32,}`), 0, "qv_"},
	{KindAPIKey, regexp.MustCompile(`(?:^|[^A-Za-z0-9])sk-[A-Za-z0-9_-]{20,}`), 0, "sk-"},
	{KindAPIKey, regexp.MustCompile(`(?:^|[^A-Za-z0-9])AIza[0-9A-Za-z_-]{35}`), 0, "AIza"},
	{KindAccessToken, regexp.MustCompile(`(?:^|[^A-Za-z0-9])gh[pousr]_[A-Za-z0-9]{30,}`), 0, "gh"},
	{KindAccessToken, regexp.MustCompile(`github_pat_[A-Za-z0-9_]{30,}`), 0, "github_pat_"},
	{KindAccessToken, regexp.MustCompile(`(?:^|[^A-Za-z0-9])xox[abposr]-[A-Za-z0-9-]{10,}`), 0, "xox"},
	{KindAccessToken, regexp.MustCompile(`(?:^|[^A-Za-z0-9])glpat-[A-Za-z0-9_-]{20,}`), 0, "glpat-"},
	{KindCloudKey, regexp.MustCompile(`(?:^|[^A-Z0-9])(?:AKIA|ASIA)[0-9A-Z]{16}(?:[^A-Z0-9]|$)`), -1, ""},
	{KindPrivateKey, regexp.MustCompile(`-----BEGIN (?:[A-Z]+ )*PRIVATE KEY-----`), -1, "-----BEGIN "},
	{KindBearerHeader, regexp.MustCompile(`(?i)^bearer\s+(\S{16,})$`), 1, ""},
	{KindBasicAuth, regexp.MustCompile(`(?i)^basic\s+([A-Za-z0-9+/=]{16,})$`), 1, ""},
	{KindURLCredential, regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^/\s:@]+:([^/\s@]+)@`), 1, "://"},
	{KindJWT, regexp.MustCompile(`(?:^|[^A-Za-z0-9_-])eyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`), 0, "eyJ"},
}

// urlQueryParam matches a URL query parameter whose name is usually a credential.
var urlQueryParam = regexp.MustCompile(`[?&](?:api[_-]?key|access[_-]?token|token|key|secret|password|sig)=([^&#\s]+)`)

// matchURLQuery returns the value of the first secret URL query parameter in value that isn't a reference or
// placeholder and is at least 8 characters long.
func matchURLQuery(value string) (string, bool) {
	if !strings.Contains(value, "?") && !strings.Contains(value, "&") {
		return "", false
	}
	for _, m := range urlQueryParam.FindAllStringSubmatch(value, -1) {
		v := m[1]
		if len(v) >= 8 && !isReference(v) && !isPlaceholder(v) {
			return v, true
		}
	}
	return "", false
}

// argFlag matches a command-line flag whose name is usually a credential.
var argFlag = regexp.MustCompile(`(?i)^--?(api[-_]?key|access[-_]?token|auth[-_]?token|token|password|passwd|secret|client[-_]?secret|key)$`)

// argFlagValue matches --name=VALUE for such a flag and captures VALUE.
var argFlagValue = regexp.MustCompile(`(?i)^--?(?:api[-_]?key|access[-_]?token|auth[-_]?token|token|password|passwd|secret|client[-_]?secret|key)=(.+)$`)

// argumentSecret reports whether a value passed to a credential-named command-line flag is a secret: at least
// 8 characters, not a reference, not an environment variable name and not a placeholder.
func argumentSecret(value string) bool {
	value = strings.TrimSpace(value)
	return len(value) >= 8 && !isReference(value) && !likelyEnvName(value) && !isPlaceholder(value)
}

// walkArgs reports credential-named command-line arguments in an array of any element types: the value after
// a flag (--token VALUE, --key VALUE) and the value of --token=VALUE. A non-string in a flag's value position
// (or in the flag's position) yields nothing. The finding's key path is the array element holding the value
// (…args.#3). One finding per key path: when the element holding the value is itself classified as a secret
// (its own kind, e.g. an API key or a signed web token), the argument rule adds nothing for it.
func walkArgs(path []string, items []any, out *[]finding) {
	classified := func(v string) bool {
		_, ok := classify("", strings.TrimSpace(v))
		return ok
	}
	add := func(i int) {
		*out = append(*out, finding{keyPath: joinKeyPath(append(append([]string(nil), path...), "#"+strconv.Itoa(i))), kind: KindArgument})
	}
	for i, raw := range items {
		item, ok := raw.(string)
		if !ok {
			continue
		}
		if m := argFlagValue.FindStringSubmatch(item); m != nil {
			if argumentSecret(m[1]) && !classified(item) && !classified(m[1]) {
				add(i)
			}
			continue
		}
		if argFlag.MatchString(item) && i+1 < len(items) {
			next, ok := items[i+1].(string)
			if ok && argumentSecret(next) && !classified(next) {
				add(i + 1)
			}
		}
	}
}

// matchShape returns the kind and token part of the first match of the first shape (in shape order, then
// position) whose token isn't a placeholder or a reference: a value whose earlier match is a placeholder
// (sk-REPLACE_ME_xxxx…, sk-your-key-here-xxxx…) or reference can still match a later occurrence or shape (a
// real token after it).
func matchShape(value string) (kind, token string) {
	for _, s := range shapes {
		if s.prefix != "" && !containsFold(value, s.prefix) {
			continue
		}
		for _, m := range s.re.FindAllStringSubmatch(value, -1) {
			if s.group == -1 {
				token = m[0]
			} else {
				token = m[s.group]
			}
			if token == "" || isReference(token) || isPlaceholder(token) {
				continue
			}
			return s.kind, token
		}
	}
	return "", ""
}

// containsFold is strings.Contains ignoring case.
func containsFold(s, sub string) bool {
	if sub == "" {
		return true
	}
	ls, lsub := strings.ToLower(s), strings.ToLower(sub)
	return strings.Contains(ls, lsub)
}

// distinct counts the distinct characters in s.
func distinct(s string) int {
	seen := map[rune]bool{}
	for _, r := range s {
		seen[r] = true
	}
	return len(seen)
}

// uuidValue and hexValue are values that look random but name things (a UUID, a hash or commit id), so the
// entropy rule skips them.
var (
	uuidValue = regexp.MustCompile(`^[0-9a-fA-F]{8}-([0-9a-fA-F]{4}-){3}[0-9a-fA-F]{12}$`)
	hexValue  = regexp.MustCompile(`^[0-9a-f]+$`)
)

// hexEntropy is the entropy a lower-case hex value under a secret-looking key needs (see highEntropyEntitled).
const hexEntropy = 2.5

// highEntropyEntitled reports whether value could be a high-entropy secret in a secret-looking field under
// key. Every value needs: length ≥ 20, no whitespace, no "://", not a path ("/", "~/", "./"), not an env var
// name, at least 6 distinct characters, not a placeholder, no angle brackets.
//
// A UUID or a pure lower-case hex value is a finding only under a secret-looking key whose last word isn't a
// hash/id word (hashKey): under commit_sha, request_id or token_id it's a hash or id (not a finding), while
// under api_key or token it is. A UUID then counts as a finding directly (its punctuation can keep the
// character entropy below 3.5); lower-case hex counts as having its two character classes (lower, digit) and
// needs Shannon entropy ≥ 2.5 bits per character (hexEntropy): hex tops out at 4 bits; a random 32-character
// hex key measures about 3.66 on average, under 3.5 often and under 3.0 about 7 times in 100,000 (lowest 2.78 in
// 300,000 samples), so a higher bar misses real keys. Placeholders such as 0000… or deadbeef… still fail the
// distinct-character rule. A value of digits only is a number, not hex, and takes the general rule.
// Any other value needs at least 2 of lower/upper/digit and Shannon entropy ≥ 3.5 bits per character.
func highEntropyEntitled(key, value string) bool {
	if len(value) < 20 {
		return false
	}
	for _, r := range value {
		if unicode.IsSpace(r) {
			return false
		}
	}
	if strings.Contains(value, "://") || strings.HasPrefix(value, "/") || strings.HasPrefix(value, "~/") || strings.HasPrefix(value, "./") {
		return false
	}
	if likelyEnvName(value) || distinct(value) < 6 {
		return false
	}
	lower := strings.ToLower(value)
	for _, w := range placeholderWords {
		if strings.Contains(lower, w) {
			return false
		}
	}
	for _, r := range value {
		if r == '<' || r == '>' {
			return false
		}
	}
	if uuidValue.MatchString(value) {
		return !hashKey(key)
	}
	// Hex with at least one letter: all digits is a number (1234…), left to the general rule below.
	if hexValue.MatchString(value) && strings.ContainsAny(value, "abcdef") {
		return !hashKey(key) && entropy(value) >= hexEntropy
	}
	var hasLower, hasUpper, hasDigit bool
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z':
			hasLower = true
		case r >= 'A' && r <= 'Z':
			hasUpper = true
		case r >= '0' && r <= '9':
			hasDigit = true
		}
	}
	classes := 0
	for _, b := range []bool{hasLower, hasUpper, hasDigit} {
		if b {
			classes++
		}
	}
	if classes < 2 {
		return false
	}
	return entropy(value) >= 3.5
}

// entropy is the Shannon entropy of s in bits per character.
func entropy(s string) float64 {
	rs := []rune(s)
	if len(rs) == 0 {
		return 0
	}
	counts := map[rune]int{}
	for _, r := range rs {
		counts[r]++
	}
	n := float64(len(rs))
	h := 0.0
	for _, c := range counts {
		p := float64(c) / n
		h -= p * math.Log2(p)
	}
	return h
}

// SecretsCheck builds the secrets check from the scan results: a problem plain_text_secret per finding and a
// warn unreadable_config per problem. home is used to shorten paths to ~/…
func SecretsCheck(home string, found []SecretFinding, problems []ConfigProblem) Check {
	c := newCheck(CheckSecrets, "")
	for _, p := range problems {
		c.add(Finding{Status: StatusWarn, Kind: KindUnreadableConfig, Path: Tilde(home, p.File), Message: p.Message})
	}
	files := map[string]bool{}
	for _, f := range found {
		files[f.File] = true
		c.add(Finding{Status: StatusProblem, Kind: KindPlainTextSecret, Path: Tilde(home, f.File), KeyPath: f.KeyPath,
			Message: f.Kind, Fix: SecretFix})
	}
	switch {
	case len(found) > 0:
		c.Summary = fmt.Sprintf("%s found in %s", Plural(len(found), "plain-text secret", "plain-text secrets"), Plural(len(files), "file", "files"))
	case len(problems) > 0:
		c.Summary = Plural(len(problems), "agent config file couldn't be scanned", "agent config files couldn't be scanned")
	default:
		c.Summary = "no plain-text secrets found in the agent config files"
	}
	return c
}
