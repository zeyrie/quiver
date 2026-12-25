package doctor

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zeyrie/quiver/internal/client/clienttest"
	"github.com/zeyrie/quiver/internal/client/targets/targetkit"
)

// TestClassify: the secret-scan rules. Real-looking values are generated at run time.
func TestClassify(t *testing.T) {
	// The token part's random text is at least 8 bytes; the leak test uses the same windows.
	apiKey := "sk-" + randText(40)
	projKey := "sk-proj-" + randText(40)
	providerKey := "AIza" + randText(35)
	ghToken := "ghp_" + randText(36)
	fineGrainedToken := "github_pat_" + randText(40)
	chatToken := "xoxb-" + randText(30)
	glpat := "glpat-" + randText(30)
	cloudKey := "AKIA" + strings.ToUpper(randText(16))
	quiverDev := "qv_dev_" + randBase32(52)
	quiverPat := "qv_pat_" + randBase32(52)
	quiverMCP := "qv_mcp_" + randBase32(52)
	bearerTok := randText(32)
	basicCred := randBase64(24)
	urlPass := randText(20)

	pos := []struct {
		name, key, value, want string
	}{
		{"quiver dev token", "machine_token", quiverDev, KindQuiverToken},
		{"quiver pat", "anything", quiverPat, KindQuiverToken},
		{"quiver mcp (reserved)", "x", quiverMCP, KindQuiverToken},
		{"api key", "apiKey", apiKey, KindAPIKey},
		{"project api key", "x", projKey, KindAPIKey},
		{"provider api key", "key", providerKey, KindAPIKey},
		{"provider access token", "token", ghToken, KindAccessToken},
		{"fine-grained access token", "token", fineGrainedToken, KindAccessToken},
		{"chat platform token", "token", chatToken, KindAccessToken},
		{"glpat", "x", glpat, KindAccessToken},
		{"cloud key", "CLOUD_ACCESS_KEY_ID", cloudKey, KindCloudKey},
		{"private key header", "sshKey", "-----BEGIN RSA PRIVATE KEY-----", KindPrivateKey},
		{"private key openssh", "x", "-----BEGIN OPENSSH PRIVATE KEY-----", KindPrivateKey},
		{"bearer header", "Authorization", "Bearer " + bearerTok, KindBearerHeader},
		{"basic header", "Authorization", "Basic " + basicCred, KindBasicAuth},
		{"url credentials", "url", "https://user:" + urlPass + "@host.example/x", KindURLCredential},
		{"high entropy API_KEY", "API_KEY", randText(32), KindHighEntropy},
		{"high entropy apiKey", "apiKey", randText(32), KindHighEntropy},
		{"high entropy client_secret", "client_secret", randText(32), KindHighEntropy},
		{"high entropy password", "password", randText(24), KindHighEntropy},
		{"high entropy Authorization", "Authorization", randText(32), KindHighEntropy},
		{"high entropy NOTES_TOKEN", "NOTES_TOKEN", randText(32), KindHighEntropy},
		{"shape wins over entropy", "client_secret", apiKey, KindAPIKey},
	}
	for _, tc := range pos {
		got, ok := classify(tc.key, tc.value)
		if !ok || got != tc.want {
			t.Errorf("classify(%q, <%d chars>) = %q, %v; want %q, true", tc.key, len(tc.value), got, ok, tc.want)
		}
	}

	neg := []struct {
		name, key, value string
	}{
		{"file ref", "NOTES_TOKEN", "{file:~/.local/share/quiver/secrets/hub}"},
		{"bearer file ref", "Authorization", "Bearer {file:~/.local/share/quiver/secrets/hub}"},
		{"env ref braced", "token", "${GITHUB_TOKEN}"},
		{"env ref bare", "token", "$TOKEN"},
		{"env ref function", "token", "{env:API_KEY}"},
		{"angle placeholder", "token", "<your-api-key>"},
		{"uppercase placeholder", "token", "YOUR_API_KEY_HERE"},
		{"changeme", "password", "changeme"},
		{"sk placeholder", "key", "sk-xxxxxxxxxxxxxxxxxxxxxxxx"},
		{"short value", "token", "abc123"},
		{"random hex under commit", "commit", randHex(40)},
		{"plain URL under token_url", "token_url", "https://auth.example.com/oauth/token"},
		{"env var name", "bearer_token_env_var", "HUB_PERSONAL_ACCESS_TOKEN"},
		{"kebab-case description", "token", "this-is-a-long-description-text"},
		{"helper command", "headersHelper", "quiver mcp headers hub"},
		{"number", "token", "1234567890123456789012"},
		{"bool", "token", "true"},
		{"path value", "token", "/usr/local/bin/something-long-here"},
		{"tilde path", "token", "~/.config/some-long-tool-name/config"},
		{"relative path", "token", "./some-long-relative-tool-name"},
		{"your token placeholder", "token", "your-token-goes-here-123"},
	}
	for _, tc := range neg {
		if kind, ok := classify(tc.key, tc.value); ok {
			t.Errorf("%s: classify(%q, %q) = %q, want no finding", tc.name, tc.key, tc.value, kind)
		}
	}
}

// TestScanSecretsFiles: real config files in a sandbox, each format and key path shape, and the fixed problem
// messages (no parser text, no secret).
func TestScanSecretsFiles(t *testing.T) {
	sb := clienttest.New(t)
	tp := targetkit.For(sb.Paths)
	ocFile := filepath.Join(tp.OpenCodeConfigDir(), "opencode.jsonc")
	ocSecretA := "sk-" + randText(40)
	ocSecretB := randText(32)
	claudeJSON := tp.ClaudeJSON()
	claudeSecretA := "ghp_" + randText(36)
	claudeSecretB := "Bearer " + randText(32)
	settings := filepath.Join(tp.ClaudeDir(), "settings.json")
	codex := filepath.Join(tp.CodexDir(), "config.toml")
	codexSecretA := "sk-" + randText(40)
	codexSecretB := "glpat-" + randText(30)
	codexSecretC := randText(32)
	codexSecretD := "Bearer " + randText(32)
	codexSecretE := "xoxb-" + randText(30)
	codexSecretF := "Bearer " + randText(32)

	sb.WriteFile(t, ocFile, `// the user's config
{
  "mcp": {
    "notes": {"type": "local", "environment": {"NOTES_TOKEN": "`+ocSecretA+`", "PLAIN": "hello"},},
    "servers": {"hub": {"type": "remote", "headers": {"Authorization": "Bearer `+ocSecretB+`"}}},
    "safe": {"type": "remote", "url": "https://docs.example/mcp"},
  },
}
`)
	sb.WriteFile(t, claudeJSON, `{
  "mcpServers": {
    "x": {"env": {"Y": "`+claudeSecretA+`"}, "args": ["plain", {"Authorization": "`+claudeSecretB+`"}]}
  }
}
`)
	sb.WriteFile(t, settings, `{"env": {"Z": "-----BEGIN EC PRIVATE KEY-----", "API_KEY_A": "$API_KEY_A"}}`)
	sb.WriteFile(t, codex, `
model = "gpt"

[mcp_servers.x.env]
X_TOKEN = "`+codexSecretA+`"
SAFE = "{file:~/.local/share/quiver/secrets/x}"

[[mcp_servers.y.headers]]
Authorization = "`+codexSecretD+`"

[[mcp_servers.y.args]]
token = "`+codexSecretB+`"
other = "`+codexSecretC+`"

[[mcp_servers.y.args]]
token = "`+codexSecretE+`"
other = "`+codexSecretF+`"
`)

	found, problems := ScanSecrets(ConfigFiles(tp))
	if len(problems) != 0 {
		t.Fatalf("problems = %+v, want none", problems)
	}
	type want struct{ file, key, kind string }
	wants := []want{
		{ocFile, "mcp.notes.environment.NOTES_TOKEN", KindAPIKey},
		{ocFile, "mcp.servers.hub.headers.Authorization", KindBearerHeader},
		{claudeJSON, "mcpServers.x.args.#1.Authorization", KindBearerHeader},
		{claudeJSON, "mcpServers.x.env.Y", KindAccessToken},
		{settings, "env.Z", KindPrivateKey},
		{codex, "mcp_servers.x.env.X_TOKEN", KindAPIKey},
		{codex, "mcp_servers.y.args.#0.token", KindAccessToken},
		{codex, "mcp_servers.y.args.#1.other", KindBearerHeader},
		{codex, "mcp_servers.y.args.#1.token", KindAccessToken},
		{codex, "mcp_servers.y.headers.#0.Authorization", KindBearerHeader},
	}
	if len(found) != len(wants) {
		t.Fatalf("found %d: %+v\nwant %d", len(found), found, len(wants))
	}
	byFileKey := map[string]SecretFinding{}
	for _, f := range found {
		byFileKey[f.File+"\x00"+f.KeyPath] = f
	}
	for _, w := range wants {
		f, ok := byFileKey[w.file+"\x00"+w.key]
		if !ok {
			t.Errorf("missing finding %s %s", w.file, w.key)
			continue
		}
		if f.Kind != w.kind {
			t.Errorf("%s %s kind = %q, want %q", w.file, w.key, f.Kind, w.kind)
		}
	}

	// A malformed JSON file and a malformed TOML file: fixed messages, and the secret in them appears nowhere in
	// the problem (parser errors can quote the line).
	badJSON := filepath.Join(tp.ClaudeDir(), "settings.json")
	sb.WriteFile(t, badJSON, `{"env": {"API_KEY": "`+ocSecretA+`" "broken"}`)
	badTOML := filepath.Join(tp.CodexDir(), "config.toml")
	sb.WriteFile(t, badTOML, "[mcp_servers.x]\ntoken = \"`+codexSecretA+`\"\nbroken = \n")
	_, problems = ScanSecrets(ConfigFiles(tp))
	got := map[string]string{}
	for _, p := range problems {
		got[p.File] = p.Message
		if strings.Contains(p.Message, ocSecretA) || strings.Contains(p.Message, codexSecretA) || strings.Contains(p.Message, "broken") {
			t.Errorf("problem message leaks: %q", p.Message)
		}
	}
	if len(problems) != 2 {
		t.Fatalf("problems = %+v, want 2 (the malformed JSON and TOML files)", problems)
	}
	if got[badJSON] != ProblemNotJSON {
		t.Errorf("bad JSON message = %q, want %q", got[badJSON], ProblemNotJSON)
	}
	if got[badTOML] != ProblemNotTOML {
		t.Errorf("bad TOML message = %q, want %q", got[badTOML], ProblemNotTOML)
	}

	// Too large: not scanned.
	big := filepath.Join(tp.ClaudeDir(), "settings.json")
	sb.WriteFile(t, big, `{"x":"`+strings.Repeat("a", 16<<20+10)+`"}`)
	_, problems = ScanSecrets(ConfigFiles(tp))
	got = map[string]string{}
	for _, p := range problems {
		got[p.File] = p.Message
	}
	if got[big] != ProblemTooLarge {
		t.Errorf("big file message = %q, want %q", got[big], ProblemTooLarge)
	}

	// A missing file is skipped silently.
	if _, problems := ScanSecrets([]ConfigFile{{Path: filepath.Join(sb.Root, "nope.json"), Format: FormatJSON}}); len(problems) != 0 {
		t.Errorf("missing file problems = %+v, want none", problems)
	}
}

// secretFixture is the set of generated fake secrets of every kind, written into the config files of a
// sandbox, with the expected findings.
type secretFixture struct {
	secrets []secretValue
	found   []SecretFinding
}

// secretValue is a generated fake secret and its random part (the part the leak checks look for).
type secretValue struct {
	value  string
	random string
}

// writeSecretFixture writes a generated fake secret of every kind into the five config files of tp. suffix is
// the distinctive random tail of every value's random part (e.g. 24 upper-case base32 characters), so a 4-byte
// window of it can be looked for in the outputs.
func writeSecretFixture(t *testing.T, sb *clienttest.Sandbox, tp targetkit.Paths, suffix string) secretFixture {
	t.Helper()
	// randPart is the random part with the distinctive suffix at the end.
	randPart := func(n int) string {
		if n <= len(suffix) {
			return suffix[len(suffix)-n:]
		}
		return neutralDraw(func() string { return randText(n-len(suffix)) + suffix })
	}
	pemLine := randPart(64)
	qToken := neutralDraw(func() string { return randBase32(52-len(suffix)) + suffix })
	// Every value is built from one randPart, so the random part the leak check looks for is the one in the file.
	sk1, sk2, gh, ghp, xox, glp := randPart(40), randPart(35), randPart(36), randPart(40), randPart(30), randPart(30)
	ak := strings.ToUpper(randPart(16))
	bearer, basic, urlPass, query, jwtA, jwtB, jwtC := randPart(32), randPart(24), randPart(20), randPart(24), randPart(16), randPart(16), randPart(24)
	// Lower-case first letter, like arg1 and arg2: the value never reads as an environment variable name.
	hi := neutralDraw(func() string { return "h" + randPart(39) })
	// Lower-case first letter so neither is all-caps (an environment variable name to the argument rule).
	arg1 := neutralDraw(func() string { return "a" + randText(15) + suffix })
	arg2 := neutralDraw(func() string { return "b" + randText(15) + suffix })
	secrets := []secretValue{
		{"qv_dev_" + qToken, qToken},
		{"sk-proj-" + sk1, sk1},
		{"AIza" + sk2, sk2},
		{"ghp_" + gh, gh},
		{"github_pat_" + ghp, ghp},
		{"xoxb-" + xox, xox},
		{"glpat-" + glp, glp},
		{"AKIA" + ak, ak},
		{"-----BEGIN RSA PRIVATE KEY-----\n" + pemLine + "\n" + pemLine + "\n-----END RSA PRIVATE KEY-----\n", pemLine},
		{"Bearer " + bearer, bearer},
		{"Basic " + basic, basic},
		{"https://user:" + urlPass + "@host.example/x", urlPass},
		{hi, hi},
		{"https://example.com/cb?token=" + query, query},
		{"eyJ" + jwtA + ".eyJ" + jwtB + "." + jwtC, jwtC},
		{arg1, arg1},
		{arg2, arg2},
	}
	v := func(i int) string { return secrets[i].value }
	ocJSON := filepath.Join(tp.OpenCodeConfigDir(), "opencode.json")
	ocJSONC := filepath.Join(tp.OpenCodeConfigDir(), "opencode.jsonc")
	claudeJSON := tp.ClaudeJSON()
	settings := filepath.Join(tp.ClaudeDir(), "settings.json")
	codex := filepath.Join(tp.CodexDir(), "config.toml")
	sb.WriteFile(t, ocJSON, `{"command":["npx","-y","srv","--api-key","`+v(15)+`","--token=`+v(16)+`"],"mcp":{"a":{"environment":{"NOTES_TOKEN":"`+v(1)+`"}},"b":{"headers":{"Authorization":"`+v(9)+`"}}}}`)
	sb.WriteFile(t, ocJSONC, `{"mcp":{"c":{"environment":{"TOKEN":"`+v(0)+`"}}},"k":"`+v(2)+`","u":"`+v(13)+`"}`)
	sb.WriteFile(t, claudeJSON, `{"mcpServers":{"x":{"env":{"Y":"`+v(3)+`"},"Authorization":"`+v(12)+`"}}}`)
	sb.WriteFile(t, settings, `{"env":{"Z":"`+v(4)+`","H":"`+v(10)+`"},"jwt":"`+v(14)+`"}`)
	sb.WriteFile(t, codex, "[a]\nu = \""+v(5)+"\"\nv = \""+v(6)+"\"\nk = "+"'''"+v(8)+"'''"+"\ndsn = \""+v(11)+"\"\ncloud = \""+v(7)+"\"\n")
	want := []SecretFinding{
		{claudeJSON, "mcpServers.x.Authorization", KindHighEntropy},
		{claudeJSON, "mcpServers.x.env.Y", KindAccessToken},
		{settings, "env.H", KindBasicAuth},
		{settings, "env.Z", KindAccessToken},
		{settings, "jwt", KindJWT},
		{codex, "a.cloud", KindCloudKey},
		{codex, "a.dsn", KindURLCredential},
		{codex, "a.k", KindPrivateKey},
		{codex, "a.u", KindAccessToken},
		{codex, "a.v", KindAccessToken},
		{ocJSON, "command.#4", KindArgument},
		{ocJSON, "command.#5", KindArgument},
		{ocJSON, "mcp.a.environment.NOTES_TOKEN", KindAPIKey},
		{ocJSON, "mcp.b.headers.Authorization", KindBearerHeader},
		{ocJSONC, "k", KindAPIKey},
		{ocJSONC, "mcp.c.environment.TOKEN", KindQuiverToken},
		{ocJSONC, "u", KindURLQuery},
	}
	return secretFixture{secrets: secrets, found: want}
}

// TestSecretsNeverLeak: the scan returns exactly the expected findings (location and kind only), and no secret
// (its value, any 4-byte window of its random part that a baseline with different values doesn't hold, or its
// last 4 characters) appears in the scan results, the check built from them, or their JSON.
func TestSecretsNeverLeak(t *testing.T) {
	sb := clienttest.New(t)
	tp := targetkit.For(sb.Paths)
	fx := writeSecretFixture(t, sb, tp, leakSuffix())
	found, problems := ScanSecrets(ConfigFiles(tp))
	if len(problems) != 0 {
		t.Fatalf("problems = %+v, want none", problems)
	}
	if len(found) != len(fx.found) {
		t.Fatalf("found %d, want %d:\n%+v\n%+v", len(found), len(fx.found), found, fx.found)
	}
	for i := range fx.found {
		if found[i] != fx.found[i] {
			t.Errorf("finding %d = %+v, want %+v", i, found[i], fx.found[i])
		}
	}
	c := SecretsCheck(sb.Paths.Home, found, problems)
	if c.Status != StatusProblem || c.Summary != "17 plain-text secrets found in 5 files" {
		t.Errorf("check = %s %q", c.Status, c.Summary)
	}
	kinds := map[string]bool{}
	for _, k := range []string{KindQuiverToken, KindAPIKey, KindAccessToken, KindCloudKey, KindPrivateKey, KindBearerHeader, KindBasicAuth, KindURLCredential, KindJWT, KindURLQuery, KindArgument, KindHighEntropy} {
		kinds[k] = true
	}
	for _, f := range c.Findings {
		if f.Status != StatusProblem || f.Kind != KindPlainTextSecret || f.Fix != SecretFix || !kinds[f.Message] || f.Path == "" || f.KeyPath == "" {
			t.Errorf("finding = %+v, want a plain_text_secret with a kind message and SecretFix", f)
		}
	}

	// Baseline: the same fixture with different random values, so a window that also occurs there (a common
	// 4-character run of base62) isn't evidence of a leak.
	sb2 := clienttest.New(t)
	fx2 := writeSecretFixture(t, sb2, targetkit.For(sb2.Paths), leakSuffix())
	found2, _ := ScanSecrets(ConfigFiles(targetkit.For(sb2.Paths)))
	c2 := SecretsCheck(sb2.Paths.Home, found2, nil)
	b2, err := json.Marshal(c2)
	if err != nil {
		t.Fatal(err)
	}
	baseline := fmt.Sprintf("%+v", found2) + fmt.Sprintf("%+v", c2) + string(b2)

	var blobs []string
	blobs = append(blobs, fmt.Sprintf("%+v", found), fmt.Sprintf("%+v", c))
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	blobs = append(blobs, string(b))
	for _, sv := range fx.secrets {
		for _, blob := range blobs {
			if strings.Contains(blob, sv.value) {
				t.Fatalf("the secret value appeared in the output: %s", blob)
			}
			for i := 0; i+4 <= len(sv.random); i++ {
				w := sv.random[i : i+4]
				if strings.Contains(baseline, w) {
					continue
				}
				if strings.Contains(blob, w) {
					t.Fatalf("a 4-byte window of a secret's random part appeared in the output: %s", blob)
				}
			}
			if last := sv.random[len(sv.random)-4:]; !strings.Contains(baseline, last) && strings.Contains(blob, last) {
				t.Fatalf("the last 4 characters of a secret appeared in the output: %s", blob)
			}
		}
	}
	_ = fx2
}

// TestSecretsCheck: the check builder's status, messages and summary; info never raises a status.
func TestSecretsCheck(t *testing.T) {
	home := "/home/u"
	found := []SecretFinding{
		{File: home + "/.codex/config.toml", KeyPath: "mcp_servers.x.env.TOKEN", Kind: KindAPIKey},
		{File: home + "/.codex/config.toml", KeyPath: "mcp_servers.y.env.TOKEN", Kind: KindHighEntropy},
	}
	c := SecretsCheck(home, found, nil)
	if c.Status != StatusProblem || c.Summary != "2 plain-text secrets found in 1 file" {
		t.Errorf("check = %+v", c)
	}
	if len(c.Findings) != 2 || c.Findings[0].Status != StatusProblem || c.Findings[0].Message != KindAPIKey ||
		c.Findings[0].Path != "~/.codex/config.toml" || c.Findings[0].KeyPath != "mcp_servers.x.env.TOKEN" || c.Findings[0].Fix != SecretFix {
		t.Errorf("finding = %+v", c.Findings[0])
	}
	c = SecretsCheck(home, found[:1], nil)
	if c.Summary != "1 plain-text secret found in 1 file" {
		t.Errorf("one-secret summary = %q", c.Summary)
	}
	c = SecretsCheck(home, nil, nil)
	if c.Status != StatusOK || c.Summary != "no plain-text secrets found in the agent config files" || len(c.Findings) != 0 {
		t.Errorf("clean check = %+v", c)
	}
	// A config problem is a warn unreadable_config with the fixed message; singular and plural wording.
	c = SecretsCheck(home, nil, []ConfigProblem{{File: home + "/.claude.json", Message: ProblemNotJSON}})
	if c.Status != StatusWarn || len(c.Findings) != 1 || c.Findings[0].Kind != KindUnreadableConfig || c.Findings[0].Message != ProblemNotJSON || c.Findings[0].Status != StatusWarn {
		t.Errorf("problem check = %+v", c)
	}
	if c.Summary != "1 agent config file couldn't be scanned" {
		t.Errorf("one-problem summary = %q", c.Summary)
	}
	c = SecretsCheck(home, nil, []ConfigProblem{{File: home + "/a.json", Message: ProblemNotJSON}, {File: home + "/b.toml", Message: ProblemNotTOML}})
	if c.Summary != "2 agent config files couldn't be scanned" {
		t.Errorf("two-problem summary = %q", c.Summary)
	}
}

// TestScanSecretsDeepFiles: deeply nested TOML and JSON configs don't crash the scanner; they're reported with
// the fixed problem messages.
func TestScanSecretsDeepFiles(t *testing.T) {
	sb := clienttest.New(t)
	tp := targetkit.For(sb.Paths)
	codex := filepath.Join(tp.CodexDir(), "config.toml")
	sb.WriteFile(t, codex, strings.Repeat("[", 1_000_000))
	oc := filepath.Join(tp.OpenCodeConfigDir(), "opencode.json")
	sb.WriteFile(t, oc, strings.Repeat("[", 1_000_000))
	inline := filepath.Join(tp.CodexDir(), "inline.toml")
	sb.WriteFile(t, inline, "a = "+strings.Repeat("{b = ", 100_000)+"1"+strings.Repeat("}", 100_000))

	_, problems := ScanSecrets(ConfigFiles(tp))
	got := map[string]string{}
	for _, p := range problems {
		got[p.File] = p.Message
	}
	if got[codex] != ProblemTooDeep || got[oc] != ProblemNotJSON {
		t.Errorf("problems = %+v, want too-deeply-nested for the TOML file and isn't-valid-JSON for opencode.json", got)
	}
	_, problems = ScanSecrets([]ConfigFile{{Path: inline, Format: FormatTOML}})
	if len(problems) != 1 || problems[0].Message != ProblemTooDeep {
		t.Errorf("inline-table TOML problem = %+v, want %q", problems, ProblemTooDeep)
	}
	// A closer inside a string at every level (it doesn't close anything) is still too deep.
	interleave := filepath.Join(tp.CodexDir(), "interleave.toml")
	sb.WriteFile(t, interleave, "a = "+strings.Repeat(`"]", [`, 1_000_000))
	_, problems = ScanSecrets([]ConfigFile{{Path: interleave, Format: FormatTOML}})
	if len(problems) != 1 || problems[0].Message != ProblemTooDeep {
		t.Errorf("string-interleave TOML problem = %+v, want %q", problems, ProblemTooDeep)
	}
	// Deeply dotted keys (S1): bare key, inline-table key and table header, each refused quickly.
	const segs = 2_000_000
	for name, doc := range map[string]string{
		"bare":   strings.Repeat("a.", segs) + "a = 1\n",
		"inline": "x = {" + strings.Repeat("a.", segs) + "a = 1}\n",
		"header": "[" + strings.Repeat("a.", segs) + "a]\n",
		// Nested inline tables whose keys have 99 dots each: no single key is too long, the path is.
		"nested path": "x = " + strings.Repeat("{"+strings.Repeat("a.", 99)+"a = ", 300) + "1" + strings.Repeat("}", 300) + "\n",
	} {
		dotted := filepath.Join(tp.CodexDir(), "dotted-"+strings.ReplaceAll(name, " ", "-")+".toml")
		sb.WriteFile(t, dotted, doc)
		start := time.Now()
		_, problems = ScanSecrets([]ConfigFile{{Path: dotted, Format: FormatTOML}})
		if len(problems) != 1 || problems[0].Message != ProblemTooDeep {
			t.Errorf("%s dotted key: problem = %+v, want %q", name, problems, ProblemTooDeep)
		}
		if d := time.Since(start); d >= time.Second {
			t.Errorf("%s dotted key: scan took %v, want under 1 s", name, d)
		}
	}
}

// TestScanSecretsFIFO: a FIFO where a config file should be doesn't hang the scan; it's reported as not a
// regular file and nothing is read.
func TestScanSecretsFIFO(t *testing.T) {
	sb := clienttest.New(t)
	tp := targetkit.For(sb.Paths)
	fifo := tp.ClaudeJSON()
	if err := os.MkdirAll(filepath.Dir(fifo), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan []ConfigProblem, 1)
	go func() {
		_, problems := ScanSecrets(ConfigFiles(tp))
		done <- problems
	}()
	select {
	case problems := <-done:
		if len(problems) != 1 || problems[0].File != fifo || problems[0].Message != ProblemNotRegular {
			t.Errorf("problems = %+v, want the not-a-regular-file problem for ~/.claude.json", problems)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ScanSecrets hung on a FIFO")
	}
}

// TestClassifyFalsePositives (R4): placeholders in token shapes, references in headers, keys that name hashes
// or ids or public keys, UUIDs and lowercase hex, and "key" only as a word of the key.
func TestClassifyFalsePositives(t *testing.T) {
	neg := []struct{ name, key, value string }{
		{"your placeholder in sk-", "apiKey", "sk-your-key-here-xxxxxxxxxxxx"},
		{"replace me placeholder in sk-", "apiKey", "sk-REPLACE_ME_xxxxxxxxxxxxxxxxxxxxxx"},
		{"replace_me placeholder", "key", "sk-replace_me_0123456789abcdefghij"},
		{"placeholder in ghp_", "token", "ghp_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"},
		{"reference in bearer", "Authorization", "Bearer $MY_TOKEN"},
		{"reference in basic", "Authorization", "Basic " + "abcdefgh" + "$TOKEN" + "abcdefgh"},
		{"hash key", "commit_hash", randText(32)},
		{"id key", "request_id", randText(32)},
		{"uuid key", "trace_uuid", randText(32)},
		{"publicKey", "publicKey", randText(32)},
		{"public_key", "public_key", randText(32)},
		{"pubkey", "pubkey", randText(32)},
		{"monkey", "monkey", randText(32)},
		{"hotkey", "hotkey", randText(32)},
		{"keyboard", "keyboard", randText(32)},
		{"keymap", "keymap", randText(32)},
		{"short argument value", "args", "--token"},
	}
	for _, tc := range neg {
		if kind, ok := classify(tc.key, tc.value); ok {
			t.Errorf("%s: classify(%q, <%d chars>) = %q, want no finding", tc.name, tc.key, len(tc.value), kind)
		}
	}
	// "key" as a word or segment still counts (and other secret words as substrings).
	for _, key := range []string{"key", "apiKey", "api_key", "x-api-key", "signingKey", "APIKey", "KEY"} {
		if kind, ok := classify(key, randText(32)); !ok || kind != KindHighEntropy {
			t.Errorf("classify(%q, random) = %q, %v; want %q", key, kind, ok, KindHighEntropy)
		}
	}
	if _, ok := classify("token", randText(32)); !ok {
		t.Error("a random value under token was not reported")
	}
}

// TestEnvNameRule: an all-caps value is an environment variable name (skipped) only with an underscore or under
// 24 characters; a long all-caps random value is checked like any other, by the entropy and argument rules.
func TestEnvNameRule(t *testing.T) {
	// 40 upper-case base32 characters; the fixed "Q7" keeps two character classes whatever the random part.
	upper40 := randBase32(38) + "Q7"
	if kind, ok := classify("api_key", upper40); !ok || kind != KindHighEntropy {
		t.Errorf("classify(api_key, 40 upper-case base32) = %q, %v; want %q", kind, ok, KindHighEntropy)
	}
	var out []finding
	walk([]string{"command"}, []any{"srv", "--token", upper40}, &out)
	if len(out) != 1 || out[0].kind != KindArgument || out[0].keyPath != "command.#2" {
		t.Errorf("argument rule on a 40-character upper-case value = %+v, want one %q at command.#2", out, KindArgument)
	}
	for _, name := range []string{"MY_SERVICE_TOKEN", "API_KEY_FOR_THE_PRODUCTION_SERVICE", "SERVICETOKEN", "ABCDEFGHJKLMNPQRSTUVW23"} {
		if kind, ok := classify("api_key", name); ok {
			t.Errorf("classify(api_key, %q) = %q, want no finding (an environment variable name)", name, kind)
		}
		out = nil
		walk([]string{"command"}, []any{"srv", "--token", name}, &out)
		if len(out) != 0 {
			t.Errorf("argument rule on %q = %+v, want no finding (an environment variable name)", name, out)
		}
	}
}

// TestExclusionsByLastWord (S2): the UUID and lower-case hex value skips, and the hash/id key skip, apply only
// when the key's last word is a hash/id word; a UUID or hex value under a secret-looking key is a finding.
func TestExclusionsByLastWord(t *testing.T) {
	hex32 := randHex(40)
	hex64 := randHex(64)
	uuid := func() string {
		h := randHex(32)
		return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
	}()
	// Findings.
	for _, tc := range []struct{ name, key, value string }{
		{"hex under METRICS_API_KEY", "METRICS_API_KEY", hex32},
		{"hex under api_key", "api_key", hex32},
		{"uuid under X_API_KEY", "X_API_KEY", uuid},
		{"uuid under token", "token", uuid},
		{"high entropy under token_valid", "token_valid", randText(32)},
		{"high entropy under api_key_valid", "api_key_valid", randText(32)},
		{"high entropy under apiKeyValid", "apiKeyValid", randText(32)},
		// 32 hex characters with 10 distinct, evenly used: entropy about 3.32, under the general 3.5 but over hexEntropy (2.5).
		{"low-entropy random-looking hex under api_key", "api_key", "7c2e9a41f07c2e9a41f07c2e9a41f07c"},
	} {
		if kind, ok := classify(tc.key, tc.value); !ok || kind != KindHighEntropy {
			t.Errorf("%s: classify(%q, …) = %q, %v; want %q", tc.name, tc.key, kind, ok, KindHighEntropy)
		}
	}
	// Not findings: hash/id values under hash/id keys and keys ending in a hash/id word.
	for _, tc := range []struct{ name, key, value string }{
		{"commit_sha", "commit_sha", hex32},
		{"request_id", "request_id", uuid},
		{"token_id", "token_id", uuid},
		{"checksum", "checksum", hex64},
		{"tokenHash", "tokenHash", uuid},
		{"api_key_sha256", "api_key_sha256", hex64},
		{"revision_id", "revision_id", uuid},
		{"digest", "digest", hex64},
		{"etag", "etag", hex32},
		// Placeholder hex: too few distinct characters, under any key.
		{"zeros under api_key", "api_key", strings.Repeat("0", 32)},
		{"repeated word under api_key", "api_key", strings.Repeat("deadbeef", 4)},
	} {
		if kind, ok := classify(tc.key, tc.value); ok {
			t.Errorf("%s: classify(%q, …) = %q, want no finding", tc.name, tc.key, kind)
		}
	}
	// A high-entropy value under a hash/id key isn't a secret-looking field either.
	for _, key := range []string{"token_id", "tokenHash", "api_key_sha256", "request_id"} {
		if kind, ok := classify(key, randText(32)); ok {
			t.Errorf("classify(%q, random) = %q, want no finding", key, kind)
		}
	}
	// A UUID can't reach entropy 3.5 on its own; one under a secret-looking key is still reported.
	allZeroUUID := "00000000-0000-0000-0000-000000000000"
	if _, ok := classify("token", allZeroUUID); ok {
		t.Error("a zero UUID was reported")
	}
}

// TestClassifyFalseNegatives (R5): credential-named command-line arguments, signed web tokens, and secrets in
// URL query parameters.
func TestClassifyFalseNegatives(t *testing.T) {
	// URL query parameters.
	for _, tc := range []struct{ name, value string }{
		{"token query", "https://example.com/callback?token=" + randText(24)},
		{"api key query", "https://example.com/x?api_key=" + randText(24) + "&other=1"},
		{"key query", "https://example.com/x?x=1&key=" + randText(24)},
		{"password query", "https://example.com/x?user=a&password=" + randText(24)},
		{"sig query", "https://example.com/x?sig=" + randText(24)},
	} {
		if kind, ok := classify("url", tc.value); !ok || kind != KindURLQuery {
			t.Errorf("%s: classify(url, ...) = %q, %v; want %q", tc.name, kind, ok, KindURLQuery)
		}
	}
	for _, tc := range []struct{ name, value string }{
		{"short query value", "https://example.com/x?token=abc"},
		{"env ref query", "https://example.com/x?token=$TOKEN"},
		{"braced env ref query", "https://example.com/x?token=${TOKEN}"},
		{"placeholder query", "https://example.com/x?token=YOUR_TOKEN_HERE"},
		{"file ref query", "https://example.com/x?token={file:~/token}"},
		{"no query", "https://example.com/x"},
	} {
		if kind, ok := classify("url", tc.value); ok {
			t.Errorf("%s: classify(url, %q) = %q, want no finding", tc.name, tc.value, kind)
		}
	}
	// Signed web tokens, under any key.
	jwt := "eyJ" + randText(16) + ".eyJ" + randText(16) + "." + randText(24)
	if _, ok := classify("value", "Bearer "+jwt); !ok {
		t.Error("JWT in a bearer header not reported")
	}
	if kind, ok := classify("value", jwt); !ok || kind != KindJWT {
		t.Errorf("classify(value, JWT) = %q, %v; want %q", kind, ok, KindJWT)
	}

	// Argument values in a JSON array of strings.
	argSecret := randText(24)
	doc := `{"command": ["run", "--token", "` + argSecret + `"], "other": ["x", "--api-key=` + randText(24) + `"]}`
	fs, problem := scanJSON([]byte(doc))
	if problem != "" {
		t.Fatalf("scanJSON problem = %q", problem)
	}
	got := map[string]bool{}
	for _, f := range fs {
		got[f.keyPath+"|"+f.kind] = true
	}
	if !got["command.#2|"+KindArgument] || !got["other.#1|"+KindArgument] {
		t.Errorf("JSON argument findings = %+v (found %v), want command.#2 and other.#1 as %q", fs, got, KindArgument)
	}
	// Negatives in arguments.
	negDoc := `{"command": ["--token", "$MY_TOKEN", "--password", "short", "--secret", "YOUR_SECRET_HERE", "--api-key", "{file:~/key}", "--token=abc"]}`
	fs, _ = scanJSON([]byte(negDoc))
	for _, f := range fs {
		if f.kind == KindArgument {
			t.Errorf("argument %s reported for a non-secret value: %+v", f.keyPath, f)
		}
	}
	// TOML arrays of strings: the same rules.
	tomlDoc := "[mcp_servers.x]\ncommand = \"x\"\nargs = [\"--access-token\", \"" + argSecret + "\"]\n"
	fs, problem = scanTOML([]byte(tomlDoc))
	if problem != "" {
		t.Fatalf("scanTOML problem = %q", problem)
	}
	foundArg := false
	for _, f := range fs {
		if f.keyPath == "mcp_servers.x.args.#1" && f.kind == KindArgument {
			foundArg = true
		}
	}
	if !foundArg {
		t.Errorf("TOML argument findings = %+v, want mcp_servers.x.args.#1 as %q", fs, KindArgument)
	}
}

// TestSecretKeyPathRedacted (N6): a key path segment that is itself a secret (a token, a signed web token, a URL
// with credentials, a secret query parameter) is replaced by <redacted>.
func TestSecretKeyPathRedacted(t *testing.T) {
	secretKeySeg := "sk-proj-" + randText(40)
	jwt := "eyJ" + randText(16) + ".eyJ" + randText(16) + "." + randText(24)
	urlKey := "https://user:" + randText(20) + "@host.example/x"
	queryKey := "https://host.example/x?token=" + randText(24)
	hiKey := randText(32) // a random high-entropy token used as an object key
	value := randText(32)
	doc := `{"mcp": {"` + secretKeySeg + `": {"token": "` + value + `"}, "` + jwt + `": {"token": "` + value + `"}, "` +
		urlKey + `": {"token": "` + value + `"}, "` + queryKey + `": {"token": "` + value + `"}, "` + hiKey + `": {"token": "` + value + `"}}}`
	fs, problem := scanJSON([]byte(doc))
	if problem != "" {
		t.Fatalf("scanJSON problem = %q", problem)
	}
	want := []string{"mcp.<redacted>.token", "mcp.<redacted>.token", "mcp.<redacted>.token", "mcp.<redacted>.token", "mcp.<redacted>.token"}
	if len(fs) != len(want) {
		t.Fatalf("findings = %+v, want %d", fs, len(want))
	}
	for i, f := range fs {
		if f.keyPath != want[i] {
			t.Errorf("finding %d key path = %q, want %q", i, f.keyPath, want[i])
		}
	}
	joined := strings.Join([]string{fs[0].keyPath, fs[1].keyPath, fs[2].keyPath, fs[3].keyPath, fs[4].keyPath}, " ")
	for _, bad := range []string{secretKeySeg, jwt, urlKey, queryKey, hiKey} {
		if strings.Contains(joined, bad) {
			t.Errorf("key path holds the secret segment %q", bad)
		}
	}
}

// TestOneFindingPerKeyPath: a credential-named argument whose value is itself a secret shape gets exactly one
// finding, with the value's own kind (not also KindArgument at the same key path).
func TestOneFindingPerKeyPath(t *testing.T) {
	apiKey := "sk-proj-" + randText(40)
	random := randText(24)
	for _, tc := range []struct {
		name, doc, wantPath, wantKind string
	}{
		{"flag then value", `{"command": ["run", "--api-key", "` + apiKey + `"]}`, "command.#2", KindAPIKey},
		{"flag=value", `{"command": ["run", "--token=` + apiKey + `"]}`, "command.#1", KindAPIKey},
		{"flag then plain value", `{"command": ["run", "--token", "` + random + `"]}`, "command.#2", KindArgument},
		{"flag=plain value", `{"command": ["run", "--token=` + random + `"]}`, "command.#1", KindArgument},
	} {
		fs, problem := scanJSON([]byte(tc.doc))
		if problem != "" {
			t.Fatalf("%s: scanJSON problem = %q", tc.name, problem)
		}
		if len(fs) != 1 || fs[0].keyPath != tc.wantPath || fs[0].kind != tc.wantKind {
			t.Errorf("%s: findings = %+v, want exactly one at %s as %q", tc.name, fs, tc.wantPath, tc.wantKind)
		}
	}
}

// TestShapePlaceholderFallsThrough: when the first matching shape's token is a placeholder or reference, the
// next shapes are tried (sk-REPLACE_ME_xxxx… followed by a real access token).
func TestShapePlaceholderFallsThrough(t *testing.T) {
	tok := "ghp_" + randText(36)
	value := "sk-REPLACE_ME_xxxxxxxxxxxxxxxxxxxx " + tok
	if kind, ok := classify("value", value); !ok || kind != KindAccessToken {
		t.Errorf("classify(value, placeholder-then-token) = %q, %v; want %q", kind, ok, KindAccessToken)
	}
}

// TestShapeAllMatches (S3): an earlier placeholder match of the same shape doesn't hide a later real token.
func TestShapeAllMatches(t *testing.T) {
	tok := "sk-proj-" + randText(40)
	value := "sk-your-key-here-xxxxxxxxxxxxxxxxxxxx " + tok
	if kind, ok := classify("value", value); !ok || kind != KindAPIKey {
		t.Errorf("classify(value, placeholder-then-same-shape) = %q, %v; want %q", kind, ok, KindAPIKey)
	}
	doc := `{"a": "` + value + `"}`
	fs, problem := scanJSON([]byte(doc))
	if problem != "" || len(fs) != 1 || fs[0].keyPath != "a" || fs[0].kind != KindAPIKey {
		t.Errorf("scanJSON = %+v (%q), want exactly one API-key finding at a", fs, problem)
	}
}

// TestArgumentRuleMixedArraysAndKey (nits): the argument rule walks arrays of mixed element types (a
// non-string in a flag's position or value position yields nothing) and knows --key / -key / --key=VALUE.
func TestArgumentRuleMixedArraysAndKey(t *testing.T) {
	doc := `{"command": ["npx", "--token", 123, "--key", "v1value12345", "--policy", "nope", "-key", "v2value12345", "--key=v3value12345"]}`
	fs, problem := scanJSON([]byte(doc))
	if problem != "" {
		t.Fatalf("scanJSON problem = %q", problem)
	}
	want := []string{"command.#4", "command.#8", "command.#9"}
	if len(fs) != len(want) {
		t.Fatalf("findings = %+v, want %v", fs, want)
	}
	for i, w := range want {
		if fs[i].keyPath != w || fs[i].kind != KindArgument {
			t.Errorf("finding %d = %+v, want %s as %q", i, fs[i], w, KindArgument)
		}
	}
	for _, neg := range []string{
		`{"a": ["--api-key", {"x": 1}]}`,
		`{"a": ["--token", 12345]}`,
		`{"a": ["--token", "abc"]}`,
		`{"a": ["--token=$ENV_VAR", "--key={file:~/k}"]}`,
	} {
		fs, _ = scanJSON([]byte(neg))
		if len(fs) != 0 {
			t.Errorf("%s: findings = %+v, want none", neg, fs)
		}
	}
	// TOML arrays decode as []any: mixed types work there too.
	tomlDoc := "[a]\nargs = [\"--key\", 7, \"--key\", \"v4value12345\"]\n"
	fs, problem = scanTOML([]byte(tomlDoc))
	if problem != "" || len(fs) != 1 || fs[0].keyPath != "a.args.#3" || fs[0].kind != KindArgument {
		t.Errorf("TOML mixed array = %+v (%q), want a.args.#3 as %q", fs, problem, KindArgument)
	}
}

// leakSuffix returns the distinctive 24-character upper-case base32 suffix the leak fixtures share. Every
// generated value carries it, so a suffix that happens to hold a placeholder word ("YOUR", "XXXX", …) would make
// every value a placeholder and the fixture meaningless: such a suffix is drawn again.
func leakSuffix() string {
	return neutralDraw(func() string { return strings.ToUpper(randBase32(24)) })
}

// neutralDraw draws gen until its value is neutral filler to the scanner: not a placeholder, and no tail of it
// matches a known shape. By chance a random part can contain a placeholder word ("xxxx" in any case, about 2.5
// in 100,000 values here), which the scanner rightly skips, or start a shape of its own (a 20-character
// upper-case part starting with a cloud key prefix), which the scanner rightly reports as that kind. Either
// would make a fixture expect the wrong finding, so such a draw is drawn again.
func neutralDraw(gen func() string) string {
	for {
		if s := gen(); neutral(s) {
			return s
		}
	}
}

// neutral reports whether s is neither a placeholder to the scanner nor has a tail that matches a known shape.
func neutral(s string) bool {
	if isPlaceholder(s) {
		return false
	}
	for i := range s {
		if kind, _ := matchShape(s[i:]); kind != "" {
			return false
		}
	}
	return true
}
