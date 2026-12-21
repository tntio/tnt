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
		!cfg.RequestLogEnabled() ||
		cfg.Quotas.MaxProjects != 0 ||
		cfg.Quotas.MaxBlocksPerProject != 0 ||
		cfg.Quotas.MaxBlockSize != "" ||
		cfg.MaxBlockSizeBytes() != 0 {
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
quotas:
  max_projects: 10
  max_blocks_per_project: 3
  max_block_size: 100G
`)
	cfg, err := LoadServerConfig(path)
	if err != nil {
		t.Fatalf("LoadServerConfig failed: %v", err)
	}
	if cfg.Server.Address != "0.0.0.0:9090" ||
		cfg.Server.Gateway != "10.0.0.1:9443" ||
		cfg.Database.DSN != "root:pw@tcp(db:4000)/tnt" ||
		cfg.Blocks.Repository != "s3://bucket" ||
		cfg.RequestLogEnabled() ||
		cfg.Quotas.MaxProjects != 10 ||
		cfg.Quotas.MaxBlocksPerProject != 3 ||
		cfg.Quotas.MaxBlockSize != "100G" ||
		cfg.MaxBlockSizeBytes() != 100<<30 {
		t.Errorf("cfg = %+v", cfg)
	}
}

func TestLoadServerConfigQuotaValidation(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{"negative projects", "quotas:\n  max_projects: -1\n"},
		{"negative blocks", "quotas:\n  max_blocks_per_project: -1\n"},
		{"invalid size", "quotas:\n  max_block_size: huge\n"},
		{"too big", "quotas:\n  max_block_size: 17T\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeServerConfigFile(t, tc.body)
			if _, err := LoadServerConfig(path); err == nil {
				t.Fatalf("LoadServerConfig accepted %q", tc.body)
			}
		})
	}

	path := writeServerConfigFile(t, "quotas:\n  max_block_size: \"0\"\n")
	cfg, err := LoadServerConfig(path)
	if err != nil {
		t.Fatalf("LoadServerConfig failed: %v", err)
	}
	if cfg.MaxBlockSizeBytes() != 0 {
		t.Errorf("MaxBlockSizeBytes = %d, want 0", cfg.MaxBlockSizeBytes())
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
		!cfg.RequestLogEnabled() ||
		cfg.Quotas.MaxProjects != 0 ||
		cfg.Quotas.MaxBlocksPerProject != 0 ||
		cfg.MaxBlockSizeBytes() != 0 {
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
