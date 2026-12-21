package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gitea.com/tnthub/tnt/internal/platform"
)

func writeServerConfigFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "server.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadServerConfigDefaults(t *testing.T) {
	path := writeServerConfigFile(t, "")
	cfg, err := LoadServerConfig(path)
	if err != nil {
		t.Fatalf("LoadServerConfig failed: %v", err)
	}
	if cfg.Server.Address != DefaultServerAddr ||
		cfg.Server.Gateway != DefaultGatewayAddr ||
		cfg.Database.DSN != platform.DefaultStateDSN ||
		cfg.Blocks.Repository != "" ||
		!cfg.RequestLogEnabled() {
		t.Errorf("cfg = %+v", cfg)
	}
}

func TestLoadServerConfigFields(t *testing.T) {
	path := writeServerConfigFile(t, `
server:
  address: 0.0.0.0:9090
  gateway: 10.0.0.1:9443
database:
  dsn: root:pw@tcp(db:4000)/tnt
blocks:
  repository: s3://bucket
logging:
  requests: false
`)
	cfg, err := LoadServerConfig(path)
	if err != nil {
		t.Fatalf("LoadServerConfig failed: %v", err)
	}
	if cfg.Server.Address != "0.0.0.0:9090" ||
		cfg.Server.Gateway != "10.0.0.1:9443" ||
		cfg.Database.DSN != "root:pw@tcp(db:4000)/tnt" ||
		cfg.Blocks.Repository != "s3://bucket" ||
		cfg.RequestLogEnabled() {
		t.Errorf("cfg = %+v", cfg)
	}
}

func TestLoadServerConfigRejectsUnknownFields(t *testing.T) {
	path := writeServerConfigFile(t, "server:\n  not_a_field: true\n")
	_, err := LoadServerConfig(path)
	if err == nil || !strings.Contains(err.Error(), "not_a_field") {
		t.Fatalf("LoadServerConfig error = %v, want unknown field not_a_field", err)
	}
}

func TestLoadServerConfigRejectsMultipleDocuments(t *testing.T) {
	path := writeServerConfigFile(t, "server:\n  address: 127.0.0.1:0\n---\nserver:\n  address: 127.0.0.1:1\n")
	_, err := LoadServerConfig(path)
	if err == nil || !strings.Contains(err.Error(), "single YAML document") {
		t.Fatalf("LoadServerConfig error = %v, want single YAML document", err)
	}
}

func TestWriteDefaultServerConfigLoads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "services", "tnt-server.yaml")
	if err := WriteDefaultServerConfig(path); err != nil {
		t.Fatalf("WriteDefaultServerConfig failed: %v", err)
	}
	cfg, err := LoadServerConfig(path)
	if err != nil {
		t.Fatalf("LoadServerConfig failed: %v", err)
	}
	if cfg.Server.Address != DefaultServerAddr ||
		cfg.Server.Gateway != DefaultGatewayAddr ||
		cfg.Database.DSN != platform.DefaultStateDSN ||
		cfg.Blocks.Repository != "" ||
		!cfg.RequestLogEnabled() {
		t.Errorf("cfg = %+v", cfg)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o, want 600", info.Mode().Perm())
	}
}

func TestDefaultServerConfigPath(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TNT_CONFIG_DIR", dir)
	if got := DefaultServerConfigPath(); got != filepath.Join(dir, "server.yaml") {
		t.Errorf("DefaultServerConfigPath = %q, want %q", got, filepath.Join(dir, "server.yaml"))
	}
}
