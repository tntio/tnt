package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
)

// Publish is a published endpoint: one box, one way in, one name.
type Publish struct {
	ID        string
	Box       string
	Port      int
	Kind      string
	Project   string
	Public    bool
	CreatedAt string
}

var reservedPublishNames = map[string]bool{
	"www":       true,
	"app":       true,
	"admin":     true,
	"console":   true,
	"dashboard": true,
	"docs":      true,
	"gateway":   true,
	"mail":      true,
	"status":    true,
	"tnthub":    true,
}

// ValidatePublishName checks that a name can be a public address.
func ValidatePublishName(name string) error {
	if name == "" {
		return fmt.Errorf("a public name is required")
	}
	if len(name) > 63 {
		return fmt.Errorf("the name %q is longer than 63 characters", name)
	}
	if name[0] == '-' || name[len(name)-1] == '-' {
		return fmt.Errorf("the name %q must not start or end with a hyphen", name)
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
		case r == '-':
		default:
			return fmt.Errorf("the name %q must contain only lowercase letters, digits and hyphens", name)
		}
	}
	return nil
}

// CreatePublish opens a way into a port of a box.
func (b *Backend) CreatePublish(ctx context.Context, boxID string, port int) (*Publish, error) {
	return b.createPublish(ctx, boxID, port, api.PublishKindPort)
}

// CreateShellPublish opens a way into the box itself.
func (b *Backend) CreateShellPublish(ctx context.Context, boxID string) (*Publish, error) {
	return b.createPublish(ctx, boxID, 0, api.PublishKindShell)
}

func publishNameExistsQ(ctx context.Context, q queryer, name string) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM publishes WHERE id = ?`, name).Scan(&n)
	return n > 0, err
}

func freePublishNameQ(ctx context.Context, q queryer) (string, error) {
	for attempt := 0; attempt < 20; attempt++ {
		id, err := randomID("pub-", 6)
		if err != nil {
			return "", err
		}
		taken, err := publishNameExistsQ(ctx, q, id)
		if err != nil {
			return "", err
		}
		if !taken {
			return id, nil
		}
	}
	return "", fmt.Errorf("could not find a free publish name")
}

// CreatePublicPublish opens a port to anybody who knows the name.
func (b *Backend) CreatePublicPublish(ctx context.Context, boxID string, port int, name string) (*Publish, error) {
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
	if port < 1 || port > 65535 {
		return nil, api.NewFault(400, "bad_request",
			"port %d is out of range — a published port is between 1 and 65535", port)
	}
	var box Box
	err = tx.QueryRowContext(ctx,
		`SELECT id, name FROM boxes WHERE id = ? AND project_id = ?`,
		boxID, owner.ID).Scan(&box.ID, &box.Name)
	if err == sql.ErrNoRows {
		return nil, api.NewFault(404, api.CodeBoxNotFound, "box %q does not exist", boxID)
	}
	if err != nil {
		return nil, err
	}

	name = strings.TrimSpace(name)
	if name == "" {
		name, err = freePublishNameQ(ctx, tx)
		if err != nil {
			return nil, err
		}
	} else {
		if err := ValidatePublishName(name); err != nil {
			return nil, api.NewFault(400, "bad_request", "%v", err)
		}
		if reservedPublishNames[name] {
			return nil, api.NewFault(409, "publish_reserved",
				"the name %q is reserved — the platform keeps it", name)
		}
		taken, err := publishNameExistsQ(ctx, tx, name)
		if err != nil {
			return nil, err
		}
		if taken {
			return nil, api.NewFault(409, "publish_exists",
				"the name %q is already published", name)
		}
	}

	publish := Publish{
		ID:        name,
		Box:       box.ID,
		Port:      port,
		Kind:      api.PublishKindPort,
		Project:   owner.ID,
		Public:    true,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO publishes (id, box_id, port, kind, project_id, public, created_at)
		 VALUES (?, ?, ?, ?, ?, 1, ?)`,
		publish.ID, publish.Box, publish.Port, publish.Kind, publish.Project, publish.CreatedAt); err != nil {
		if isDuplicateKey(err) {
			return nil, api.NewFault(409, "publish_exists",
				"the name %q is already published", name)
		}
		return nil, fmt.Errorf("write the publish %s: %w", publish.ID, err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("write the publish %s: %w", publish.ID, err)
	}
	return &publish, nil
}

func (b *Backend) createPublish(ctx context.Context, boxID string, port int, kind string) (*Publish, error) {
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
	switch kind {
	case api.PublishKindPort:
		if port < 1 || port > 65535 {
			return nil, api.NewFault(400, "bad_request",
				"port %d is out of range — a published port is between 1 and 65535", port)
		}
	case api.PublishKindShell:
		port = 0
	default:
		return nil, api.NewFault(400, "bad_request",
			"a publish opens a port or a box, not %q", kind)
	}
	var box Box
	err = tx.QueryRowContext(ctx,
		`SELECT id, name FROM boxes WHERE id = ? AND project_id = ?`,
		boxID, owner.ID).Scan(&box.ID, &box.Name)
	if err == sql.ErrNoRows {
		return nil, api.NewFault(404, api.CodeBoxNotFound, "box %q does not exist", boxID)
	}
	if err != nil {
		return nil, err
	}
	id, err := freePublishNameQ(ctx, tx)
	if err != nil {
		return nil, err
	}
	publish := Publish{
		ID:        id,
		Box:       box.ID,
		Port:      port,
		Kind:      kind,
		Project:   owner.ID,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO publishes (id, box_id, port, kind, project_id, public, created_at)
		 VALUES (?, ?, ?, ?, ?, 0, ?)`,
		publish.ID, publish.Box, nullInt(publish.Port), publish.Kind,
		publish.Project, publish.CreatedAt); err != nil {
		return nil, fmt.Errorf("write the publish %s: %w", publish.ID, err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("write the publish %s: %w", publish.ID, err)
	}
	return &publish, nil
}

// DeletePublish closes a publish.
func (b *Backend) DeletePublish(ctx context.Context, id string) error {
	if b.store.db == nil {
		return errNoDatabase
	}
	tx, err := b.store.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("start the write: %w", err)
	}
	defer tx.Rollback()
	owner, err := requireProjectQ(ctx, tx, b.project)
	if err != nil {
		return err
	}
	publish, found, err := getPublishQ(ctx, tx, id)
	if err != nil {
		return err
	}
	if !found {
		return api.NewFault(404, "publish_not_found", "publish %q does not exist", id)
	}
	if publish.Project != owner.ID {
		return api.NewFault(403, api.CodeBoxForbidden, "the publish %q is not yours", id)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM publishes WHERE id = ?`, id); err != nil {
		return fmt.Errorf("delete the publish %s: %w", id, err)
	}
	return tx.Commit()
}

// ListPublishes returns the caller's open publishes on a box.
func (b *Backend) ListPublishes(ctx context.Context, boxID string) ([]api.Publish, error) {
	if b.store.db == nil {
		return nil, errNoDatabase
	}
	owner, err := requireProjectQ(ctx, b.store.db, b.project)
	if err != nil {
		return nil, err
	}
	var boxName string
	err = b.store.db.QueryRowContext(ctx,
		`SELECT name FROM boxes WHERE id = ? AND project_id = ?`,
		boxID, owner.ID).Scan(&boxName)
	if err == sql.ErrNoRows {
		return nil, api.NewFault(404, api.CodeBoxNotFound, "box %q does not exist", boxID)
	}
	if err != nil {
		return nil, err
	}
	publishes, err := listPublishesQ(ctx, b.store.db,
		"p.box_id = ? AND p.project_id = ?", "COALESCE(p.port, 0), p.id",
		boxID, owner.ID)
	if err != nil {
		return nil, err
	}
	out := []api.Publish{}
	for _, publish := range publishes {
		out = append(out, api.Publish{
			ID:     publish.ID,
			Host:   PublishName(publish.ID),
			Box:    boxName,
			Port:   publish.Port,
			Kind:   publish.Kind,
			Public: publish.Public,
			State:  api.PublishReady,
		})
	}
	return out, nil
}

// FindPublish returns a publish by its id.
func (s *Store) FindPublish(id string) (Publish, bool) {
	if s.db == nil {
		return Publish{}, false
	}
	publish, found, err := getPublishQ(context.Background(), s.db, id)
	if err != nil {
		s.logf("could not read the publish %s: %v", id, err)
		return Publish{}, false
	}
	return publish, found
}

// PublishByProject returns a publish if the project owns it.
func (s *Store) PublishByProject(projectID, id string) (Publish, bool) {
	publish, found := s.FindPublish(id)
	if !found || publish.Project != projectID {
		return Publish{}, false
	}
	return publish, true
}

// PublicPublishes returns the public publishes on a box.
func (s *Store) PublicPublishes(boxID string) []Publish {
	if s.db == nil {
		return []Publish{}
	}
	publishes, err := listPublishesQ(context.Background(), s.db,
		"p.box_id = ? AND p.public = 1", "p.id", boxID)
	if err != nil {
		s.logf("could not read the publishes of %s: %v", boxID, err)
		return []Publish{}
	}
	return publishes
}

// PublishesOnBox returns every publish on a box.
func (s *Store) PublishesOnBox(boxID string) []Publish {
	if s.db == nil {
		return []Publish{}
	}
	publishes, err := listPublishesQ(context.Background(), s.db,
		"p.box_id = ?", "p.id", boxID)
	if err != nil {
		s.logf("could not read the publishes of %s: %v", boxID, err)
		return []Publish{}
	}
	return publishes
}

// NodeByID returns a node by its id.
func (s *Store) NodeByID(id string) (Node, bool) {
	if s.db == nil {
		return Node{}, false
	}
	node, err := getNodeQ(context.Background(), s.db, id)
	if err != nil {
		if err != sql.ErrNoRows {
			s.logf("could not read the machine %s: %v", id, err)
		}
		return Node{}, false
	}
	return node, true
}

// PublishName is the host name a publish is reached at.
func PublishName(id string) string {
	return id + ".tnthub.app"
}
