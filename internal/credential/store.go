// Package credential stores the CLI's API token on the local machine.
//
// The token is what identifies a user to the platform: every account has its
// own token, and the platform resolves the user from the token alone. So the
// token is the only thing this package persists.
package credential

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Credential is what gets persisted.
type Credential struct {
	// Token authenticates the user. Required.
	Token string `json:"token"`
	// Endpoint is the API base URL the token was issued for. Optional —
	// it is a convenience for switching environments.
	Endpoint string `json:"endpoint,omitempty"`
}

// Store reads and writes the credential file.
type Store struct {
	// Path is the credential file path.
	Path string
}

// DefaultPath returns the credential file path.
//
// $TNT_CONFIG_DIR wins if set (used by tests and by anyone who wants the
// credential somewhere else). Otherwise it follows XDG, falling back to
// ~/.config/tnt/credentials.json.
func DefaultPath() string {
	if dir := os.Getenv("TNT_CONFIG_DIR"); dir != "" {
		return filepath.Join(dir, "credentials.json")
	}
	if dir := os.Getenv("XDG_CONFIG_HOME"); dir != "" {
		return filepath.Join(dir, "tnt", "credentials.json")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	return filepath.Join(home, ".config", "tnt", "credentials.json")
}

// NewStore returns a store at the default path.
func NewStore() *Store {
	return &Store{Path: DefaultPath()}
}

// ErrNotFound is returned by Load when there is no credential on disk.
var ErrNotFound = errors.New("not logged in")

// Load reads the credential.
//
// Returns ErrNotFound when the file does not exist — that is the normal
// state before `tnt auth login`.
func (s *Store) Load() (*Credential, error) {
	raw, err := os.ReadFile(s.Path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("read credential: %w", err)
	}

	var c Credential
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("parse credential %s: %w", s.Path, err)
	}
	if c.Token == "" {
		return nil, ErrNotFound
	}
	return &c, nil
}

// Save writes the credential, creating the directory if needed.
//
// The file is written 0600 — it holds a bearer token.
func (s *Store) Save(c *Credential) error {
	if c == nil || c.Token == "" {
		return errors.New("refusing to save an empty token")
	}
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o700); err != nil {
		return fmt.Errorf("create credential directory: %w", err)
	}

	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return fmt.Errorf("encode credential: %w", err)
	}
	raw = append(raw, '\n')

	if err := os.WriteFile(s.Path, raw, 0o600); err != nil {
		return fmt.Errorf("write credential: %w", err)
	}
	return nil
}

// Clear removes the credential file.
//
// Removing a file that is already gone is not an error — logging out twice
// should be fine.
func (s *Store) Clear() error {
	if err := os.Remove(s.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove credential: %w", err)
	}
	return nil
}
