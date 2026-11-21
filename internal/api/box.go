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
	// BoxStateRunning means the box is running.
	BoxStateRunning = "running"
	// BoxStateSuspend means the box is asleep: its container is gone,
	// its files are kept, and the next connection wakes it.
	BoxStateSuspend = "suspend"
	// BoxStateError means the box could not be started.
	//
	// It is a suspended box that says so. The reason is in the box's
	// events.
	BoxStateError = "error"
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
	// tells it to administrators only.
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
	// Kind is what happened: "created", "running", "suspend", "error"
	// or "moved".
	Kind string `json:"kind"`
	// Message says it in words. It is empty when there is nothing to
	// say, and it carries the reason when there is one.
	Message string `json:"message,omitempty"`
}

// ListBoxes returns the boxes that belong to the current account.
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

// CreateBox creates a sandbox.
//
// The request names the box and nothing else: the platform picks the
// fleet, so the client never says which one.
func (c *Client) CreateBox(ctx context.Context, name string) (*Box, error) {
	body, err := json.Marshal(map[string]string{"name": name})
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
// The owner may always delete their own box. Everybody else needs access
// to the fleet the box lives in.
func (c *Client) DeleteBox(ctx context.Context, name string) error {
	return c.do(ctx, http.MethodDelete, fmt.Sprintf(pathDeleteBox, url.PathEscape(name)), nil, nil)
}

// ListEvents returns what happened to a box, the newest first.
//
// A limit of zero or less asks for the platform's own default.
func (c *Client) ListEvents(ctx context.Context, box string, limit int) ([]Event, error) {
	path := fmt.Sprintf(pathBoxEvents, url.PathEscape(box))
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
