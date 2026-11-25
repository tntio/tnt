package store

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
)

// Publish is a published endpoint: one box, one way in, one name.
//
// The client asks for a publish when it wants to reach a box: a port
// inside it, or the box itself. The platform answers with a name —
// <id>.tnthub.app — and the gateway resolves that name back to the box
// when the traffic arrives.
//
// A publish is neither the box nor the port: it is one client's way in.
// Two clients asking for the same port get two names, and one of them
// going away does not take the other one with it.
type Publish struct {
	// ID is the publish's identifier, and the label in the name.
	//
	// It is a DNS label, because it goes straight into a host name.
	ID string
	// Box is the id of the box the publish reaches.
	Box string
	// Port is the port inside the box. Zero for a publish of the box
	// itself: the session runs in the box, not in a port of it.
	Port int
	// Kind says what the publish opens: a port of the box, or the box
	// itself.
	Kind string
	// Project is the project that asked for the publish.
	Project string
	// Public says the publish is open to anybody: TLS terminates at the
	// gateway, the client presents no certificate, and the name is the
	// only thing that says which port the bytes go to.
	//
	// The name is not a credential. A public publish is a decision that
	// the port may be reached by anyone who knows the name.
	Public bool
	// CreatedAt is when the publish was created.
	CreatedAt string
}

// reservedPublishNames are names the platform keeps for itself.
//
// The name is an address on tnthub.app, and these are the addresses the
// product uses: a user's box must not take them.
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
//
// The name goes straight into a host name, so it is one DNS label:
// lowercase letters, digits and hyphens, not starting or ending with a
// hyphen.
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
//
// The account has to own the box: a publish is a way in, and the platform
// does not hand those out for boxes it does not own.
//
// The box is named by its id.
func (b *Backend) CreatePublish(ctx context.Context, boxID string, port int) (*Publish, error) {
	return b.createPublish(ctx, boxID, port, api.PublishKindPort)
}

// CreateShellPublish opens a way into the box itself.
//
// The session runs in the box: what the client talks to is the machine's
// SSH endpoint, and the box needs no sshd of its own.
func (b *Backend) CreateShellPublish(ctx context.Context, boxID string) (*Publish, error) {
	return b.createPublish(ctx, boxID, 0, api.PublishKindShell)
}

// CreatePublicPublish opens a port to anybody who knows the name.
//
// A public publish is not a way in for one client: TLS terminates at the
// gateway, no client certificate is asked for, and the name is the
// address. That is the whole meaning of publishing: the port may be
// reached by anyone.
//
// The name is global — there is one DNS — so a name that is already
// published, or one the platform keeps for itself, is refused. An empty
// name gets a random one.
func (b *Backend) CreatePublicPublish(ctx context.Context, boxID string, port int, name string) (*Publish, error) {
	b.store.mu.Lock()
	defer b.store.mu.Unlock()
	b.store.reloadLocked()

	owner, err := b.store.projectByID(b.project)
	if err != nil {
		return nil, err
	}

	if port < 1 || port > 65535 {
		return nil, api.NewFault(400, "bad_request",
			"port %d is out of range — a published port is between 1 and 65535", port)
	}

	var box Box
	found := false
	for _, candidate := range b.store.data.Boxes {
		if candidate.Project == owner.ID && candidate.ID == boxID {
			box = candidate
			found = true
			break
		}
	}
	if !found {
		return nil, api.NewFault(404, api.CodeBoxNotFound, "box %q does not exist", boxID)
	}

	name = strings.TrimSpace(name)
	if name == "" {
		name, err = b.store.freePublishNameLocked()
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
		if b.store.publishNameTakenLocked(name) {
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
	b.store.data.Publishes = append(b.store.data.Publishes, publish)

	if err := b.store.save(); err != nil {
		return nil, err
	}
	return &publish, nil
}

// freePublishNameLocked returns a random name nobody has.
//
// The caller holds the lock.
func (s *Store) freePublishNameLocked() (string, error) {
	for attempt := 0; attempt < 20; attempt++ {
		id, err := randomID("pub-", 6)
		if err != nil {
			return "", err
		}
		if !s.publishNameTakenLocked(id) {
			return id, nil
		}
	}
	return "", fmt.Errorf("could not find a free publish name")
}

// publishNameTakenLocked says whether a name is already a publish's.
//
// The caller holds the lock.
func (s *Store) publishNameTakenLocked(name string) bool {
	for _, publish := range s.data.Publishes {
		if publish.ID == name {
			return true
		}
	}
	return false
}

// createPublish opens a way in, of the kind it is asked for.
func (b *Backend) createPublish(ctx context.Context, boxID string, port int, kind string) (*Publish, error) {
	b.store.mu.Lock()
	defer b.store.mu.Unlock()
	b.store.reloadLocked()

	owner, err := b.store.projectByID(b.project)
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
		// The session runs in the box, not in a port of it: there is
		// no port to name.
		port = 0
	default:
		return nil, api.NewFault(400, "bad_request",
			"a publish opens a port or a box, not %q", kind)
	}

	var box Box
	found := false
	for _, candidate := range b.store.data.Boxes {
		if candidate.Project == owner.ID && candidate.ID == boxID {
			box = candidate
			found = true
			break
		}
	}
	if !found {
		return nil, api.NewFault(404, api.CodeBoxNotFound, "box %q does not exist", boxID)
	}

	id, err := randomID("pub-", 6)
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
	b.store.data.Publishes = append(b.store.data.Publishes, publish)

	if err := b.store.save(); err != nil {
		return nil, err
	}
	return &publish, nil
}

// DeletePublish closes a publish.
//
// Only the account that opened it may close it.
func (b *Backend) DeletePublish(ctx context.Context, id string) error {
	b.store.mu.Lock()
	defer b.store.mu.Unlock()
	b.store.reloadLocked()

	owner, err := b.store.projectByID(b.project)
	if err != nil {
		return err
	}

	for i, publish := range b.store.data.Publishes {
		if publish.ID != id {
			continue
		}
		if publish.Project != owner.ID {
			return api.NewFault(403, api.CodeBoxForbidden, "the publish %q is not yours", id)
		}
		b.store.data.Publishes = append(b.store.data.Publishes[:i], b.store.data.Publishes[i+1:]...)
		return b.store.save()
	}
	return api.NewFault(404, "publish_not_found", "publish %q does not exist", id)
}

// ListPublishes returns the caller's open publishes on a box.
//
// A publish is one client's way in, so the list is per account: two
// clients asking for the same port hold two publishes.
//
// The box is named by its id.
func (b *Backend) ListPublishes(ctx context.Context, boxID string) ([]api.Publish, error) {
	b.store.mu.Lock()
	defer b.store.mu.Unlock()
	b.store.reloadLocked()

	owner, err := b.store.projectByID(b.project)
	if err != nil {
		return nil, err
	}

	var box Box
	found := false
	for _, candidate := range b.store.data.Boxes {
		if candidate.Project == owner.ID && candidate.ID == boxID {
			box = candidate
			found = true
			break
		}
	}
	if !found {
		return nil, api.NewFault(404, api.CodeBoxNotFound, "box %q does not exist", boxID)
	}

	publishes := []api.Publish{}
	for _, publish := range b.store.data.Publishes {
		if publish.Box != box.ID || publish.Project != owner.ID {
			continue
		}
		publishes = append(publishes, api.Publish{
			ID:     publish.ID,
			Host:   PublishName(publish.ID),
			Box:    box.Name,
			Port:   publish.Port,
			Kind:   publish.Kind,
			Public: publish.Public,
			State:  api.PublishReady,
		})
	}
	sort.Slice(publishes, func(i, j int) bool {
		if publishes[i].Port == publishes[j].Port {
			return publishes[i].ID < publishes[j].ID
		}
		return publishes[i].Port < publishes[j].Port
	})

	return publishes, nil
}

// FindPublish returns a publish by its id.
//
// The gateway uses it to work out which box and which port a name means.
func (s *Store) FindPublish(id string) (Publish, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	for _, publish := range s.data.Publishes {
		if publish.ID == id {
			return publish, true
		}
	}
	return Publish{}, false
}

// PublishByProject returns a publish if the project owns it.
func (s *Store) PublishByProject(projectID, id string) (Publish, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	for _, publish := range s.data.Publishes {
		if publish.ID == id && publish.Project == projectID {
			return publish, true
		}
	}
	return Publish{}, false
}

// PublicPublishes returns the public publishes on a box.
//
// The platform re-registers these when a box comes up or a machine comes
// back: a name that is published is a name that works while the box is
// running.
func (s *Store) PublicPublishes(boxID string) []Publish {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	publishes := []Publish{}
	for _, publish := range s.data.Publishes {
		if publish.Box == boxID && publish.Public {
			publishes = append(publishes, publish)
		}
	}
	sort.Slice(publishes, func(i, j int) bool { return publishes[i].ID < publishes[j].ID })
	return publishes
}

// PublishesOnBox returns every publish on a box.
//
// It is what a machine hears when a box goes to sleep or goes away: the
// names stop being registered, and the records stay.
func (s *Store) PublishesOnBox(boxID string) []Publish {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	publishes := []Publish{}
	for _, publish := range s.data.Publishes {
		if publish.Box == boxID {
			publishes = append(publishes, publish)
		}
	}
	return publishes
}

// BoxByID returns a box by its id.
func (s *Store) BoxByID(id string) (Box, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	for _, box := range s.data.Boxes {
		if box.ID == id {
			return box, true
		}
	}
	return Box{}, false
}

// NodeByID returns a node by its id.
func (s *Store) NodeByID(id string) (Node, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	for _, node := range s.data.Nodes {
		if node.ID == id {
			return node, true
		}
	}
	return Node{}, false
}

// PublishName is the host name a publish is reached at.
//
// The name is the publish's id: one name per way in, so the gateway can
// resolve it without a session.
func PublishName(id string) string {
	return id + ".tnthub.app"
}
