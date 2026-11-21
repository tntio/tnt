package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
)

// Publish is an open way into a port of a box.
//
// The client asks for one when it wants to reach a port: the platform
// answers with a name, and the gateway resolves that name back to the box
// and the port when the traffic arrives.
type Publish struct {
	// ID is the publish's identifier, and the label in the name.
	ID string `json:"id"`
	// Host is the name the publish is reached at, e.g.
	// "pub-1a2b3c4d5e6f.tnthub.app".
	Host string `json:"host"`
	// Box is the box's name.
	Box string `json:"box"`
	// Port is the port inside the box.
	Port int `json:"port"`
	// Gateway is where the gateway listens. The node publishes there,
	// so the client goes there too.
	Gateway string `json:"gateway"`
	// State is "ready" once the machine has published the port.
	State string `json:"state"`
}

// The publish endpoints.
const (
	pathPublishes = "/publishes"
	pathPublish   = "/publishes/%s"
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
func (c *Client) CreatePublish(ctx context.Context, box string, port int) (*Publish, error) {
	body, err := json.Marshal(map[string]any{"box": box, "port": port})
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}

	var p Publish
	if err := c.do(ctx, http.MethodPost, pathPublishes, body, &p); err != nil {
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
func (c *Client) DeletePublish(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, fmt.Sprintf(pathPublish, url.PathEscape(id)), nil, nil)
}
