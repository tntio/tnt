package node

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrNotConnected is returned when the machine has not joined a fleet yet.
var ErrNotConnected = errors.New("this machine is not connected to a fleet")

// Config is what the local node keeps.
//
// It is the record of one join: which fleet this machine serves, what the
// platform calls it, and which platform it talked to. There is no secret
// in here — the key stays in the project's key file — so the file is
// readable.
type Config struct {
	// NodeID is the id the platform gave this machine.
	NodeID string `json:"node_id"`
	// Fleet is the fleet this machine serves.
	Fleet string `json:"fleet"`
	// FleetID is that fleet's id.
	//
	// The name is what the machine says when it says hello — it is the
	// fleet it was told to serve — and the id is what the platform's
	// API takes.
	FleetID string `json:"fleet_id,omitempty"`
	// Host is the machine's name.
	Host string `json:"host"`
	// Endpoint is the platform API this machine joined through.
	Endpoint string `json:"endpoint,omitempty"`
	// FleetDir is where this machine keeps the rootfs and the boxes.
	//
	// It is the machine's own: a box that moves to another machine
	// keeps its files only when both machines keep the fleet
	// directory in the same shared place.
	FleetDir string `json:"fleet_dir,omitempty"`
}

// DefaultConfigPath returns the node file path.
//
// It sits next to the credential file, so $TNT_CONFIG_DIR moves both.
func DefaultConfigPath() string {
	if dir := os.Getenv("TNT_CONFIG_DIR"); dir != "" {
		return filepath.Join(dir, "node.json")
	}
	if dir := os.Getenv("XDG_CONFIG_HOME"); dir != "" {
		return filepath.Join(dir, "tnt", "node.json")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	return filepath.Join(home, ".config", "tnt", "node.json")
}

// Host returns the machine's name, the way the node reports it.
func Host() string {
	host, err := os.Hostname()
	if err != nil || strings.TrimSpace(host) == "" {
		return "unknown"
	}
	return host
}

// LoadConfig reads the node file.
//
// It returns ErrNotConnected when the machine has not joined a fleet —
// that is the normal state before `tnt fleet connect`.
func LoadConfig(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotConnected
		}
		return nil, fmt.Errorf("read the node file: %w", err)
	}

	var c Config
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("parse the node file %s: %w", path, err)
	}
	if strings.TrimSpace(c.Fleet) == "" {
		return nil, ErrNotConnected
	}
	return &c, nil
}

// SaveConfig writes the node file.
func SaveConfig(path string, c *Config) error {
	if c == nil || strings.TrimSpace(c.Fleet) == "" {
		return errors.New("refusing to save a node without a fleet")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create the node directory: %w", err)
	}

	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the node file: %w", err)
	}
	raw = append(raw, '\n')

	if err := os.WriteFile(path, raw, 0o644); err != nil {
		return fmt.Errorf("write the node file: %w", err)
	}
	return nil
}

// ClearConfig removes the node file.
//
// Removing a file that is already gone is not an error — disconnecting
// twice should be fine.
func ClearConfig(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove the node file: %w", err)
	}
	return nil
}
