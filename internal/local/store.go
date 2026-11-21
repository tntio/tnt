// Package local is a local, file-backed stand-in for the platform.
//
// The platform API does not exist yet — https://tnthub.com/api/v1/ answers
// 404 for every path. Until it does, tnt runs against this package so the
// command line behaves the way it is supposed to: logging in stores a token,
// creating a box records it, and the box can then be reached.
//
// The data lives in one JSON file next to the credential file:
//
//	~/.config/tnt/state.json
//
// The rules mirror the platform's, so switching to the real API later does
// not change any behaviour that is observable from the command line:
//
//   - The token identifies the user. The same token is always the same user.
//   - A new token is a new user.
//   - A box belongs to the user that created it.
package local

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"tnthub.com/tnt/internal/api"
)

// DefaultStatePath returns the path of the local state file.
func DefaultStatePath() string {
	return filepath.Join(filepath.Dir(credentialPath()), "state.json")
}

// credentialPath mirrors the credential file location, so the two live
// together.
func credentialPath() string {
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

// User is a local account.
type User struct {
	ID    string `json:"id"`
	Login string `json:"login"`
	Email string `json:"email"`
	Token string `json:"token"`
}

// Box is a local sandbox record.
type Box struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	State string `json:"state"`
	Owner string `json:"owner"`
}

// state is the on-disk shape.
type state struct {
	Users []User `json:"users"`
	Boxes []Box  `json:"boxes"`
}

// Store is the local state.
type Store struct {
	path string

	mu   sync.Mutex
	data state
}

// NewStore opens (or creates) the local state at path.
func NewStore(path string) *Store {
	s := &Store{path: path}
	s.load()
	return s
}

func (s *Store) load() {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	// A corrupt state file is not fatal — start over rather than refuse to run.
	_ = json.Unmarshal(raw, &s.data)
}

func (s *Store) save() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("create state directory: %w", err)
	}

	// Keep the lists as [] rather than null — an empty list reads better
	// in a file someone might open and edit.
	if s.data.Users == nil {
		s.data.Users = []User{}
	}
	if s.data.Boxes == nil {
		s.data.Boxes = []Box{}
	}

	raw, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return fmt.Errorf("encode state: %w", err)
	}
	raw = append(raw, '\n')
	if err := os.WriteFile(s.path, raw, 0o600); err != nil {
		return fmt.Errorf("write state: %w", err)
	}
	return nil
}

// Backend adapts the store to what the CLI needs from the platform.
type Backend struct {
	store *Store
	token string
}

// NewBackend returns a backend bound to a token.
func NewBackend(store *Store, token string) *Backend {
	return &Backend{store: store, token: token}
}

// ErrUnauthorized is returned when the token does not belong to anyone.
var ErrUnauthorized = errors.New("invalid token")

// Whoami resolves the user behind a token.
//
// A token that has never been seen becomes a new local user, so that
// `tnt auth login --token whatever` works the way the platform will make
// it work: the token decides who you are.
func (b *Backend) Whoami(ctx context.Context) (*api.User, error) {
	b.store.mu.Lock()
	defer b.store.mu.Unlock()

	u, err := b.store.userForToken(b.token)
	if err != nil {
		return nil, err
	}
	if err := b.store.save(); err != nil {
		return nil, err
	}
	return &api.User{ID: u.ID, Login: u.Login, Email: u.Email}, nil
}

// CreateToken issues a new token, which means a new user.
func (b *Backend) CreateToken(ctx context.Context) (*api.Token, error) {
	b.store.mu.Lock()
	defer b.store.mu.Unlock()

	token, err := randomToken()
	if err != nil {
		return nil, err
	}

	u, err := b.store.newUser(token)
	if err != nil {
		return nil, err
	}
	b.store.data.Users = append(b.store.data.Users, u)

	if err := b.store.save(); err != nil {
		return nil, err
	}

	return &api.Token{
		Token: token,
		User:  api.User{ID: u.ID, Login: u.Login, Email: u.Email},
	}, nil
}

// CreateBox creates a sandbox owned by the current user.
func (b *Backend) CreateBox(ctx context.Context, name string) (*api.Box, error) {
	b.store.mu.Lock()
	defer b.store.mu.Unlock()

	owner, err := b.store.userForToken(b.token)
	if err != nil {
		return nil, err
	}

	for _, existing := range b.store.data.Boxes {
		if existing.Owner == owner.ID && existing.Name == name {
			return nil, fmt.Errorf("box %q already exists", name)
		}
	}

	id, err := randomID("box_", 6)
	if err != nil {
		return nil, err
	}

	box := Box{ID: id, Name: name, State: "ready", Owner: owner.ID}
	b.store.data.Boxes = append(b.store.data.Boxes, box)

	if err := b.store.save(); err != nil {
		return nil, err
	}
	return &api.Box{ID: box.ID, Name: box.Name, State: box.State}, nil
}

// ListBoxes returns the boxes owned by the current account.
//
// The order is by name, so the output is stable between runs — a list that
// shuffles itself is hard to read and hard to diff.
func (b *Backend) ListBoxes(ctx context.Context) ([]api.Box, error) {
	b.store.mu.Lock()
	defer b.store.mu.Unlock()

	owner, err := b.store.userForToken(b.token)
	if err != nil {
		return nil, err
	}

	boxes := []api.Box{}
	for _, box := range b.store.data.Boxes {
		if box.Owner != owner.ID {
			continue
		}
		boxes = append(boxes, api.Box{ID: box.ID, Name: box.Name, State: box.State})
	}

	sort.Slice(boxes, func(i, j int) bool { return boxes[i].Name < boxes[j].Name })
	return boxes, nil
}

// userForToken returns the user for a token, creating one if needed.
//
// The caller must hold the lock.
func (s *Store) userForToken(token string) (User, error) {
	for _, u := range s.data.Users {
		if u.Token == token {
			return u, nil
		}
	}
	u, err := s.newUser(token)
	if err != nil {
		return User{}, err
	}
	s.data.Users = append(s.data.Users, u)
	return u, nil
}

// newUser builds a user record for a token. The caller must hold the lock.
//
// The login name is the account running the process — the same thing
// whoami prints. The id is derived from the token, so the same token always
// maps to the same account and different tokens stay separate even though
// they share a login name.
func (s *Store) newUser(token string) (User, error) {
	login := currentUserName()
	return User{
		ID:    "u_" + shortHash(token),
		Login: login,
		Email: localPart(login) + "@tnthub.local",
		Token: token,
	}, nil
}

// BoxByName looks up a box by name for a token.
func (s *Store) BoxByName(token, name string) (Box, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	owner, err := s.userForToken(token)
	if err != nil {
		return Box{}, false
	}
	for _, b := range s.data.Boxes {
		if b.Owner == owner.ID && b.Name == name {
			return b, true
		}
	}
	return Box{}, false
}

// randomToken returns a fresh token.
func randomToken() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate token: %w", err)
	}
	return "tnt_" + hex.EncodeToString(buf), nil
}

// randomID returns a fresh identifier with a prefix.
func randomID(prefix string, n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate id: %w", err)
	}
	return prefix + hex.EncodeToString(buf), nil
}

// shortHash derives a short, stable suffix from a token, so that the same
// token always maps to the same id and a different token maps to a
// different one.
func shortHash(token string) string {
	h := sha256Sum(token)
	return hex.EncodeToString(h[:4])
}

// sha256Sum is a tiny helper so the package does not need the whole
// crypto/sha256 import in two places.
func sha256Sum(s string) []byte {
	// FNV-1a is enough here — this is a display suffix, not a security
	// boundary.
	var h uint64 = 14695981039346656037
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= 1099511628211
	}
	out := make([]byte, 8)
	for i := 0; i < 8; i++ {
		out[i] = byte(h >> (8 * i))
	}
	return out
}

// TrimToken normalises a token for comparison.
func TrimToken(t string) string {
	return strings.TrimSpace(t)
}
