// Package project keeps the projects this machine knows about.
//
// A project is a key pair. The private key stays here, on this machine; the
// platform keeps the public key and nothing else. The two halves of the
// local state are kept apart:
//
//	~/.config/tnt/config.json    which projects exist, which one is current
//	~/.config/tnt/keys/<name>.json   the private key of one project
//
// The config file is read by people — it is the thing you look at when
// you wonder which project you are on. The key file is not: it is written
// 0600 and nobody reads it but the client.
//
// A machine may know several projects and use one of them at a time. The
// current one is the default, the way a profile is in other tools; a
// command may pick another with --project, and an unattended run may
// carry the key in the environment instead of in a file at all.
package project

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gitea.com/tnthub/tnt/internal/sign"
)

// ErrNotFound is returned when there is no project to be found.
//
// It is the normal state before the first `tnt project create`.
var ErrNotFound = errors.New("no project")

// Entry is what the config file knows about one project.
//
// The public key is here so that a person can compare it with the
// platform's copy. The private key is not: it lives in the key file.
type Entry struct {
	// ID is the project's identity.
	ID string `json:"id"`
	// Endpoint is the platform this project belongs to.
	Endpoint string `json:"endpoint,omitempty"`
	// PublicKey is the project's public key, in base64url.
	PublicKey string `json:"public_key"`
}

// Config is the local configuration: the projects and the current one.
type Config struct {
	// Current is the name of the project commands use by default.
	Current string `json:"current"`
	// Projects are the projects this machine knows, by name.
	Projects map[string]Entry `json:"projects"`
}

// Key is the private half of a project.
//
// It is written 0600 and it never goes to the platform.
type Key struct {
	// ID is the project the key belongs to.
	ID string `json:"id"`
	// PublicKey is the public half, in base64url.
	PublicKey string `json:"public_key"`
	// PrivateKey is the seed, in base64url. Everything else is derived
	// from it.
	PrivateKey string `json:"private_key"`
}

// Keypair rebuilds the key pair from the stored seed.
func (k *Key) Keypair() (sign.Keypair, error) {
	if k == nil {
		return sign.Keypair{}, ErrNotFound
	}
	seed, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(k.PrivateKey))
	if err != nil {
		return sign.Keypair{}, fmt.Errorf("decode the private key: %w", err)
	}
	if len(seed) != 32 {
		return sign.Keypair{}, fmt.Errorf("a private key is 32 bytes, got %d", len(seed))
	}
	return sign.FromSeed(seed), nil
}

// Store is the local project store.
type Store struct {
	// ConfigPath is the path of the config file.
	ConfigPath string
	// KeyDir is the directory the key files live in.
	KeyDir string
}

// DefaultConfigPath returns the path of the config file.
//
// $TNT_CONFIG_DIR wins if set — that is how the tests move the whole
// configuration somewhere of their own, and how anybody who wants to keep
// it elsewhere does. Otherwise it follows XDG, falling back to
// ~/.config/tnt/config.json.
func DefaultConfigPath() string {
	if dir := os.Getenv("TNT_CONFIG_DIR"); dir != "" {
		return filepath.Join(dir, "config.json")
	}
	if dir := os.Getenv("XDG_CONFIG_HOME"); dir != "" {
		return filepath.Join(dir, "tnt", "config.json")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	return filepath.Join(home, ".config", "tnt", "config.json")
}

// DefaultKeyDir returns the directory the key files live in.
func DefaultKeyDir() string {
	if dir := os.Getenv("TNT_CONFIG_DIR"); dir != "" {
		return filepath.Join(dir, "keys")
	}
	if dir := os.Getenv("XDG_CONFIG_HOME"); dir != "" {
		return filepath.Join(dir, "tnt", "keys")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	return filepath.Join(home, ".config", "tnt", "keys")
}

// NewStore returns a store at the default paths.
func NewStore() *Store {
	return &Store{ConfigPath: DefaultConfigPath(), KeyDir: DefaultKeyDir()}
}

// Load reads the config file.
//
// It returns ErrNotFound when there is no config file — the normal state
// before the first project is created.
func (s *Store) Load() (*Config, error) {
	raw, err := os.ReadFile(s.ConfigPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("read the project config: %w", err)
	}
	var c Config
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("parse the project config %s: %w", s.ConfigPath, err)
	}
	if c.Projects == nil {
		c.Projects = map[string]Entry{}
	}
	return &c, nil
}

// Save writes the config file.
func (s *Store) Save(c *Config) error {
	if c == nil {
		return errors.New("refusing to save an empty project config")
	}
	if err := os.MkdirAll(filepath.Dir(s.ConfigPath), 0o700); err != nil {
		return fmt.Errorf("create the project directory: %w", err)
	}
	if c.Projects == nil {
		c.Projects = map[string]Entry{}
	}
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the project config: %w", err)
	}
	raw = append(raw, '\n')
	if err := os.WriteFile(s.ConfigPath, raw, 0o600); err != nil {
		return fmt.Errorf("write the project config: %w", err)
	}
	return nil
}

// LoadKey reads the key of one project.
func (s *Store) LoadKey(name string) (*Key, error) {
	raw, err := os.ReadFile(s.keyPath(name))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("read the key of project %s: %w", name, err)
	}
	var k Key
	if err := json.Unmarshal(raw, &k); err != nil {
		return nil, fmt.Errorf("parse the key of project %s: %w", name, err)
	}
	return &k, nil
}

// SaveKey writes the key of one project.
//
// The file is 0600: it holds the private key.
func (s *Store) SaveKey(name string, k *Key) error {
	if k == nil || strings.TrimSpace(k.PrivateKey) == "" {
		return errors.New("refusing to save an empty key")
	}
	if err := os.MkdirAll(s.KeyDir, 0o700); err != nil {
		return fmt.Errorf("create the key directory: %w", err)
	}
	raw, err := json.MarshalIndent(k, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the key of project %s: %w", name, err)
	}
	raw = append(raw, '\n')
	if err := os.WriteFile(s.keyPath(name), raw, 0o600); err != nil {
		return fmt.Errorf("write the key of project %s: %w", name, err)
	}
	return nil
}

// RemoveKey deletes the key of one project.
//
// A key that is already gone is not an error.
func (s *Store) RemoveKey(name string) error {
	if err := os.Remove(s.keyPath(name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove the key of project %s: %w", name, err)
	}
	return nil
}

// keyPath is where the key of one project lives.
func (s *Store) keyPath(name string) string {
	return filepath.Join(s.KeyDir, name+".json")
}

// Credential is what a command signs with.
type Credential struct {
	// Name is the local name of the project.
	Name string
	// ID is the project's identity.
	ID string
	// Endpoint is the platform the project belongs to.
	Endpoint string
	// Key signs the requests.
	Key sign.Keypair
}

// Select returns the credential a command should speak for.
//
// The name comes from the command line or from the environment; the key
// may come from the environment too, which is how an unattended run
// works — no files, no home directory, two variables.
//
// The order is:
//
//  1. TNT_PROJECT_KEY: the key itself. The project id comes with it, or
//     is derived from the key.
//  2. The name: --project, then TNT_PROJECT, then the current project.
//  3. The key file of that project.
//
// A project that is named but has no key is an error: the name is there
// and the secret is not, and guessing is not what this is for.
func (s *Store) Select(name string) (*Credential, error) {
	// The key in the environment wins: it is the more specific thing,
	// and it is what an unattended run has.
	if seedText := strings.TrimSpace(os.Getenv("TNT_PROJECT_KEY")); seedText != "" {
		seed, err := base64.RawURLEncoding.DecodeString(seedText)
		if err != nil {
			return nil, fmt.Errorf("TNT_PROJECT_KEY is not a key: %w", err)
		}
		if len(seed) != 32 {
			return nil, fmt.Errorf("TNT_PROJECT_KEY is %d bytes, a key is 32", len(seed))
		}
		key := sign.FromSeed(seed)
		id := strings.TrimSpace(os.Getenv("TNT_PROJECT_ID"))
		if id == "" {
			// A project that never rotated is named after its key.
			id = key.ID()
		}
		return &Credential{
			Name: name,
			ID:   id,
			Key:  key,
		}, nil
	}

	config, err := s.Load()
	if err != nil {
		return nil, err
	}
	if name == "" {
		name = strings.TrimSpace(os.Getenv("TNT_PROJECT"))
	}
	if name == "" {
		name = config.Current
	}
	if name == "" {
		return nil, ErrNotFound
	}

	entry, ok := config.Projects[name]
	if !ok {
		return nil, fmt.Errorf("%w named %s", ErrNotFound, name)
	}
	key, err := s.LoadKey(name)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, fmt.Errorf("%w named %s has no key on this machine", ErrNotFound, name)
		}
		return nil, err
	}
	pair, err := key.Keypair()
	if err != nil {
		return nil, err
	}
	return &Credential{
		Name:     name,
		ID:       entry.ID,
		Endpoint: entry.Endpoint,
		Key:      pair,
	}, nil
}

// Entry returns what the config file knows about one project.
func (s *Store) Entry(name string) (*Entry, error) {
	config, err := s.Load()
	if err != nil {
		return nil, err
	}
	entry, ok := config.Projects[name]
	if !ok {
		return nil, fmt.Errorf("%w named %s", ErrNotFound, name)
	}
	return &entry, nil
}

// Current returns what the config file knows about the current project.
func (s *Store) Current() (*Entry, error) {
	config, err := s.Load()
	if err != nil {
		return nil, err
	}
	if config.Current == "" {
		return nil, ErrNotFound
	}
	entry, ok := config.Projects[config.Current]
	if !ok {
		return nil, fmt.Errorf("%w named %s", ErrNotFound, config.Current)
	}
	return &entry, nil
}

// CurrentName returns the name of the current project.
func (s *Store) CurrentName() (string, error) {
	config, err := s.Load()
	if err != nil {
		return "", err
	}
	if config.Current == "" {
		return "", ErrNotFound
	}
	return config.Current, nil
}

// Put adds or replaces a project in the config file.
//
// The current project is set when there is none: a machine that has just
// made its first project has to be able to use it.
func (s *Store) Put(name string, entry Entry) error {
	config, err := s.Load()
	if err != nil {
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		config = &Config{}
	}
	if config.Projects == nil {
		config.Projects = map[string]Entry{}
	}
	config.Projects[name] = entry
	if config.Current == "" {
		config.Current = name
	}
	return s.Save(config)
}

// Use makes a project the current one.
func (s *Store) Use(name string) error {
	config, err := s.Load()
	if err != nil {
		return err
	}
	if _, ok := config.Projects[name]; !ok {
		return fmt.Errorf("%w named %s", ErrNotFound, name)
	}
	config.Current = name
	return s.Save(config)
}

// Forget removes a project from this machine.
//
// The key goes with it: a project without a key is of no use here.
func (s *Store) Forget(name string) error {
	config, err := s.Load()
	if err != nil {
		return err
	}
	if _, ok := config.Projects[name]; !ok {
		return fmt.Errorf("%w named %s", ErrNotFound, name)
	}
	delete(config.Projects, name)
	if config.Current == name {
		config.Current = ""
		for other := range config.Projects {
			config.Current = other
			break
		}
	}
	if err := s.Save(config); err != nil {
		return err
	}
	return s.RemoveKey(name)
}

// Names returns the names of the local projects, in order.
func (c *Config) Names() []string {
	names := make([]string, 0, len(c.Projects))
	for name := range c.Projects {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
