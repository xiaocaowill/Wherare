package config

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestServerConfigRoundTrip(t *testing.T) {
	dir := t.TempDir()
	cfg := ServerConfig{
		Listen: "127.0.0.1:8443", GroupName: "Group", SessionDays: 7,
		TLSNames: []string{"example.test"},
	}
	if err := SaveServerConfig(dir, cfg); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadServerConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Listen != cfg.Listen || loaded.GroupName != cfg.GroupName ||
		loaded.SessionDays != cfg.SessionDays || len(loaded.TLSNames) != 1 ||
		loaded.TLSNames[0] != "example.test" {
		t.Fatalf("loaded = %+v", loaded)
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(ServerConfigPath(dir))
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %o", st.Mode().Perm())
		}
	}
}

func TestLoadMissingConfigUsesDefaults(t *testing.T) {
	server, err := LoadServerConfig(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if server.SessionDays != 30 || server.Listen == "" {
		t.Fatalf("defaults = %+v", server)
	}
	client, err := LoadClientConfig(filepath.Join(t.TempDir(), "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if client.Servers == nil || len(client.Servers) != 0 {
		t.Fatalf("client defaults = %+v", client)
	}
}

func TestClientConfigAndTokenStore(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	cfg := ClientConfig{
		DefaultServer: "lan",
		Servers: map[string]ClientServer{
			"lan": {URL: "https://192.168.1.2:7443", CAFile: "lan-ca.crt", Fingerprint: "AA", Username: "alice"},
		},
	}
	if err := SaveClientConfig(path, cfg); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadClientConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.DefaultServer != "lan" || loaded.Servers["lan"].URL != cfg.Servers["lan"].URL ||
		loaded.Servers["lan"].Username != "alice" {
		t.Fatalf("loaded = %+v", loaded)
	}
	tokenPath := TokenStorePath(path)
	if err := SaveTokenStore(tokenPath, TokenStore{Tokens: map[string]string{"lan": "secret"}}); err != nil {
		t.Fatal(err)
	}
	tokens, err := LoadTokenStore(tokenPath)
	if err != nil {
		t.Fatal(err)
	}
	if tokens.Tokens["lan"] != "secret" {
		t.Fatalf("tokens = %+v", tokens)
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(tokenPath)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("token mode = %o", st.Mode().Perm())
		}
	}
	if got := ResolvePath(path, "lan-ca.crt"); got != filepath.Join(dir, "lan-ca.crt") {
		t.Fatalf("ResolvePath = %q", got)
	}
}

func TestDataDirFlag(t *testing.T) {
	dir, err := DataDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(dir) {
		t.Fatalf("path is not absolute: %q", dir)
	}
}
