// Package store is the platform's storage.
//
// The data lives in a MySQL-compatible server (MySQL 8 or TiDB), named by
// the --state DSN. Every operation reads and writes the database directly:
// the store keeps no platform snapshot in memory, so the API and the gateway
// can run as many processes as needed behind a load balancer.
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
	"strings"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/sign"
)

// Project is what the platform knows about one project.
type Project struct {
	ID        string
	Name      string
	PublicKey string
	System    bool
	CreatedAt string
}

// Box is a local sandbox record.
type Box struct {
	ID      string
	Name    string
	State   string
	Project string
	Fleet   string
	Node    string
	Events  []api.Event
}

// Store is the platform's database.
type Store struct {
	dsn         string
	db          *sql.DB
	logger      *log.Logger
	maxProjects int
}

// SetMaxProjects limits how many ordinary projects the store accepts.
// Zero means no limit; the system project does not count.
func (s *Store) SetMaxProjects(max int) {
	s.maxProjects = max
}

// NewStore opens (or creates) the database named by dsn.
func NewStore(dsn string) *Store {
	s := &Store{dsn: dsn}
	db, err := openDatabase(dsn)
	if err != nil {
		s.db = nil
		return s
	}
	s.db = db
	if err := migrate(db); err != nil {
		s.logf("could not bring the database up to date: %v", err)
	}
	return s
}

func (s *Store) logf(format string, args ...any) {
	if s.logger == nil {
		return
	}
	s.logger.Printf(format, args...)
}

// SetLogger sends the store's own complaints to w.
func (s *Store) SetLogger(w io.Writer) {
	if w == nil {
		s.logger = nil
		return
	}
	s.logger = log.New(w, "", log.LstdFlags)
}

// errNoDatabase says the database could not be opened.
var errNoDatabase = errors.New("the platform's database could not be opened")

// Backend adapts the store to what the CLI needs from the platform.
type Backend struct {
	store   *Store
	project string
}

// NewBackend returns a backend bound to a project.
func NewBackend(store *Store, project string) *Backend {
	return &Backend{store: store, project: project}
}

// ErrUnauthorized is returned when the caller does not name a project.
var ErrUnauthorized = errors.New("unknown project")

// CurrentProject returns the project the caller speaks for.
func (b *Backend) CurrentProject(ctx context.Context) (*api.Project, error) {
	if b.store.db == nil {
		return nil, errNoDatabase
	}
	p, err := requireProjectQ(ctx, b.store.db, b.project)
	if err != nil {
		return nil, err
	}
	return &api.Project{
		ID:        p.ID,
		Name:      p.Name,
		PublicKey: p.PublicKey,
		System:    p.System,
	}, nil
}

// CreateProject registers a project.
func (b *Backend) CreateProject(ctx context.Context, name, publicKey, id string) (*api.Project, error) {
	p, err := b.store.CreateProject(ctx, name, publicKey, id)
	if err != nil {
		return nil, err
	}
	return &api.Project{
		ID:        p.ID,
		Name:      p.Name,
		PublicKey: p.PublicKey,
		System:    p.System,
	}, nil
}

// EnsureProject makes a project with a fresh key, if the store does not
// have one with that name already.
func (s *Store) EnsureProject(name string) (Project, error) {
	if s.db == nil {
		return Project{}, errNoDatabase
	}
	p, err := firstProjectByNameQ(context.Background(), s.db, name)
	if err == nil {
		return p, nil
	}
	if err != sql.ErrNoRows {
		return Project{}, fmt.Errorf("look up the project %s: %w", name, err)
	}
	key, err := sign.Generate()
	if err != nil {
		return Project{}, fmt.Errorf("generate a key: %w", err)
	}
	return s.CreateProject(context.Background(), name, key.PublicKeyBase64(), "")
}

// CreateProject registers a project in the store.
func (s *Store) CreateProject(ctx context.Context, name, publicKey, id string) (Project, error) {
	if s.db == nil {
		return Project{}, errNoDatabase
	}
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

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Project{}, fmt.Errorf("start the write: %w", err)
	}
	defer tx.Rollback()

	var exists int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM projects WHERE id = ?`, id).Scan(&exists); err != nil {
		return Project{}, fmt.Errorf("look up the project %s: %w", id, err)
	}
	if exists > 0 {
		return Project{}, api.NewFault(409, api.CodeProjectExists,
			"the project %q is already there", id)
	}
	var total int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM projects`).Scan(&total); err != nil {
		return Project{}, fmt.Errorf("count the projects: %w", err)
	}
	system := total == 0
	if !system && s.maxProjects > 0 {
		var ordinary int
		if err := tx.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM projects WHERE `system` = 0").Scan(&ordinary); err != nil {
			return Project{}, fmt.Errorf("count the projects: %w", err)
		}
		if ordinary >= s.maxProjects {
			return Project{}, api.NewFault(403, api.CodeProjectQuotaExceeded,
				"the server already holds the most projects it allows (%d)", s.maxProjects)
		}
	}
	p := Project{
		ID:        id,
		Name:      name,
		PublicKey: publicKey,
		System:    system,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO projects (id, name, public_key, `system`, created_at) VALUES (?, ?, ?, ?, ?)",
		p.ID, p.Name, p.PublicKey, boolInt(p.System), p.CreatedAt); err != nil {
		if isDuplicateKey(err) {
			return Project{}, api.NewFault(409, api.CodeProjectExists,
				"the project %q is already there", id)
		}
		return Project{}, fmt.Errorf("write the project %s: %w", p.ID, err)
	}
	if err := tx.Commit(); err != nil {
		return Project{}, fmt.Errorf("write the project %s: %w", p.ID, err)
	}
	return p, nil
}

// RotateProjectKey replaces the project's public key.
func (b *Backend) RotateProjectKey(ctx context.Context, publicKey string) (*api.Project, error) {
	if b.store.db == nil {
		return nil, errNoDatabase
	}
	if _, err := sign.IDForBase64(publicKey); err != nil {
		return nil, api.NewFault(400, api.CodeBadRequest,
			"the public key is not a key: %v", err)
	}
	tx, err := b.store.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("start the write: %w", err)
	}
	defer tx.Rollback()
	p, err := requireProjectQ(ctx, tx, b.project)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE projects SET public_key = ? WHERE id = ?`, publicKey, p.ID); err != nil {
		return nil, fmt.Errorf("update the project %s: %w", p.ID, err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("write the project %s: %w", p.ID, err)
	}
	return &api.Project{
		ID:        p.ID,
		Name:      p.Name,
		PublicKey: publicKey,
		System:    p.System,
	}, nil
}

// DeleteProject removes a project.
func (b *Backend) DeleteProject(ctx context.Context) error {
	if b.store.db == nil {
		return errNoDatabase
	}
	tx, err := b.store.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("start the write: %w", err)
	}
	defer tx.Rollback()
	p, err := requireProjectQ(ctx, tx, b.project)
	if err != nil {
		return err
	}
	n, err := countProjectBoxesQ(ctx, tx, p.ID)
	if err != nil {
		return err
	}
	if n > 0 {
		return api.NewFault(409, api.CodeProjectNotEmpty,
			"the project %q still holds %d box(es) — delete them first", p.Name, n)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM projects WHERE id = ?`, p.ID); err != nil {
		return fmt.Errorf("delete the project %s: %w", p.ID, err)
	}
	return tx.Commit()
}

func countProjectBoxesQ(ctx context.Context, q queryer, projectID string) (int, error) {
	var n int
	err := q.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM boxes WHERE project_id = ?`, projectID).Scan(&n)
	return n, err
}

// CreateBox creates a sandbox owned by the current project.
func (b *Backend) CreateBox(ctx context.Context, name string) (*api.Box, error) {
	if b.store.db == nil {
		return nil, errNoDatabase
	}
	tx, err := b.store.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("start the write: %w", err)
	}
	defer tx.Rollback()

	owner, err := requireProjectQ(ctx, tx, b.project)
	if err != nil {
		return nil, err
	}
	fleet, err := pickFleetQ(ctx, tx, owner)
	if err != nil {
		return nil, err
	}
	node, placed, err := placeBoxQ(ctx, tx, fleet)
	if err != nil {
		return nil, err
	}
	id, err := randomID("box_", 6)
	if err != nil {
		return nil, err
	}
	// A box that was put on a machine is starting: the platform is
	// about to tell the machine to boot it, and the machine says when
	// it is running. A box that waits for capacity is not starting yet.
	state := api.BoxStateStarting
	if !placed {
		state = api.BoxStateWaitingCapacity
	}
	box := Box{ID: id, Name: name, State: state, Project: owner.ID, Fleet: fleet.ID}
	if placed {
		box.Node = node.ID
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO boxes (id, name, state, project_id, fleet_id, node_id)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		box.ID, box.Name, box.State, box.Project, box.Fleet, nullString(box.Node)); err != nil {
		return nil, fmt.Errorf("write the sandbox %s: %w", box.ID, err)
	}
	if _, err := appendEventTx(ctx, tx, box.ID, api.EventCreated, "the box was created"); err != nil {
		return nil, err
	}
	if !placed {
		if _, err := appendEventTx(ctx, tx, box.ID, api.BoxStateWaitingCapacity,
			"the box is waiting for a machine with room"); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("write the sandbox %s: %w", box.ID, err)
	}
	view := b.store.boxView(ctx, b.store.db, owner, box)
	return &view, nil
}

// DeleteBox deletes a sandbox.
func (b *Backend) DeleteBox(ctx context.Context, boxID string) (Box, []Publish, error) {
	if b.store.db == nil {
		return Box{}, nil, errNoDatabase
	}
	tx, err := b.store.db.BeginTx(ctx, nil)
	if err != nil {
		return Box{}, nil, fmt.Errorf("start the write: %w", err)
	}
	defer tx.Rollback()
	owner, err := requireProjectQ(ctx, tx, b.project)
	if err != nil {
		return Box{}, nil, err
	}
	deleted, found, err := getBoxForUpdateQ(ctx, tx, boxID)
	if err != nil {
		return Box{}, nil, err
	}
	if !found || deleted.Project != owner.ID {
		return Box{}, nil, api.NewFault(404, api.CodeBoxNotFound, "box %q does not exist", boxID)
	}
	gone, err := listPublishesQ(ctx, tx, "p.box_id = ?", "p.id", deleted.ID)
	if err != nil {
		return Box{}, nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM boxes WHERE id = ?`, deleted.ID); err != nil {
		return Box{}, nil, fmt.Errorf("delete the sandbox %s: %w", deleted.ID, err)
	}
	if err := tx.Commit(); err != nil {
		return Box{}, nil, fmt.Errorf("delete the sandbox %s: %w", deleted.ID, err)
	}
	return deleted, gone, nil
}

// ListBoxes returns the boxes owned by the current account, sorted by name.
func (b *Backend) ListBoxes(ctx context.Context) ([]api.Box, error) {
	if b.store.db == nil {
		return nil, errNoDatabase
	}
	owner, err := requireProjectQ(ctx, b.store.db, b.project)
	if err != nil {
		return nil, err
	}
	boxes := []api.Box{}
	if !owner.System {
		rows, err := b.store.db.QueryContext(ctx,
			`SELECT b.id, b.name, b.state FROM boxes b
			  WHERE b.project_id = ? ORDER BY b.name, b.id`, owner.ID)
		if err != nil {
			return nil, fmt.Errorf("list the sandboxes: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var view api.Box
			if err := rows.Scan(&view.ID, &view.Name, &view.State); err != nil {
				return nil, err
			}
			boxes = append(boxes, view)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return boxes, nil
	}

	rows, err := b.store.db.QueryContext(ctx,
		`SELECT b.id, b.name, b.state, COALESCE(f.name, ''), COALESCE(b.node_id, ''), COALESCE(n.host, '')
		   FROM boxes b
		   LEFT JOIN fleets f ON f.id = b.fleet_id
		   LEFT JOIN nodes n ON n.id = b.node_id
		  WHERE b.project_id = ? ORDER BY b.name, b.id`, owner.ID)
	if err != nil {
		return nil, fmt.Errorf("list the sandboxes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var view api.Box
		if err := rows.Scan(&view.ID, &view.Name, &view.State,
			&view.Fleet, &view.Node, &view.NodeHost); err != nil {
			return nil, err
		}
		boxes = append(boxes, view)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return boxes, nil
}

// AllFleets returns every fleet the platform knows about.
func (s *Store) AllFleets() []Fleet {
	if s.db == nil {
		return []Fleet{}
	}
	fleets, err := listFleetsQ(context.Background(), s.db)
	if err != nil {
		s.logf("could not read the fleets: %v", err)
		return []Fleet{}
	}
	return fleets
}

// AllBoxes returns every box the platform knows about, with histories.
func (s *Store) AllBoxes() []Box {
	if s.db == nil {
		return []Box{}
	}
	boxes, err := listBoxesQ(context.Background(), s.db, "", "b.id")
	if err != nil {
		s.logf("could not read the sandboxes: %v", err)
		return []Box{}
	}
	return boxes
}

// projectByID reads the project or returns the unknown-project fault.
func (s *Store) projectByID(ctx context.Context, id string) (Project, error) {
	if s.db == nil {
		return Project{}, errNoDatabase
	}
	return requireProjectQ(ctx, s.db, id)
}

// ProjectByID returns the project with that id, if it is known.
func (s *Store) ProjectByID(id string) (Project, bool) {
	if s.db == nil {
		return Project{}, false
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return Project{}, false
	}
	p, err := getProjectQ(context.Background(), s.db, id)
	if err == nil {
		return p, true
	}
	if err != sql.ErrNoRows {
		s.logf("could not read the project %s: %v", id, err)
	}
	return Project{}, false
}

// DSN returns the database the store serves.
func (s *Store) DSN() string {
	return s.dsn
}

// BoxByProject looks a box up by name for a project id.
func (s *Store) BoxByProject(projectID, name string) (Box, bool) {
	if s.db == nil || projectID == "" {
		return Box{}, false
	}
	boxes, err := listBoxesQ(context.Background(), s.db,
		"b.project_id = ? AND b.name = ?", "b.id LIMIT 1", projectID, name)
	if err != nil {
		s.logf("could not read the sandbox %s: %v", name, err)
		return Box{}, false
	}
	if len(boxes) == 0 {
		return Box{}, false
	}
	return boxes[0], true
}

// BoxByID returns a box by its id.
func (s *Store) BoxByID(id string) (Box, bool) {
	if s.db == nil {
		return Box{}, false
	}
	box, found, err := getBoxQ(context.Background(), s.db, id)
	if err != nil {
		s.logf("could not read the sandbox %s: %v", id, err)
		return Box{}, false
	}
	return box, found
}

// boxView projects a box for the API.
func (s *Store) boxView(ctx context.Context, q queryer, project Project, box Box) api.Box {
	view := api.Box{ID: box.ID, Name: box.Name, State: box.State}
	if !project.System {
		return view
	}
	if box.Fleet != "" {
		var name string
		if err := q.QueryRowContext(ctx,
			`SELECT name FROM fleets WHERE id = ?`, box.Fleet).Scan(&name); err == nil {
			view.Fleet = name
		}
	}
	if box.Node != "" {
		var host string
		if err := q.QueryRowContext(ctx,
			`SELECT host FROM nodes WHERE id = ?`, box.Node).Scan(&host); err == nil {
			view.Node = box.Node
			view.NodeHost = host
		}
	}
	return view
}

// nullString is an empty string as the database keeps it: nothing.
func nullString(v string) any {
	if v == "" {
		return nil
	}
	return v
}

// nullInt leaves a number out when there is one:
func nullInt(v int) any {
	if v == 0 {
		return nil
	}
	return v
}

// boolInt is a boolean as the database keeps it: 1 or 0.
func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// randomID returns a fresh identifier with a prefix.
func randomID(prefix string, n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate id: %w", err)
	}
	return prefix + hex.EncodeToString(buf), nil
}
