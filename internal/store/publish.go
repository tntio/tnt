package store

import (
	"context"
	"sort"
	"strings"
	"time"

	"tnthub.com/tnt/internal/api"
)

// Publish is a published endpoint: one box, one port, one name.
//
// The client asks for a publish when it wants to reach a port inside a
// box. The platform answers with a name — <id>.tnthub.app — and the
// gateway resolves that name back to the box and the port when the
// traffic arrives.
//
// A publish is neither the box nor the port: it is one client's way in.
// Two clients asking for the same port get two names, and one of them
// going away does not take the other one with it.
type Publish struct {
	// ID is the publish's identifier, and the label in the name.
	//
	// It is a DNS label, because it goes straight into a host name.
	ID string `json:"id"`
	// Box is the id of the box the publish reaches.
	Box string `json:"box"`
	// Port is the port inside the box.
	Port int `json:"port"`
	// Owner is the account that asked for the publish.
	Owner string `json:"owner"`
	// Node is the id of the machine carrying the box.
	Node string `json:"node"`
	// CreatedAt is when the publish was created.
	CreatedAt string `json:"created_at"`
}

// CreatePublish opens a way into a port of a box.
//
// The account has to own the box: a publish is a way in, and the platform
// does not hand those out for boxes it does not own.
func (b *Backend) CreatePublish(ctx context.Context, boxName string, port int) (*Publish, error) {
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

	name := strings.TrimSpace(boxName)
	if name == "" {
		return nil, api.NewFault(400, "bad_request", "the box name is required")
	}

	var box Box
	found := false
	for _, b := range b.store.data.Boxes {
		if b.Owner == owner.ID && b.Name == name {
			box = b
			found = true
			break
		}
	}
	if !found {
		return nil, api.NewFault(404, api.CodeBoxNotFound, "box %q does not exist", name)
	}

	id, err := randomID("pub-", 6)
	if err != nil {
		return nil, err
	}

	publish := Publish{
		ID:        id,
		Box:       box.ID,
		Port:      port,
		Owner:     owner.ID,
		Node:      box.Node,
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
		if publish.Owner != owner.ID {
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
func (b *Backend) ListPublishes(ctx context.Context, boxName string) ([]api.Publish, error) {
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
		if candidate.Owner == owner.ID && candidate.Name == boxName {
			box = candidate
			found = true
			break
		}
	}
	if !found {
		return nil, api.NewFault(404, api.CodeBoxNotFound, "box %q does not exist", boxName)
	}

	publishes := []api.Publish{}
	for _, publish := range b.store.data.Publishes {
		if publish.Box != box.ID || publish.Owner != owner.ID {
			continue
		}
		publishes = append(publishes, api.Publish{
			ID:    publish.ID,
			Host:  PublishName(publish.ID),
			Box:   box.Name,
			Port:  publish.Port,
			State: api.PublishReady,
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

// PublishByOwner returns a publish if the account owns it.
func (s *Store) PublishByOwner(ownerID, id string) (Publish, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	for _, publish := range s.data.Publishes {
		if publish.ID == id && publish.Owner == ownerID {
			return publish, true
		}
	}
	return Publish{}, false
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
