package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// The states a box is in.
//
// A box is a machine: it is either running, or it is asleep with its
// files kept. The third state is the second one under another name: a box
// that could not be started is asleep like any other — its files are
// there, and the next connection tries again — but the last attempt
// failed, and saying so is worth more than saying nothing.
const (
	// BoxStateStarting means the machine has been told to boot the box
	// and has not reported yet whether it came up.
	BoxStateStarting = "starting"
	// BoxStateRunning means the box is running.
	BoxStateRunning = "running"
	// BoxStateStopping means the machine has been told to put the box
	// to sleep and has not reported yet that the final checkpoint is
	// committed.
	BoxStateStopping = "stopping"
	// BoxStateSuspend means the box is asleep: its container is gone,
	// its files are kept, and the next connection wakes it.
	BoxStateSuspend = "suspend"
	// BoxStateError means the box could not be started.
	//
	// It is a suspended box that says so. The reason is in the box's
	// events.
	BoxStateError = "error"
	// BoxStateWaitingCapacity means the box has no machine to run on.
	//
	// Every machine of the fleet is full — or none of them is there —
	// so the box waits instead of being put on a machine that has no
	// room for it. It is not an error: the platform puts the box on a
	// machine as soon as one has room, and the box says so when it
	// comes up.
	BoxStateWaitingCapacity = "waiting_capacity"
)

// The kinds of event a box has.
//
// Most of them are the state the box went into. The two that are not are
// the things that happened to it.
const (
	// EventCreated is the box being made.
	EventCreated = "created"
	// EventMoved is the box moving to another machine.
	EventMoved = "moved"
	// EventAsked is a client asking for a way into the box.
	//
	// It is not a state: the box is where it was. It is a thing that
	// happened to it, and it is what puts the clock back — a box
	// somebody just asked for is a box that is about to be used.
	EventAsked = "asked"
)

// Box is a sandbox.
//
// Every box lives in exactly one fleet. The platform refuses to create a
// box when the caller may use no fleet, so Fleet is never empty.
type Box struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	State string `json:"state"`
	// Fleet is the name of the fleet the box was placed in. The platform
	// tells it to the system project only.
	Fleet string `json:"fleet,omitempty"`
	// Node is the id of the machine the box runs on.
	Node string `json:"node,omitempty"`
	// NodeHost is the machine's name, which is what a person reads.
	NodeHost string `json:"node_host,omitempty"`
}

// Event is one thing that happened to a box.
//
// The events are what a person reads when the state alone does not say
// enough: a box that is in error says why it is in error.
type Event struct {
	// At is when it happened, in RFC 3339.
	At string `json:"at"`
	// Kind is what happened: "created", "starting", "running",
	// "stopping", "suspend", "error", "waiting_capacity", "moved" or
	// "asked".
	Kind string `json:"kind"`
	// Message says it in words. It is empty when there is nothing to
	// say, and it carries the reason when there is one.
	Message string `json:"message,omitempty"`
}

// Connection is one client connection into a box.
//
// It is not an event: an event is history, and a connection is now. The
// gateway writes them down as the clients arrive and go, and the platform
// reads them to know which boxes are in use.
type Connection struct {
	// ID is the connection's own name.
	ID string `json:"id"`
	// Box is the id of the box the connection goes into.
	Box string `json:"box,omitempty"`
	// BoxName is the box's name.
	BoxName string `json:"box_name,omitempty"`
	// Publish is the publish the connection came in on.
	Publish string `json:"publish,omitempty"`
	// Project is the project that connected.
	Project string `json:"project,omitempty"`
	// Client is where the connection came from.
	Client string `json:"client,omitempty"`
	// Since is when the connection opened, in RFC 3339.
	Since string `json:"since"`
}

// ListBoxes returns the boxes that belong to the current project.
//
// The platform might answer with a bare array or with an envelope; both are
// accepted, because the shape is provisional anyway and a strict reading
// would only make the client brittle.
func (c *Client) ListBoxes(ctx context.Context) ([]Box, error) {
	var raw json.RawMessage
	if err := c.do(ctx, http.MethodGet, pathListBoxes, nil, &raw); err != nil {
		return nil, err
	}

	boxes, err := decodeBoxes(raw)
	if err != nil {
		return nil, err
	}
	return boxes, nil
}

// decodeBoxes reads a list of boxes out of a platform response.
func decodeBoxes(raw json.RawMessage) ([]Box, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return []Box{}, nil
	}

	// A bare array: [{"id":…},…]
	if strings.HasPrefix(trimmed, "[") {
		var boxes []Box
		if err := json.Unmarshal(raw, &boxes); err != nil {
			return nil, fmt.Errorf("decode box list: %w", err)
		}
		if boxes == nil {
			return []Box{}, nil
		}
		return boxes, nil
	}

	// An envelope: {"boxes":[…]} or {"items":[…]}
	var env struct {
		Boxes []Box `json:"boxes"`
		Items []Box `json:"items"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("decode box list: %w", err)
	}
	switch {
	case env.Boxes != nil:
		return env.Boxes, nil
	case env.Items != nil:
		return env.Items, nil
	}
	return []Box{}, nil
}

// DefaultBoxFrom is the block a new sandbox forks its root block from
// when the caller names neither a block nor a from block.
const DefaultBoxFrom = "rootfs"

// CreateBox creates a sandbox. The platform picks the fleet, and the root
// block is forked from the public block named rootfs.
func (c *Client) CreateBox(ctx context.Context, name string) (*Box, error) {
	from, err := c.defaultRootfsID(ctx)
	if err != nil {
		return nil, err
	}
	return c.CreateBoxFromBlock(ctx, name, from)
}

// defaultRootfsID resolves the public block named rootfs. A project may
// have its own block with that name; the default source is the public
// template, not the project's block.
func (c *Client) defaultRootfsID(ctx context.Context) (string, error) {
	blocks, err := c.ListBlocks(ctx)
	if err != nil {
		return "", err
	}
	matches := []Block{}
	for _, b := range blocks {
		if b.Name == DefaultBoxFrom && b.Access == BlockAccessPublic {
			matches = append(matches, b)
		}
	}
	if len(matches) == 0 {
		return "", fmt.Errorf("no public block named %q", DefaultBoxFrom)
	}
	if len(matches) > 1 {
		ids := make([]string, 0, len(matches))
		for _, b := range matches {
			ids = append(ids, b.ID)
		}
		return "", fmt.Errorf("%q names %d blocks (%s) — use the id",
			DefaultBoxFrom, len(ids), strings.Join(ids, ", "))
	}
	return matches[0].ID, nil
}

// CreateBoxWithBlock creates a sandbox bound to a root block. An empty
// block uses the default rootfs source.
func (c *Client) CreateBoxWithBlock(ctx context.Context, name, block string) (*Box, error) {
	if block == "" {
		return c.CreateBox(ctx, name)
	}
	return c.createBox(ctx, name, block, "")
}

// CreateBoxFromBlock creates a sandbox whose root block is forked from
// from. An empty from means the default source (rootfs).
func (c *Client) CreateBoxFromBlock(ctx context.Context, name, from string) (*Box, error) {
	if from == "" {
		from = DefaultBoxFrom
	}
	return c.createBox(ctx, name, "", from)
}

func (c *Client) createBox(ctx context.Context, name, block, from string) (*Box, error) {
	req := map[string]string{"name": name}
	if block != "" && from != "" {
		return nil, fmt.Errorf("create box: block and from cannot be used together")
	}
	if block == "" && from == "" {
		from = DefaultBoxFrom
	}
	if block != "" {
		req["block"] = block
	}
	if from != "" {
		req["from"] = from
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}

	var b Box
	if err := c.do(ctx, http.MethodPost, pathCreateBox, body, &b); err != nil {
		return nil, err
	}
	return &b, nil
}

// DeleteBox deletes a sandbox.
//
// The project may always delete its own box. Everybody else needs access
// to the fleet the box lives in.
//
// The box is named by its id.
func (c *Client) DeleteBox(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, fmt.Sprintf(pathDeleteBox, url.PathEscape(id)), nil, nil)
}

// StartBox starts a sandbox by hand.
//
// The platform puts the box on a machine — it may have been asleep, or
// waiting for room — and tells the machine to boot it. The answer is the
// box as the platform sees it now.
func (c *Client) StartBox(ctx context.Context, id string) (*Box, error) {
	var b Box
	if err := c.do(ctx, http.MethodPost, fmt.Sprintf(pathBoxStart, url.PathEscape(id)), nil, &b); err != nil {
		return nil, err
	}
	return &b, nil
}

// StopBox puts a sandbox to sleep by hand.
//
// The machine stops the container and keeps the files: the box is asleep,
// not gone, and the next start brings it back.
func (c *Client) StopBox(ctx context.Context, id string) (*Box, error) {
	var b Box
	if err := c.do(ctx, http.MethodPost, fmt.Sprintf(pathBoxStop, url.PathEscape(id)), nil, &b); err != nil {
		return nil, err
	}
	return &b, nil
}

// ListEvents returns what happened to a box, the newest first.
//
// A limit of zero or less asks for the platform's own default.
func (c *Client) ListEvents(ctx context.Context, boxID string, limit int) ([]Event, error) {
	path := fmt.Sprintf(pathBoxEvents, url.PathEscape(boxID))
	if limit > 0 {
		path = fmt.Sprintf("%s?limit=%d", path, limit)
	}

	var raw json.RawMessage
	if err := c.do(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, err
	}

	events, err := decodeEvents(raw)
	if err != nil {
		return nil, err
	}
	return events, nil
}

// ListConnections returns the connections that are open into a box.
//
// A connection is a client that is in the box right now: the gateway
// writes them down as the clients arrive and go.
func (c *Client) ListConnections(ctx context.Context, boxID string) ([]Connection, error) {
	path := fmt.Sprintf(pathBoxConnections, url.PathEscape(boxID))

	var raw json.RawMessage
	if err := c.do(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, err
	}

	return decodeConnections(raw)
}

// decodeConnections reads a list of connections out of a platform
// response.
func decodeConnections(raw json.RawMessage) ([]Connection, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return []Connection{}, nil
	}

	// A bare array: [{"id":…},…]
	if strings.HasPrefix(trimmed, "[") {
		var connections []Connection
		if err := json.Unmarshal(raw, &connections); err != nil {
			return nil, fmt.Errorf("decode connection list: %w", err)
		}
		if connections == nil {
			return []Connection{}, nil
		}
		return connections, nil
	}

	// An envelope: {"connections":[…]} or {"items":[…]}
	var env struct {
		Connections []Connection `json:"connections"`
		Items       []Connection `json:"items"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("decode connection list: %w", err)
	}
	switch {
	case env.Connections != nil:
		return env.Connections, nil
	case env.Items != nil:
		return env.Items, nil
	}
	return []Connection{}, nil
}

// decodeEvents reads a list of events out of a platform response.
func decodeEvents(raw json.RawMessage) ([]Event, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return []Event{}, nil
	}

	// A bare array: [{"kind":…},…]
	if strings.HasPrefix(trimmed, "[") {
		var events []Event
		if err := json.Unmarshal(raw, &events); err != nil {
			return nil, fmt.Errorf("decode event list: %w", err)
		}
		if events == nil {
			return []Event{}, nil
		}
		return events, nil
	}

	// An envelope: {"events":[…]} or {"items":[…]}
	var env struct {
		Events []Event `json:"events"`
		Items  []Event `json:"items"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("decode event list: %w", err)
	}
	switch {
	case env.Events != nil:
		return env.Events, nil
	case env.Items != nil:
		return env.Items, nil
	}
	return []Event{}, nil
}
