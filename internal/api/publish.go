package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// Publish is an open way into a box.
//
// The client asks for one when it wants to reach a box: a port of it, or
// the box itself. The platform answers with a name, and the gateway
// resolves that name back to the box when the traffic arrives.
type Publish struct {
	// ID is the publish's identifier, and the label in the name.
	ID string `json:"id"`
	// Host is the name the publish is reached at, e.g.
	// "pub-1a2b3c4d5e6f.tnthub.app".
	Host string `json:"host"`
	// Box is the box's name.
	Box string `json:"box"`
	// Port is the port inside the box. Zero for a publish of the box
	// itself: the session runs in the box, not in a port of it.
	Port int `json:"port"`
	// Kind says what the publish opens: "port" or "shell".
	Kind string `json:"kind"`
	// Public says the publish is open to anybody: no client certificate
	// is needed, and the name is the address.
	Public bool `json:"public"`
	// Gateway is where the gateway listens. The node publishes there,
	// so the client goes there too.
	Gateway string `json:"gateway"`
	// State is "ready" once the machine has published the port.
	State string `json:"state"`
}

// The kinds of publish.
const (
	// PublishKindPort is a way into a port of a box.
	PublishKindPort = "port"
	// PublishKindShell is a way into the box itself.
	//
	// The session runs in the box: the machine's SSH endpoint is what
	// the client talks to, and the box needs no sshd of its own.
	PublishKindShell = "shell"
)

// Publish states.
const (
	// PublishPending means the platform has asked the machine, and the
	// machine has not answered yet.
	PublishPending = "pending"
	// PublishReady means the machine is publishing the port.
	PublishReady = "ready"
)

// CreatePublish asks for a way into a port of a box.
//
// The platform picks the machine — the one carrying the box — and tells it
// to publish the port. The answer is the name to use.
//
// A publish is a property of the box, so it lives under it:
// `POST /boxes/{id}/publishes`. The box is already in the path; the body
// only says which port.
func (c *Client) CreatePublish(ctx context.Context, boxID string, port int) (*Publish, error) {
	body, err := json.Marshal(map[string]any{"kind": PublishKindPort, "port": port})
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	return c.createPublish(ctx, boxID, body)
}

// CreateShellPublish asks for a way into the box itself.
//
// It is not a port: the session runs in the box, and what the client
// talks to is the machine's SSH endpoint.
func (c *Client) CreateShellPublish(ctx context.Context, boxID string) (*Publish, error) {
	body, err := json.Marshal(map[string]any{"kind": PublishKindShell})
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	return c.createPublish(ctx, boxID, body)
}

// CreatePublicPublish publishes a port to anybody who knows the name.
//
// An empty name asks the platform for a random one. The name is global:
// there is one DNS, so a name is taken or it is not.
func (c *Client) CreatePublicPublish(ctx context.Context, boxID string, port int, name string) (*Publish, error) {
	request := map[string]any{"kind": PublishKindPort, "port": port, "public": true}
	if name != "" {
		request["name"] = name
	}
	body, err := json.Marshal(request)
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	return c.createPublish(ctx, boxID, body)
}

// createPublish asks the platform for a way in.
func (c *Client) createPublish(ctx context.Context, boxID string, body []byte) (*Publish, error) {
	var p Publish
	if err := c.do(ctx, http.MethodPost, boxPublishPath(boxID), body, &p); err != nil {
		return nil, err
	}
	if p.ID == "" {
		return nil, fmt.Errorf("the platform returned an empty publish")
	}
	return &p, nil
}

// DeletePublish closes a publish.
//
// The machine stops publishing the port, and the name goes away with it.
func (c *Client) DeletePublish(ctx context.Context, boxID, id string) error {
	return c.do(ctx, http.MethodDelete, boxPublishPath(boxID, id), nil, nil)
}

// ListPublishes returns the open publishes on a box.
//
// A publish is one client's way in, so the list is the account's own: two
// clients asking for the same port hold two of them.
func (c *Client) ListPublishes(ctx context.Context, boxID string) ([]Publish, error) {
	var raw json.RawMessage
	if err := c.do(ctx, http.MethodGet, boxPublishPath(boxID), nil, &raw); err != nil {
		return nil, err
	}

	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return []Publish{}, nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var publishes []Publish
		if err := json.Unmarshal(raw, &publishes); err != nil {
			return nil, fmt.Errorf("decode publish list: %w", err)
		}
		if publishes == nil {
			return []Publish{}, nil
		}
		return publishes, nil
	}

	var env struct {
		Publishes []Publish `json:"publishes"`
		Items     []Publish `json:"items"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("decode publish list: %w", err)
	}
	switch {
	case env.Publishes != nil:
		return env.Publishes, nil
	case env.Items != nil:
		return env.Items, nil
	}
	return []Publish{}, nil
}

// boxPublishPath builds /boxes/{box}/publishes[/{id}].
func boxPublishPath(boxID string, id ...string) string {
	path := fmt.Sprintf(pathBoxPublishes, url.PathEscape(boxID))
	if len(id) > 0 {
		path = fmt.Sprintf(pathBoxPublish, url.PathEscape(boxID), url.PathEscape(id[0]))
	}
	return path
}
