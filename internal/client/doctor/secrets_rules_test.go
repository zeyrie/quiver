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

// TestSecretsNeverLeak: no secret (nor any 8-byte window of its random part) appears in the scan results, the
// check built from them, or their JSON.
func TestSecretsNeverLeak(t *testing.T) {
	sb := clienttest.New(t)
	tp := targetkit.For(sb.Paths)
	secrets := []string{
		"sk-proj-" + randText(40),
		"AIza" + randText(35),
		"ghp_" + randText(36),
		"github_pat_" + randText(40),
		"xoxb-" + randText(30),
		"glpat-" + randText(30),
		"AKIA" + strings.ToUpper(randHex(16)),
		"-----BEGIN RSA PRIVATE KEY-----",
		"Bearer " + randText(32),
		"Basic " + randBase64(24),
		"https://user:" + randText(20) + "@host.example/x",
		randText(32),
		"qv_dev_" + randBase32(52),
	}
	// High-entropy values go under secret-looking keys; a header goes under a generic one.
	sb.WriteFile(t, filepath.Join(tp.OpenCodeConfigDir(), "opencode.json"),
		`{"mcp":{"notes":{"environment":{"NOTES_TOKEN":"`+secrets[0]+`","API_KEY":"`+secrets[11]+`"}}}}`)
	sb.WriteFile(t, filepath.Join(tp.OpenCodeConfigDir(), "opencode.jsonc"),
		`{"mcp":{"s":{"headers":{"Authorization":"`+secrets[8]+`","X":"`+secrets[9]+`"}},"q":"`+secrets[10]+`"}}`)
	sb.WriteFile(t, tp.ClaudeJSON(), `{"mcpServers":{"x":{"env":{"Y":"`+secrets[2]+`"},"Authorization":"`+secrets[12]+`"}}}`)
	sb.WriteFile(t, filepath.Join(tp.ClaudeDir(), "settings.json"), `{"env":{"Z":"`+secrets[1]+`"}}`)
	sb.WriteFile(t, filepath.Join(tp.CodexDir(), "config.toml"),
		"[a]\nt = \""+secrets[3]+"\"\n[h]\nx = \""+secrets[4]+"\"\ny = \""+secrets[5]+"\"\nz = \""+secrets[6]+"\"\nk = \""+secrets[7]+"\"\n")
	found, problems := ScanSecrets(ConfigFiles(tp))
	if len(problems) != 0 || len(found) != len(secrets) {
		t.Fatalf("found %d, problems %+v; want %d findings", len(found), problems, len(secrets))
	}
	c := SecretsCheck(sb.Paths.Home, found, problems)
	var blobs []string
	blobs = append(blobs, fmt.Sprintf("%+v", found), fmt.Sprintf("%+v", c))
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	blobs = append(blobs, string(b))
	for _, secret := range secrets {
		random := secretRandomPart(secret)
		for _, blob := range blobs {
			if strings.Contains(blob, secret) {
				t.Fatalf("the secret value appeared in the output: %s", blob)
			}
			for i := 0; i+8 <= len(random); i++ {
				if strings.Contains(blob, random[i:i+8]) {
					t.Fatalf("an 8-byte window of the secret's random part appeared in the output: %s", blob)
				}
			}
		}
	}
}

// secretRandomPart is the random text of a generated fake secret (after its prefix or scheme).
func secretRandomPart(secret string) string {
	if secret == "-----BEGIN RSA PRIVATE KEY-----" {
		return secret
	}
	for _, p := range []string{"sk-proj-", "sk-", "xoxb-", "xoxp-", "ghp_", "github_pat_", "glpat-", "AIza", "Bearer ", "Basic "} {
		if strings.HasPrefix(secret, p) {
			return secret[len(p):]
		}
	}
	return secret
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
	// A config problem is a warn unreadable_config with the fixed message.
	c = SecretsCheck(home, nil, []ConfigProblem{{File: home + "/.claude.json", Message: ProblemNotJSON}})
	if c.Status != StatusWarn || len(c.Findings) != 1 || c.Findings[0].Kind != KindUnreadableConfig || c.Findings[0].Message != ProblemNotJSON || c.Findings[0].Status != StatusWarn {
		t.Errorf("problem check = %+v", c)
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
