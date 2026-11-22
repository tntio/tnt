// Package store is the platform's storage.
//
// The platform API does not exist yet — https://tnthub.com/api/v1/ answers
// 404 for every path. Until it does, the platform lives in this package: a
// local database holding the projects and the boxes.
//
// The data lives in one SQLite file next to the project config:
//
//	~/.config/tnt/state.db
//
// The rules mirror the platform's, so switching to the real API later does
// not change any behaviour that is observable from the command line:
//
//   - A project is a key pair. Its public key is what the platform keeps.
//   - The id of a project is derived from that key, so the same key always
//     names the same project.
//   - A box belongs to the project that created it.
//
// This package is server side. The client — the tnt command line — talks
// to the platform over HTTP and never opens the database itself.
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"tnthub.com/tnt/internal/api"
	"tnthub.com/tnt/internal/sign"
)

// Project is what the platform knows about one project.
//
// A project is a key pair: the public key is what the platform keeps, and
// the id is derived from it — the same key always names the same project,
// and nobody may claim an id that belongs to another key.
//
// The name is what a person calls the project. The login is the OS user
// name of whoever created it: a display name, nothing more, and it is not
// unique.
//
// Admin marks the projects that may run the platform's administrative
// commands — the fleet ones. An administrator is appointed by editing the
// state file, which is what an operator will do in the database it will
// become.
type Project struct {
	// ID is the project's identity, derived from its public key.
	ID string `json:"id"`
	// Name is what the project is called.
	Name string `json:"name"`
	// Login is the OS user name of whoever created it.
	Login string `json:"login"`
	// PublicKey is the project's public key, in base64url. The private
	// half never comes here.
	PublicKey string `json:"public_key"`
	// Admin says whether the project is an administrator. The field is
	// always written, so an operator can see it and flip it.
	Admin bool `json:"admin"`
	// CreatedAt is when the project was created.
	CreatedAt string `json:"created_at"`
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

// state is the shape of the data.
//
// The fleets and the nodes are the platform's other two collections. An
// administrator edits them — to open a fleet to everybody, or to put a
// project on its allow list — and the database is where they are: a
// table, a row, a column an operator can flip.
type state struct {
	Projects []Project `json:"projects"`
	Boxes    []Box     `json:"boxes"`
	Fleets   []Fleet   `json:"fleets"`
	Nodes    []Node    `json:"nodes"`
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

// Store is the platform's database.
//
// The data is held in memory while it is worked on and written back to
// the database when it changes: the platform has a handful of fleets and
// boxes, and the rules are easier to write down on a copy than on a set
// of queries.
type Store struct {
	// path is where the database lives.
	path string
	// db is the open database.
	db *sql.DB
	// logger receives the store's own complaints. nil means no logging.
	logger *log.Logger

	mu sync.Mutex
	// data is the copy being worked on.
	data state
	// base is the copy the data came from: what the database held when
	// it was read. The difference between the two is what a write has to
	// write down.
	base state
}

// NewStore opens (or creates) the database at path.
//
// The directory is made here, once: a write does not make it, so that a
// process that is holding a stale path — the gateway writing to a
// database whose directory is gone — does not bring the directory back.
//
// A database that is still empty and a state file that is still there —
// the JSON file the platform used to keep — means a platform that has
// not moved yet. The file is read once, and then the database is the
// truth.
func NewStore(path string) *Store {
	s := &Store{path: path}

	db, err := openDatabase(path)
	if err != nil {
		// A database that cannot be opened is a database that cannot be
		// served; the first write says so.
		s.db = nil
		return s
	}
	s.db = db

	if err := migrate(db); err != nil {
		s.logf("could not bring the database up to date: %v", err)
	}
	if err := s.importLegacy(); err != nil {
		s.logf("could not read the old state file: %v", err)
	}
	s.load()
	return s
}

// logf writes a line to the platform's log.
//
// The store has no logger of its own: it is a library, and the platform
// that uses it decides where the lines go. Until it says, they go to
// nowhere.
func (s *Store) logf(format string, args ...any) {
	if s.logger == nil {
		return
	}
	s.logger.Printf(format, args...)
}

// SetLogger sends the store's own complaints to w.
//
// The store has little to say — the database usually works — but when it
// does not, the line has to go somewhere an operator will see.
func (s *Store) SetLogger(w io.Writer) {
	if w == nil {
		s.logger = nil
		return
	}
	s.logger = log.New(w, "", log.LstdFlags)
}

// load reads the database into memory.
//
// The caller must hold the lock.
func (s *Store) load() {
	s.reloadLocked()
}

// reloadLocked re-reads the database.
//
// The database is shared with `tnt server`, which runs in another
// process, so the in-memory copy can go stale under it. Every operation
// re-reads before it looks at the data, so both sides see the same
// thing.
//
// The caller must hold the lock.
func (s *Store) reloadLocked() {
	if s.db == nil {
		return
	}
	fresh, err := loadState(s.db)
	if err != nil {
		// A database that cannot be read is not fatal — keep what we
		// have.
		s.logf("could not read the database: %v", err)
		return
	}
	s.data = fresh
	s.base = cloneState(fresh)
}

// save writes what changed to the database.
//
// The platform writes the projects, the fleets, the machines, the boxes,
// the publishes and the certificates. The connections are the gateway's,
// and this does not touch them.
//
// The caller must hold the lock.
func (s *Store) save() error {
	if s.db == nil {
		return errNoDatabase
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("start the write: %w", err)
	}
	defer tx.Rollback()

	if err := writePlatform(tx, s.base, s.data); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("write the database: %w", err)
	}
	s.base = cloneState(s.data)
	return nil
}

// saveConnections writes the connections and nothing else.
//
// It is the gateway's half of the database: the other collections are
// left alone, so that recording a connection does not roll back the
// platform's work.
//
// The caller must hold the lock.
func (s *Store) saveConnections() error {
	if s.db == nil {
		return errNoDatabase
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("start the write: %w", err)
	}
	defer tx.Rollback()

	if err := writeConnections(tx, s.base, s.data); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("write the database: %w", err)
	}
	s.base = cloneState(s.data)
	return nil
}

// errNoDatabase says the database could not be opened.
var errNoDatabase = errors.New("the platform's database could not be opened")

// Backend adapts the store to what the CLI needs from the platform.
type Backend struct {
	store *Store
	// project is the id of the project the caller speaks for. It is
	// known: the platform checked the signature before it got here.
	project string
}

// NewBackend returns a backend bound to a project.
func NewBackend(store *Store, project string) *Backend {
	return &Backend{store: store, project: project}
}

// ErrUnauthorized is returned when the caller does not name a project.
var ErrUnauthorized = errors.New("unknown project")

// CurrentProject returns the project the caller speaks for.
//
// The caller is known: the platform checked the signature before it got
// here. What is left is to say what that project is called and whether it
// is an administrator.
func (b *Backend) CurrentProject(ctx context.Context) (*api.Project, error) {
	b.store.mu.Lock()
	defer b.store.mu.Unlock()
	b.store.reloadLocked()

	p, err := b.store.projectByID(b.project)
	if err != nil {
		return nil, err
	}
	return &api.Project{
		ID:        p.ID,
		Name:      p.Name,
		Login:     p.Login,
		PublicKey: p.PublicKey,
		Admin:     p.Admin,
	}, nil
}

// CreateProject registers a project.
//
// The public key is the whole credential: the platform keeps it and
// nothing else, and the id is derived from it — the same key always names
// the same project.
//
// The first project on an empty platform is its administrator: somebody
// has to be able to create the fleets, and an empty platform appoints
// nobody. After that, administrators are appointed by editing the file.
func (b *Backend) CreateProject(ctx context.Context, name, publicKey, id string) (*api.Project, error) {
	p, err := b.store.CreateProject(ctx, name, publicKey, id)
	if err != nil {
		return nil, err
	}
	return &api.Project{
		ID:        p.ID,
		Name:      p.Name,
		Login:     p.Login,
		PublicKey: p.PublicKey,
		Admin:     p.Admin,
	}, nil
}

// EnsureProject makes a project with a fresh key, if the store does not
// have one with that name already.
//
// The platform creates projects through the API; this is the same thing
// without the HTTP round trip, for the callers that only need an
// identity to work with.
func (s *Store) EnsureProject(name string) (Project, error) {
	s.mu.Lock()
	s.reloadLocked()
	for _, p := range s.data.Projects {
		if p.Name == name {
			s.mu.Unlock()
			return p, nil
		}
	}
	s.mu.Unlock()

	key, err := sign.Generate()
	if err != nil {
		return Project{}, fmt.Errorf("generate a key: %w", err)
	}
	return s.CreateProject(context.Background(), name, key.PublicKeyBase64(), "")
}

// CreateProject registers a project in the store.
//
// It is the store's half of the platform's project creation: the public
// key comes in, the project goes into the records, and the id is derived
// from the key.
func (s *Store) CreateProject(ctx context.Context, name, publicKey, id string) (Project, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	// The id is a promise about the key: it is derived from it. A
	// project that claims another project's id is refused — that is the
	// whole point of deriving it.
	want, err := sign.IDForBase64(publicKey)
	if err != nil {
		return Project{}, api.NewFault(400, api.CodeBadRequest,
			"the public key is not a key: %v", err)
	}
	if id == "" {
		id = want
	}
	if id != want {
		return Project{}, api.NewFault(400, api.CodeBadRequest,
			"the project id %q does not match its key — this key names %q", id, want)
	}
	for _, existing := range s.data.Projects {
		if existing.ID == id {
			return Project{}, api.NewFault(409, api.CodeProjectExists,
				"the project %q is already there", id)
		}
	}

	p := Project{
		ID:        id,
		Name:      name,
		Login:     CurrentUserName(),
		PublicKey: publicKey,
		Admin:     len(s.data.Projects) == 0,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	s.data.Projects = append(s.data.Projects, p)

	if err := s.save(); err != nil {
		return Project{}, err
	}
	return p, nil
}

// RotateProjectKey replaces the project's public key.
//
// The id stays: it is the project's name in the platform's records, and
// the boxes it owns still belong to it. What goes away is the old key —
// whoever held it can no longer sign anything, which is the point.
//
// The caller signs this request with the old key, so only the holder of
// the key may replace it.
func (b *Backend) RotateProjectKey(ctx context.Context, publicKey string) (*api.Project, error) {
	b.store.mu.Lock()
	defer b.store.mu.Unlock()
	b.store.reloadLocked()

	p, err := b.store.projectByID(b.project)
	if err != nil {
		return nil, err
	}
	if _, err := sign.IDForBase64(publicKey); err != nil {
		return nil, api.NewFault(400, api.CodeBadRequest,
			"the public key is not a key: %v", err)
	}
	for i := range b.store.data.Projects {
		if b.store.data.Projects[i].ID == p.ID {
			b.store.data.Projects[i].PublicKey = publicKey
		}
	}

	if err := b.store.save(); err != nil {
		return nil, err
	}
	return &api.Project{
		ID:        p.ID,
		Name:      p.Name,
		Login:     p.Login,
		PublicKey: publicKey,
		Admin:     p.Admin,
	}, nil
}

// DeleteProject removes a project.
//
// A project that still holds boxes is not deleted: the boxes would lose
// their owner, and the machines carrying them would keep running
// something nobody may reach. Delete the boxes first.
func (b *Backend) DeleteProject(ctx context.Context) error {
	b.store.mu.Lock()
	defer b.store.mu.Unlock()
	b.store.reloadLocked()

	p, err := b.store.projectByID(b.project)
	if err != nil {
		return err
	}
	if n := b.store.countProjectBoxes(p.ID); n > 0 {
		return api.NewFault(409, api.CodeProjectNotEmpty,
			"the project %q still holds %d box(es) — delete them first", p.Name, n)
	}

	kept := b.store.data.Projects[:0]
	for _, existing := range b.store.data.Projects {
		if existing.ID != p.ID {
			kept = append(kept, existing)
		}
	}
	b.store.data.Projects = kept

	// The certificates the project got are bearer credentials: they have
	// to go with it.
	keptCerts := b.store.data.Certificates[:0]
	for _, c := range b.store.data.Certificates {
		if c.Project != p.ID {
			keptCerts = append(keptCerts, c)
		}
	}
	b.store.data.Certificates = keptCerts

	return b.store.save()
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

	owner, err := b.store.projectByID(b.project)
	if err != nil {
		return nil, err
	}

	fleet, err := b.store.pickFleet(owner)
	if err != nil {
		return nil, err
	}

	// The machine the box runs on. There may be none: the fleet may
	// have no machine connected, or every machine of it may be full.
	// That is not a failure — the box waits for capacity, and the
	// platform puts it on a machine as soon as one has room.
	node, placed := b.store.placeBox(fleet)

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
	// for one to come up.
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

	owner, err := b.store.projectByID(b.project)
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

	owner, err := b.store.projectByID(b.project)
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

// countProjectBoxes counts the boxes a project owns.
func (s *Store) countProjectBoxes(ownerID string) int {
	n := 0
	for _, box := range s.data.Boxes {
		if box.Owner == ownerID {
			n++
		}
	}
	return n
}

// projectByID returns the project with that id.
//
// The caller must hold the lock. A project that is not there is a fault:
// the signature was checked before, so the caller named a project that
// does not exist.
func (s *Store) projectByID(id string) (Project, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return Project{}, api.NewFault(401, api.CodeUnknownProject,
			"the request names no project")
	}
	for _, p := range s.data.Projects {
		if p.ID == id {
			return p, nil
		}
	}
	return Project{}, api.NewFault(401, api.CodeUnknownProject,
		"the platform does not know the project %q", id)
}

// ProjectByID returns the project with that id, if it is known.
//
// This is the strict lookup: it never invents a project. The platform API
// server uses it to find the key a signature has to be checked against.
func (s *Store) ProjectByID(id string) (Project, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	id = strings.TrimSpace(id)
	if id == "" {
		return Project{}, false
	}
	for _, p := range s.data.Projects {
		if p.ID == id {
			return p, true
		}
	}
	return Project{}, false
}

// Path returns the database the store serves.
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

// randomID returns a fresh identifier with a prefix.
func randomID(prefix string, n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate id: %w", err)
	}
	return prefix + hex.EncodeToString(buf), nil
}
