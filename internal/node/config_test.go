package node

import (
	"os"
	"path/filepath"
	"testing"
)

func TestConfig_存下来再读出来(t *testing.T) {
	path := filepath.Join(t.TempDir(), "node.json")

	if err := SaveConfig(path, &Config{
		NodeID:   "nod_abc",
		Fleet:    "team",
		Host:     "web-01",
		Endpoint: "http://127.0.0.1:8080/api/v1",
	}); err != nil {
		t.Fatalf("SaveConfig failed: %v", err)
	}

	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if cfg.NodeID != "nod_abc" {
		t.Errorf("NodeID = %q, want %q", cfg.NodeID, "nod_abc")
	}
	if cfg.Fleet != "team" {
		t.Errorf("Fleet = %q, want %q", cfg.Fleet, "team")
	}
	if cfg.Host != "web-01" {
		t.Errorf("Host = %q, want %q", cfg.Host, "web-01")
	}
	if cfg.Endpoint != "http://127.0.0.1:8080/api/v1" {
		t.Errorf("Endpoint = %q, want the platform it joined", cfg.Endpoint)
	}
}

func TestConfig_没入网就是没入网(t *testing.T) {
	path := filepath.Join(t.TempDir(), "node.json")

	if _, err := LoadConfig(path); err != ErrNotConnected {
		t.Errorf("error = %v, want %v", err, ErrNotConnected)
	}
}

func TestConfig_没有机群的文件不算入网(t *testing.T) {
	path := filepath.Join(t.TempDir(), "node.json")
	if err := os.WriteFile(path, []byte(`{"host":"web-01"}`), 0o644); err != nil {
		t.Fatalf("write the node file: %v", err)
	}

	if _, err := LoadConfig(path); err != ErrNotConnected {
		t.Errorf("error = %v, want %v", err, ErrNotConnected)
	}
}

func TestConfig_清掉两次也不算错(t *testing.T) {
	path := filepath.Join(t.TempDir(), "node.json")

	if err := ClearConfig(path); err != nil {
		t.Fatalf("ClearConfig failed: %v", err)
	}
	if err := ClearConfig(path); err != nil {
		t.Fatalf("clearing twice should not be an error: %v", err)
	}
}

func TestDefaultConfigPath_在凭据文件旁边(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TNT_CONFIG_DIR", dir)

	if got := DefaultConfigPath(); got != filepath.Join(dir, "node.json") {
		t.Errorf("DefaultConfigPath = %q, want it next to the credential file", got)
	}
}
