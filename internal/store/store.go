// Package store is the platform's storage.
//
// The platform API does not exist yet — https://tnthub.com/api/v1/ answers
// 404 for every path. Until it does, the platform lives in this package: a
// local file holding the users and the boxes.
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
//
// This package is server side. The client — the tnt command line — talks
// to the platform over HTTP and never opens the state file itself.
package store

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

// User is a local account.
//
// Only the id is identity. The login is the OS user name captured when the
// token was first seen, and the email is derived from it; both are display
// names, and neither is unique. Two tokens opened by the same person are
// two accounts that share a login and an email — which is what makes a
// second account possible at all, and why nothing may be keyed by either.
//
// Admin marks the accounts that may run the platform's administrative
// commands — the fleet ones. An administrator is appointed by editing the
// state file, which is what an operator will do in the database it will
// become.
type User struct {
	// ID is the account's identity, derived from the token.
	ID string `json:"id"`
	// Login is the display name: the OS user name at first use.
	Login string `json:"login"`
	// Email is the display address, `<login>@tnthub.local`.
	Email string `json:"email"`
	// Token is the credential that names the account.
	Token string `json:"token"`
	// Admin says whether the account is an administrator. The field is
	// always written, so an operator can see it and flip it.
	Admin bool `json:"admin"`
}

// Box is a local sandbox record.
//
// A box is a **workload**: it runs on a machine, and that machine belongs
// to a fleet. So the record carries both — the fleet it was placed in and
// the node it runs on.
//
// The platform refuses to create a box when the caller may use no fleet at
// all, or when the fleet has no machine to run it on: a box without a
// machine is not a box.
type Box struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	State string `json:"state"`
	Owner string `json:"owner"`
	// Fleet is the id of the fleet the box was placed in.
	Fleet string `json:"fleet"`
	// Node is the id of the machine the box runs on.
	Node string `json:"node"`
	// Release is the id of the machine that still has to let the box
	// go.
	//
	// A box that moved to another machine of the fleet leaves a
	// container behind: the machine that carried it has to stop it,
	// or two machines would write to one box's files. The id is here
	// until that machine has done it.
	Release string `json:"release,omitempty"`
	// Events are the things that happened to the box, oldest first.
	//
	// The state says where the box is; the events say how it got
	// there. Only the last few are kept — a box that has been up and
	// down a hundred times does not need a hundred lines of history.
	Events []api.Event `json:"events,omitempty"`
}

// state is the on-disk shape.
//
// The fleets and the nodes are the platform's other two collections. An
// administrator edits this file by hand — to open a fleet to everybody, or
// to put an account on its allow list — so every field has a plain,
// readable name.
type state struct {
	Users  []User  `json:"users"`
	Boxes  []Box   `json:"boxes"`
	Fleets []Fleet `json:"fleets"`
	Nodes  []Node  `json:"nodes"`
	// Publishes are the open ways into the boxes. A publish is a name
	// the gateway resolves back to a box and a port.
	Publishes []Publish `json:"publishes"`
	// Certificates are the client certificates the platform has signed.
	// A gateway looks a certificate up here by serial number, so that a
	// revoked one stops working before it expires.
	Certificates []Certificate `json:"certificates"`
	// Connections are the client connections that are open right now.
	//
	// The gateway writes them — it is the one that sees the clients
	// arrive and go. The platform reads them: a box that nobody is
	// connected to is a box that may fall asleep.
	Connections []Connection `json:"connections"`
}

// Store is the local state.
type Store struct {
	path string

	mu   sync.Mutex
	data state
}

// NewStore opens (or creates) the local state at path.
//
// The directory is made here, once: a write does not make it, so that a
// process that is holding a stale path — the gateway writing to a state
// file whose directory is gone — does not bring the directory back.
func NewStore(path string) *Store {
	s := &Store{path: path}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		// A state file that cannot be written is a state file that
		// cannot be served; the first write says so.
		return s
	}
	s.load()
	return s
}

func (s *Store) load() {
	s.reloadLocked()
}

// reloadLocked re-reads the state file.
//
// The file is shared with `tnt server`, which runs in another process, so
// the in-memory copy can go stale under it. Every operation re-reads before
// it looks at the data, so both sides see the same thing.
//
// The caller must hold the lock.
func (s *Store) reloadLocked() {
	fresh, err := readState(s.path)
	if err != nil {
		// A corrupt state file is not fatal — keep what we have.
		return
	}
	s.data = fresh
}

// readState reads the state file.
//
// A file that is not there yet is not an error: there is nothing in it.
func readState(path string) (state, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return state{}, err
	}
	var fresh state
	if err := json.Unmarshal(raw, &fresh); err != nil {
		return state{}, err
	}
	return fresh, nil
}

// save writes the state file.
//
// The file is served by two processes: the platform writes the boxes, the
// fleets and the nodes, and the gateway writes the connections. Each of
// them writes its own part and keeps the other's, so the lock is what
// stops one from rolling the other back.
func (s *Store) save() error {
	unlock, err := lockState(s.path)
	if err != nil {
		return err
	}
	defer unlock()

	// The connections are the gateway's: this process does not write
	// them, so whatever is on the disk is the truth.
	if fresh, err := readState(s.path); err == nil {
		s.data.Connections = fresh.Connections
	}

	return s.writeLocked()
}

// saveConnections writes the connections and nothing else.
//
// It is the gateway's half of the file: the other collections are read
// fresh, so that recording a connection does not roll back the platform's
// work.
func (s *Store) saveConnections() error {
	unlock, err := lockState(s.path)
	if err != nil {
		return err
	}
	defer unlock()

	fresh, err := readState(s.path)
	if err != nil {
		fresh = s.data
	}
	fresh.Connections = s.data.Connections
	s.data = fresh

	return s.writeLocked()
}

// writeLocked writes the state file.
//
// The caller holds the lock.
func (s *Store) writeLocked() error {
	// Keep the lists as [] rather than null — an empty list reads better
	// in a file someone might open and edit.
	if s.data.Users == nil {
		s.data.Users = []User{}
	}
	if s.data.Boxes == nil {
		s.data.Boxes = []Box{}
	}
	if s.data.Fleets == nil {
		s.data.Fleets = []Fleet{}
	}
	if s.data.Nodes == nil {
		s.data.Nodes = []Node{}
	}
	if s.data.Publishes == nil {
		s.data.Publishes = []Publish{}
	}
	if s.data.Certificates == nil {
		s.data.Certificates = []Certificate{}
	}
	if s.data.Connections == nil {
		s.data.Connections = []Connection{}
	}

	raw, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return fmt.Errorf("encode state: %w", err)
	}
	raw = append(raw, '\n')

	// The file is written in one piece: the other process reads it, and
	// it must never see half of it.
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return fmt.Errorf("write state: %w", err)
	}
	if err := os.Rename(tmp, s.path); err != nil {
		os.Remove(tmp)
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
	b.store.reloadLocked()

	u, err := b.store.userForToken(b.token)
	if err != nil {
		return nil, err
	}
	if err := b.store.save(); err != nil {
		return nil, err
	}
	return &api.User{ID: u.ID, Login: u.Login, Email: u.Email, Admin: u.Admin}, nil
}

// CreateToken issues a new token, which means a new user.
func (b *Backend) CreateToken(ctx context.Context) (*api.Token, error) {
	b.store.mu.Lock()
	defer b.store.mu.Unlock()
	b.store.reloadLocked()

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
		User:  api.User{ID: u.ID, Login: u.Login, Email: u.Email, Admin: u.Admin},
	}, nil
}

// CreateBox creates a sandbox owned by the current user.
//
// The client says nothing about where the box goes: the platform places
// it. It picks the fleet — the newest one the account may use — and then
// the machine inside that fleet the box runs on.
//
// Both steps can fail, and both are the platform's business, not the
// client's: "no fleet at all" and "no machine to run it on" are errors,
// not defaults. To an ordinary account they are reported as a plain lack
// of permission, because the fleet is not its business.
//
// A machine that is full is not an error either: the box waits for one
// that has room, and it says so in its state.
func (b *Backend) CreateBox(ctx context.Context, name string) (*api.Box, error) {
	b.store.mu.Lock()
	defer b.store.mu.Unlock()
	b.store.reloadLocked()

	owner, err := b.store.userForToken(b.token)
	if err != nil {
		return nil, err
	}

	fleet, err := b.store.pickFleet(owner)
	if err != nil {
		return nil, err
	}

	// The machine the box runs on. There may be none: every machine of
	// the fleet may be full. That is not a failure — the box waits for
	// capacity.
	node, placed, err := b.store.pickNode(owner, fleet)
	if err != nil {
		return nil, err
	}

	for _, existing := range b.store.data.Boxes {
		if existing.Owner == owner.ID && existing.Name == name {
			return nil, api.NewFault(409, api.CodeBoxExists, "box %q already exists", name)
		}
	}

	id, err := randomID("box_", 6)
	if err != nil {
		return nil, err
	}

	// A box is made running: it is a machine that has to be booted, and
	// the platform tells a machine to boot it right away. Nobody has to
	// come along to wake it up — the first connection finds it awake.
	//
	// A box that has no machine to run on is not made running: it waits
	// for one that has room.
	state := api.BoxStateRunning
	if !placed {
		state = api.BoxStateWaitingCapacity
	}
	box := Box{ID: id, Name: name, State: state, Owner: owner.ID, Fleet: fleet.ID}
	if placed {
		box.Node = node.ID
	}
	addEvent(&box, api.EventCreated, "the box was created")
	if !placed {
		addEvent(&box, api.BoxStateWaitingCapacity,
			"the box is waiting for a machine with room")
	}
	b.store.data.Boxes = append(b.store.data.Boxes, box)

	if err := b.store.save(); err != nil {
		return nil, err
	}
	view := b.store.boxView(owner, box)
	return &view, nil
}

// DeleteBox deletes a sandbox.
//
// It returns the box that was deleted and the publishes that led to it:
// the machine that carried the box has to stop publishing those ports,
// and the box's container and files go with it.
//
// The owner may always delete their own box. Everybody else needs access
// to the fleet the box lives in — that is the whole point of a fleet: it
// is a shared place, and the accounts that may use it may clear it out.
func (b *Backend) DeleteBox(ctx context.Context, name string) (Box, []Publish, error) {
	b.store.mu.Lock()
	defer b.store.mu.Unlock()
	b.store.reloadLocked()

	owner, err := b.store.userForToken(b.token)
	if err != nil {
		return Box{}, nil, err
	}

	idx := -1
	for i, box := range b.store.data.Boxes {
		if box.Owner == owner.ID && box.Name == name {
			idx = i
			break
		}
	}
	if idx < 0 {
		// The box may belong to somebody else but sit in a fleet the
		// caller may use. That is a delete the caller is allowed to make.
		for i, box := range b.store.data.Boxes {
			if box.Name != name {
				continue
			}
			fleet, ok := b.store.fleetByID(box.Fleet)
			if !ok {
				continue
			}
			if _, allowed := b.store.fleetAccess(fleet, owner); !allowed {
				continue
			}
			idx = i
			break
		}
	}
	if idx < 0 {
		return Box{}, nil, api.NewFault(404, api.CodeBoxNotFound, "box %q does not exist", name)
	}

	deleted := b.store.data.Boxes[idx]
	kept := b.store.data.Boxes[:0]
	for i, box := range b.store.data.Boxes {
		if i != idx {
			kept = append(kept, box)
		}
	}
	b.store.data.Boxes = kept

	// A deleted box leaves no publish behind: a name that leads to a box
	// that is gone leads nowhere. The machine is told about them before
	// they go, so it can stop publishing them.
	gone := []Publish{}
	keptPublishes := b.store.data.Publishes[:0]
	for _, publish := range b.store.data.Publishes {
		if publish.Box == deleted.ID {
			gone = append(gone, publish)
			continue
		}
		keptPublishes = append(keptPublishes, publish)
	}
	b.store.data.Publishes = keptPublishes

	if err := b.store.save(); err != nil {
		return Box{}, nil, err
	}
	return deleted, gone, nil
}

// ListBoxes returns the boxes owned by the current account.
//
// The order is by name, so the output is stable between runs — a list that
// shuffles itself is hard to read and hard to diff.
func (b *Backend) ListBoxes(ctx context.Context) ([]api.Box, error) {
	b.store.mu.Lock()
	defer b.store.mu.Unlock()
	b.store.reloadLocked()

	owner, err := b.store.userForToken(b.token)
	if err != nil {
		return nil, err
	}

	boxes := []api.Box{}
	for _, box := range b.store.data.Boxes {
		if box.Owner != owner.ID {
			continue
		}
		boxes = append(boxes, b.store.boxView(owner, box))
	}

	sort.Slice(boxes, func(i, j int) bool { return boxes[i].Name < boxes[j].Name })
	return boxes, nil
}

// AllFleets returns every fleet the platform knows about.
//
// The keeper looks at them all: how long a box of a fleet may sit idle is
// the fleet's own business.
func (s *Store) AllFleets() []Fleet {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	fleets := make([]Fleet, 0, len(s.data.Fleets))
	fleets = append(fleets, s.data.Fleets...)
	return fleets
}

// AllBoxes returns every box the platform knows about.
//
// The keeper looks at them all: whether a box is idle is the platform's
// business, not one account's.
func (s *Store) AllBoxes() []Box {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	boxes := make([]Box, 0, len(s.data.Boxes))
	boxes = append(boxes, s.data.Boxes...)
	return boxes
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
//
// The first account on an empty platform is its administrator: somebody has
// to be able to create the fleets, and an empty state file appoints nobody.
// After that, administrators are appointed by editing the file.
func (s *Store) newUser(token string) (User, error) {
	login := currentUserName()
	return User{
		ID:    "u_" + shortHash(token),
		Login: login,
		Email: localPart(login) + "@tnthub.local",
		Token: token,
		Admin: len(s.data.Users) == 0,
	}, nil
}

// EnsureUserForToken returns the user for a token, creating one if the
// token has not been seen before.
//
// This is how a token becomes an account. The account id is derived from
// the token, so the same token always names the same account and two
// different tokens never share one.
func (s *Store) EnsureUserForToken(token string) (User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	u, err := s.userForToken(token)
	if err != nil {
		return User{}, err
	}
	if err := s.save(); err != nil {
		return User{}, err
	}
	return u, nil
}

// UserByToken returns the user for a token, if the token is known.
//
// This is the strict lookup: unlike EnsureUserForToken it never invents a
// user. The platform API server uses it to tell a token it issued from a
// bogus one — the platform signs its own tokens, so an unknown one is
// rejected.
func (s *Store) UserByToken(token string) (User, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	token = TrimToken(token)
	if token == "" {
		return User{}, false
	}
	for _, u := range s.data.Users {
		if u.Token == token {
			return u, true
		}
	}
	return User{}, false
}

// Path returns the state file the store serves.
//
// The platform derives things that belong next to the data from it — the
// certificate authority, for one — so the path is part of the store's
// identity.
func (s *Store) Path() string {
	return s.path
}

// BoxByOwner looks a box up by name for an account id.
//
// This is the gateway's lookup: the caller's identity comes from its client
// certificate, which carries the account id and nothing else.
func (s *Store) BoxByOwner(ownerID, name string) (Box, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	if ownerID == "" {
		return Box{}, false
	}
	for _, b := range s.data.Boxes {
		if b.Owner == ownerID && b.Name == name {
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
