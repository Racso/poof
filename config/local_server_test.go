package config

import (
	"os"
	"path/filepath"
	"testing"
)

// withServerFile points serverConfigFile at a temp file holding content
// ("" means no file) and isolates the client config from the real one.
func withServerFile(t *testing.T, content string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "client"))
	t.Setenv("HOME", dir)
	t.Setenv("POOF_CONFIG", "")
	t.Setenv("POOF_SERVER", "")
	t.Setenv("POOF_TOKEN", "")
	t.Setenv("SUDO_USER", "")
	path := filepath.Join(dir, "server.toml")
	if content != "" {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	old := serverConfigFile
	serverConfigFile = path
	t.Cleanup(func() { serverConfigFile = old })
}

func TestLoadClientDefaultsToLocalOnServerMachine(t *testing.T) {
	withServerFile(t, "token = \"abc\"\n")
	cfg, err := LoadClient("", false)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.IsLocal() {
		t.Fatalf("server = %q, want local", cfg.Server)
	}
	if got := LocalServerToken(); got != "abc" {
		t.Fatalf("LocalServerToken = %q, want abc", got)
	}
}

func TestLoadClientNoServerFileStaysUnconfigured(t *testing.T) {
	withServerFile(t, "")
	cfg, err := LoadClient("", false)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server != "" {
		t.Fatalf("server = %q, want empty", cfg.Server)
	}
	if got := LocalServerToken(); got != "" {
		t.Fatalf("LocalServerToken = %q, want empty", got)
	}
}

func TestLoadClientExplicitServerWins(t *testing.T) {
	withServerFile(t, "token = \"abc\"\n")
	t.Setenv("POOF_SERVER", "https://elsewhere.example")
	cfg, err := LoadClient("", false)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server != "https://elsewhere.example" {
		t.Fatalf("server = %q", cfg.Server)
	}
}
