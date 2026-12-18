package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDefaults(t *testing.T) {
	cfg, err := Load(MapEnv(map[string]string{"HOME": "/home/x"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Transport != "stdio" || cfg.HTTP.Port != 8080 || cfg.HTTP.Host != "127.0.0.1" || cfg.Tools.FilesDir != "" {
		t.Errorf("transport defaults: %+v %+v", cfg.Transport, cfg.HTTP)
	}
	c := cfg.Crunch
	if c.APIURL != "https://public-api.crunch.co.uk/v1" || c.AuthURL != "https://oauth.crunch.co.uk" {
		t.Errorf("URLs: %s %s", c.APIURL, c.AuthURL)
	}
	if c.RedirectURI != "http://127.0.0.1:8976/callback" || c.Timeout != 30*time.Second {
		t.Errorf("redirect/timeout: %s %s", c.RedirectURI, c.Timeout)
	}
	if c.TokenFile != filepath.Join("/home/x", ".config", "crunch-mcp", "tokens.json") {
		t.Errorf("token file: %s", c.TokenFile)
	}
	if c.Scopes != "read:all offline_access" {
		t.Errorf("read-only scopes: %q", c.Scopes)
	}
	if cfg.Tools.AllowWrites || cfg.Tools.AllowDeletes || cfg.Tools.AllowEmail || len(cfg.Tools.Toolsets) != len(Toolsets)-len(OptInToolsets) || cfg.Tools.Toolsets["raw"] {
		t.Errorf("tools: %+v", cfg.Tools)
	}
}

func TestScopesFollowWriteSettings(t *testing.T) {
	cfg, err := Load(MapEnv(map[string]string{"CRUNCH_ALLOW_WRITES": "true", "CRUNCH_ALLOW_DELETES": "yes"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Crunch.Scopes != "read:all create:all update:all delete:all offline_access" {
		t.Errorf("scopes: %q", cfg.Crunch.Scopes)
	}
	cfg, _ = Load(MapEnv(map[string]string{"CRUNCH_SCOPES": "all offline_access"}))
	if cfg.Crunch.Scopes != "all offline_access" {
		t.Errorf("override: %q", cfg.Crunch.Scopes)
	}
}

func TestValidation(t *testing.T) {
	for env, want := range map[string]string{
		"CRUNCH_ALLOW_DELETES=true":                      "requires CRUNCH_ALLOW_WRITES",
		"CRUNCH_ALLOW_EMAIL=true":                        "requires CRUNCH_ALLOW_WRITES",
		"CRUNCH_ALLOW_WRITES=maybe":                      "must be true or false",
		"MCP_TRANSPORT=sse":                              "stdio or http",
		"CRUNCH_TOOLSETS=expenses,nope":                  `unknown toolset "nope"`,
		"CRUNCH_API_URL=ftp://x":                         "https://",
		"CRUNCH_API_URL=http://api.example.com":          "only allowed for localhost",
		"CRUNCH_AUTH_URL=http://10.0.0.1/oauth":          "only allowed for localhost",
		"CRUNCH_AUTH_URL=https://u:p@oauth.example.com":  "user name or password",
		"CRUNCH_REDIRECT_URI=http://u@127.0.0.1:8976/cb": "user name or password",
		"CRUNCH_TIMEOUT_MS=-1":                           "positive integer",
		"MCP_HTTP_PORT=http":                             "positive integer",
		"CRUNCH_CLIENT_SECRET_FILE=/nonexist":            "CRUNCH_CLIENT_SECRET_FILE",
	} {
		k, v, _ := strings.Cut(env, "=")
		_, err := Load(MapEnv(map[string]string{k: v}))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", env, err, want)
		}
	}
}

func TestToolsetsAndSecretsFromFiles(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(dir, "secret")
	if err := os.WriteFile(secret, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(MapEnv(map[string]string{
		"CRUNCH_TOOLSETS":           " Expenses, invoices ",
		"CRUNCH_CLIENT_SECRET_FILE": secret,
		"MCP_ALLOWED_HOSTS":         "MCP.example.com, localhost:8080",
		"XDG_CONFIG_HOME":           "/xdg",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Tools.Toolsets) != 2 || !cfg.Tools.Toolsets["expenses"] || !cfg.Tools.Toolsets["invoices"] {
		t.Errorf("toolsets: %v", cfg.Tools.Toolsets)
	}
	if cfg.Crunch.ClientSecret != "s3cret" {
		t.Errorf("secret from file: %q", cfg.Crunch.ClientSecret)
	}
	if strings.Join(cfg.HTTP.AllowedHosts, ",") != "mcp.example.com,localhost:8080" {
		t.Errorf("allowed hosts: %v", cfg.HTTP.AllowedHosts)
	}
	if cfg.Crunch.TokenFile != "/xdg/crunch-mcp/tokens.json" {
		t.Errorf("token file: %s", cfg.Crunch.TokenFile)
	}
}

func TestHTTPNeedsAuthToken(t *testing.T) {
	base := map[string]string{"MCP_TRANSPORT": "http"}
	if _, err := Load(MapEnv(base)); err == nil || !strings.Contains(err.Error(), "MCP_AUTH_TOKEN is required") {
		t.Fatalf("http without a token: got %v", err)
	}
	base["MCP_ALLOW_UNAUTHENTICATED"] = "true"
	if _, err := Load(MapEnv(base)); err == nil || !strings.Contains(err.Error(), "also requires MCP_ALLOWED_HOSTS") {
		t.Fatalf("unauthenticated without an allow-list: got %v", err)
	}
	base["MCP_ALLOWED_HOSTS"] = "mcp.example.com"
	if cfg, err := Load(MapEnv(base)); err != nil || !cfg.HTTP.AllowUnauthenticated {
		t.Fatalf("explicit opt-out: %v", err)
	}
	delete(base, "MCP_ALLOWED_HOSTS")
	base["MCP_ALLOW_UNAUTHENTICATED"] = "maybe"
	if _, err := Load(MapEnv(base)); err == nil || !strings.Contains(err.Error(), "must be true or false") {
		t.Fatalf("bad opt-out value: %v", err)
	}
	delete(base, "MCP_ALLOW_UNAUTHENTICATED")
	base["MCP_AUTH_TOKEN"] = "too-short"
	if _, err := Load(MapEnv(base)); err == nil || !strings.Contains(err.Error(), "at least 16 characters") {
		t.Fatalf("short token: got %v", err)
	}
	base["MCP_AUTH_TOKEN"] = strings.Repeat("t", 16)
	if _, err := Load(MapEnv(base)); err != nil {
		t.Fatalf("with a token: %v", err)
	}
	// stdio has no network listener, so it needs no token.
	if _, err := Load(MapEnv(map[string]string{"MCP_TRANSPORT": "stdio"})); err != nil {
		t.Fatalf("stdio: %v", err)
	}
}

func TestFilesDir(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	real, _ := filepath.EvalSymlinks(dir)
	cfg, err := Load(MapEnv(map[string]string{"CRUNCH_FILES_DIR": link}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Tools.FilesDir != real {
		t.Errorf("files dir: %q, want the resolved %q", cfg.Tools.FilesDir, real)
	}
	file := filepath.Join(dir, "f")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{filepath.Join(dir, "missing"), file} {
		if _, err := Load(MapEnv(map[string]string{"CRUNCH_FILES_DIR": bad})); err == nil || !strings.Contains(err.Error(), "existing directory") {
			t.Errorf("%s: %v", bad, err)
		}
	}
	if _, err := filesDir("/"); err != nil {
		t.Errorf("/: %v", err)
	}
	if !Within("/run/secrets/x", SecretsDir) || !Within("/run/secrets", SecretsDir) || Within("/run/secretsx", SecretsDir) || !Within("/a", "/") {
		t.Error("Within")
	}
}

func TestLoopbackHTTPAllowed(t *testing.T) {
	cfg, err := Load(MapEnv(map[string]string{"CRUNCH_API_URL": "http://127.0.0.1:9000/v1", "CRUNCH_AUTH_URL": "http://localhost:9000/oauth", "CRUNCH_REDIRECT_URI": "http://mcp.example.com/cb"}))
	if err != nil || cfg.Crunch.APIURL != "http://127.0.0.1:9000/v1" {
		t.Errorf("loopback http: %v", err)
	}
}

// Claude Desktop passes an optional bundle setting the user left empty as "", or, in some
// versions, as the literal ${user_config.<key>}. Both mean unset.
func TestBundlePlaceholdersMeanUnset(t *testing.T) {
	cfg, err := Load(MapEnv(map[string]string{
		"HOME":                 "/home/x",
		"CRUNCH_TOOLSETS":      "${user_config.toolsets}",
		"CRUNCH_CLIENT_SECRET": "${user_config.client_secret}",
		"CRUNCH_AUDIT_LOG":     "${user_config.audit_log}",
		"CRUNCH_FILES_DIR":     "",
		"CRUNCH_TOKEN_FILE":    "${user_config.token_file}",
		"CRUNCH_SCOPES":        "x${user_config.scopes}",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Crunch.ClientSecret != "" || cfg.Tools.AuditLog != "" || len(cfg.Tools.Toolsets) != len(Toolsets)-len(OptInToolsets) || cfg.Tools.Toolsets["raw"] || !strings.HasSuffix(cfg.Crunch.TokenFile, "tokens.json") {
		t.Errorf("placeholders were used as values: %+v %+v", cfg.Crunch, cfg.Tools)
	}
	if cfg.Crunch.Scopes != "x${user_config.scopes}" {
		t.Errorf("only a whole-value placeholder means unset: %q", cfg.Crunch.Scopes)
	}
}

func TestAuditLogSetting(t *testing.T) {
	load := func(v string) (*Config, error) {
		return Load(MapEnv(map[string]string{"CRUNCH_AUDIT_LOG": v}))
	}
	if cfg, err := load(""); err != nil || cfg.Tools.AuditLog != "" {
		t.Errorf("off by default: %v %v", cfg, err)
	}
	if cfg, err := load("stderr"); err != nil || cfg.Tools.AuditLog != AuditLogStderr {
		t.Errorf("stderr: %v %v", cfg, err)
	}
	file := filepath.Join(t.TempDir(), "audit.jsonl")
	if cfg, err := load(file); err != nil || cfg.Tools.AuditLog != file {
		t.Fatalf("file: %v %v", cfg, err)
	}
	if st, err := os.Stat(file); err != nil || st.Mode().Perm() != AuditLogMode {
		t.Errorf("created with mode %v (%v)", st.Mode(), err)
	}
	for v, want := range map[string]string{
		"audit.jsonl": "absolute path",
		filepath.Join(t.TempDir(), "missing", "audit.jsonl"): "cannot write",
		"/run/secrets/audit.jsonl":                           "must not be inside",
	} {
		if _, err := load(v); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", v, err, want)
		}
	}
}

// The raw API tool must be asked for by name: "all", and so the default, leaves it out.
func TestRawToolsetIsOptIn(t *testing.T) {
	for _, v := range []string{"", "all", "all,invoices"} {
		cfg, err := Load(MapEnv(map[string]string{"CRUNCH_TOOLSETS": v}))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Tools.Toolsets["raw"] || !cfg.Tools.Toolsets["invoices"] {
			t.Errorf("CRUNCH_TOOLSETS=%q: %v", v, cfg.Tools.Toolsets)
		}
	}
	cfg, err := Load(MapEnv(map[string]string{"CRUNCH_TOOLSETS": "all,raw"}))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Tools.Toolsets["raw"] || !cfg.Tools.Toolsets["expenses"] {
		t.Errorf("all,raw: %v", cfg.Tools.Toolsets)
	}
}

func TestRawAllowAndReadOnly(t *testing.T) {
	cfg, err := Load(MapEnv(map[string]string{"CRUNCH_RAW_ALLOWED_PATHS": " /Expenses/ , /v1/invoices,,", "CRUNCH_RAW_READ_ONLY": "true"}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(cfg.Tools.RawAllow, " ") != "/expenses /invoices" || !cfg.Tools.RawReadOnly {
		t.Errorf("parsed %v %v", cfg.Tools.RawAllow, cfg.Tools.RawReadOnly)
	}
	for path, want := range map[string]bool{"/expenses": true, "/expenses/vat-types": true, "/invoices/1/pdf": true, "/expenses-x": false, "/banking/bank-accounts": false, "/": false} {
		if got := cfg.Tools.RawAllowed(path); got != want {
			t.Errorf("%s: allowed %v", path, got)
		}
	}
	if !(Tools{}).RawAllowed("/anything") {
		t.Error("an empty CRUNCH_RAW_ALLOWED_PATHS should allow every path")
	}
	for _, bad := range []string{"expenses", "/expenses/../banking", "/exp enses", "/invoices/%2e", "//x"} {
		if _, err := Load(MapEnv(map[string]string{"CRUNCH_RAW_ALLOWED_PATHS": bad})); err == nil || !strings.Contains(err.Error(), "CRUNCH_RAW_ALLOWED_PATHS") {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if _, err := Load(MapEnv(map[string]string{"CRUNCH_RAW_READ_ONLY": "maybe"})); err == nil {
		t.Error("bad CRUNCH_RAW_READ_ONLY accepted")
	}
}

func TestAttachmentURLHosts(t *testing.T) {
	cfg, err := Load(MapEnv(nil))
	if err != nil {
		t.Fatal(err)
	}
	for host, ok := range map[string]bool{
		"contoso.sharepoint.com": true, "contoso-my.sharepoint.com": true, "public.ch.files.1drv.com": true, "x.1drv.ms": true, "1drv.ms": true, "onedrive.live.com": true,
		"sharepoint.com": false, "evilsharepoint.com": false, "x.onedrive.live.com": false, "live.com": false, "contoso.sharepoint.com.example.com": false, "example.com": false,
	} {
		if got := cfg.Tools.AttachmentURLHostAllowed(host); got != ok {
			t.Errorf("default list, %s: %v", host, got)
		}
	}
	cfg, err = Load(MapEnv(map[string]string{"CRUNCH_ATTACHMENT_URL_HOSTS": " Files.Example.com. , *.example.org,,"}))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Tools.AttachmentURLHostAllowed("files.example.com") || !cfg.Tools.AttachmentURLHostAllowed("a.b.example.org") || cfg.Tools.AttachmentURLHostAllowed("contoso.sharepoint.com") {
		t.Errorf("custom list: %v", cfg.Tools.AttachmentURLHosts)
	}
	if cfg, err = Load(MapEnv(map[string]string{"CRUNCH_ATTACHMENT_URL_HOSTS": "none"})); err != nil || len(cfg.Tools.AttachmentURLHosts) != 0 {
		t.Errorf("none: %v %v", cfg.Tools.AttachmentURLHosts, err)
	}
	for _, bad := range []string{"https://files.example.com", "files.example.com:443", "192.0.2.1", "*", "*.com.", "files.example.com/path", "a.*.example.com"} {
		if _, err := Load(MapEnv(map[string]string{"CRUNCH_ATTACHMENT_URL_HOSTS": bad})); err == nil || !strings.Contains(err.Error(), "CRUNCH_ATTACHMENT_URL_HOSTS") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestStatelessHTTPFollowsTransport(t *testing.T) {
	cfg, err := Load(MapEnv(map[string]string{}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Tools.StatelessHTTP {
		t.Error("stdio marked as stateless HTTP")
	}
	cfg, err = Load(MapEnv(map[string]string{"MCP_TRANSPORT": "http", "MCP_AUTH_TOKEN": strings.Repeat("t", 16)}))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Tools.StatelessHTTP {
		t.Error("http not marked as stateless HTTP")
	}
}
