package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// Fleet is a pool of machines.
//
// It is not a group of people and not a group of sandboxes: it is the
// machines a project may put its sandboxes on. A box always lives in
// exactly one fleet.
//
// The fleet decides who may place boxes on those machines: its members,
// and everybody when it is public. Nothing else does — not even the
// system project, which manages the fleets but uses one on the same
// terms as anybody else. It has no owner: fleets are the platform's
// layer.
//
// A fleet is not a way into another project's boxes. The boxes on those
// machines stay theirs: a project is the unit of isolation.
type Fleet struct {
	// ID is the fleet's identifier.
	ID string `json:"id"`
	// Name is the fleet's name, unique across the platform.
	Name string `json:"name"`
	// Access says how the caller may use this fleet: "member", "public"
	// or "none".
	Access string `json:"access"`
	// Public reports whether everybody may use the fleet.
	Public bool `json:"public"`
	// Members is the number of accounts on the fleet's member list.
	Members int `json:"members"`
	// Boxes is the number of sandboxes in the fleet.
	Boxes int `json:"boxes"`
	// Nodes is the number of machines serving the fleet.
	Nodes int `json:"nodes"`
	// CreatedAt is when the fleet was created.
	CreatedAt string `json:"created_at,omitempty"`
	// IdleMinutes is how long a box of this fleet may sit idle before
	// the machine puts it to sleep. Zero means it never sleeps.
	IdleMinutes int `json:"idle_minutes,omitempty"`
	// CPUs is how many CPUs each box of this fleet gets. Zero leaves
	// it to the runtime.
	CPUs int `json:"cpus,omitempty"`
	// MemoryMiB is how much memory each box of this fleet gets, in
	// MiB. Zero leaves it to the runtime.
	MemoryMiB int `json:"memory_mib,omitempty"`
	// OversubscriptionRatio is how full a machine of the fleet may get.
	//
	// It is a factor: 1.0 means the machine is full when the boxes on
	// it ask for everything it has, and 2.0 means it may be asked for
	// twice as much. Zero means the default, which is 1.0 — no
	// oversubscription at all.
	OversubscriptionRatio float64 `json:"oversubscription_ratio,omitempty"`
}

// FleetSettings are the parts of a fleet the system project chooses.
//
// They say what the fleet's boxes are like: how big they are, and how
// long they may sit unused before the machine puts them to sleep.
type FleetSettings struct {
	// IdleMinutes is how long a box of the fleet may sit idle before
	// the machine puts it to sleep. Zero means the boxes never sleep.
	IdleMinutes int `json:"idle_minutes,omitempty"`
	// CPUs is how many CPUs each box of the fleet gets. Zero leaves it
	// to the runtime.
	CPUs int `json:"cpus,omitempty"`
	// MemoryMiB is how much memory each box of the fleet gets, in MiB.
	// Zero leaves it to the runtime.
	MemoryMiB int `json:"memory_mib,omitempty"`
	// OversubscriptionRatio is how full a machine of the fleet may get.
	// Zero means the default, which is 1.0.
	OversubscriptionRatio float64 `json:"oversubscription_ratio,omitempty"`
}

// Member is an account on a fleet's member list.
type Member struct {
	// ID is the project id — the identity, and what the list stores.
	ID string `json:"id"`
	// Name is the project's name, for display. It is empty when the id
	// no longer names a project.
	Name string `json:"name,omitempty"`
}

// Node is a machine that serves a fleet.
type Node struct {
	// ID is the node's identifier.
	ID string `json:"id"`
	// Fleet is the id of the fleet the node serves.
	Fleet string `json:"fleet"`
	// Host is the machine's name.
	Host string `json:"host"`
	// State is the node's state: "ready" while it checks in.
	State string `json:"state"`
	// LastSeen is when the node last checked in.
	LastSeen string `json:"last_seen,omitempty"`
	// SharedFS says the machine keeps its fleet directory on a shared
	// filesystem — JuiceFS — where another machine of the same fleet
	// sees the same files.
	SharedFS bool `json:"shared_fs,omitempty"`
}

// Fleet access levels, as the platform reports them.
//
// They say what the caller may do with the fleet — put its own boxes on
// the machines — and nothing else.
const (
	// AccessMember means the caller is on the fleet's member list.
	AccessMember = "member"
	// AccessPublic means the fleet is open to everybody.
	AccessPublic = "public"
	// AccessNone means the caller may not use the fleet: it is not on
	// the member list, and the fleet is not public. The system project
	// sees it all the same — it manages the fleets — but managing one
	// is not using it.
	AccessNone = "none"
)

// CreateFleet creates a fleet owned by the current account.
func (c *Client) CreateFleet(ctx context.Context, name string, settings FleetSettings) (*Fleet, error) {
	body, err := json.Marshal(struct {
		Name string `json:"name"`
		FleetSettings
	}{Name: name, FleetSettings: settings})
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}

	var f Fleet
	if err := c.do(ctx, http.MethodPost, pathCreateFleet, body, &f); err != nil {
		return nil, err
	}
	return &f, nil
}

// ListFleets returns the fleets the current account can see.
//
// The platform may answer with a bare array or with an envelope; both are
// accepted, for the same reason the box list accepts both.
//
// Only the system project may list fleets: it manages them. The access
// each one carries says whether the caller may put boxes on it.
func (c *Client) ListFleets(ctx context.Context) ([]Fleet, error) {
	var raw json.RawMessage
	if err := c.do(ctx, http.MethodGet, pathListFleets, nil, &raw); err != nil {
		return nil, err
	}
	return decodeFleets(raw)
}

// decodeFleets reads a list of fleets out of a platform response.
func decodeFleets(raw json.RawMessage) ([]Fleet, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return []Fleet{}, nil
	}

	if strings.HasPrefix(trimmed, "[") {
		var fleets []Fleet
		if err := json.Unmarshal(raw, &fleets); err != nil {
			return nil, fmt.Errorf("decode fleet list: %w", err)
		}
		if fleets == nil {
			return []Fleet{}, nil
		}
		return fleets, nil
	}

	var env struct {
		Fleets []Fleet `json:"fleets"`
		Items  []Fleet `json:"items"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("decode fleet list: %w", err)
	}
	switch {
	case env.Fleets != nil:
		return env.Fleets, nil
	case env.Items != nil:
		return env.Items, nil
	}
	return []Fleet{}, nil
}

// DeleteFleet deletes a fleet.
//
// Only the account that created a fleet may delete it; everybody else who
// can use the fleet may still place their own boxes on its machines.
//
// The fleet is named by its id.
func (c *Client) DeleteFleet(ctx context.Context, fleetID string) error {
	return c.do(ctx, http.MethodDelete, fleetPath(pathFleet, fleetID), nil, nil)
}

// AddFleetMember puts an account on a fleet's member list.
//
// An empty account adds the caller — that is `tnt fleet join`. Otherwise
// the account is named by id.
func (c *Client) AddFleetMember(ctx context.Context, fleetID, account string) (*Fleet, error) {
	body, err := json.Marshal(map[string]string{"account": account})
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}

	var f Fleet
	if err := c.do(ctx, http.MethodPost, fleetPath(pathFleetMembers, fleetID), body, &f); err != nil {
		return nil, err
	}
	return &f, nil
}

// RemoveFleetMember takes an account off a fleet's member list.
func (c *Client) RemoveFleetMember(ctx context.Context, fleetID, account string) error {
	return c.do(ctx, http.MethodDelete, fleetPath(pathFleetMember, fleetID, account), nil, nil)
}

// ListFleetMembers returns the accounts on a fleet's member list.
func (c *Client) ListFleetMembers(ctx context.Context, fleetID string) ([]Member, error) {
	var raw json.RawMessage
	if err := c.do(ctx, http.MethodGet, fleetPath(pathFleetMembers, fleetID), nil, &raw); err != nil {
		return nil, err
	}

	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return []Member{}, nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var members []Member
		if err := json.Unmarshal(raw, &members); err != nil {
			return nil, fmt.Errorf("decode member list: %w", err)
		}
		if members == nil {
			return []Member{}, nil
		}
		return members, nil
	}

	var env struct {
		Members []Member `json:"members"`
		Items   []Member `json:"items"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("decode member list: %w", err)
	}
	switch {
	case env.Members != nil:
		return env.Members, nil
	case env.Items != nil:
		return env.Items, nil
	}
	return []Member{}, nil
}

// SetFleetPublic opens or closes a fleet to everybody.
//
// Public is a property of the fleet, not a membership: the fleet keeps its
// member list either way.
func (c *Client) SetFleetPublic(ctx context.Context, fleetID string, public bool) (*Fleet, error) {
	body, err := json.Marshal(map[string]bool{"public": public})
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}

	var f Fleet
	if err := c.do(ctx, http.MethodPatch, fleetPath(pathFleet, fleetID), body, &f); err != nil {
		return nil, err
	}
	return &f, nil
}

// GetFleet returns one fleet.
func (c *Client) GetFleet(ctx context.Context, fleetID string) (*Fleet, error) {
	var f Fleet
	if err := c.do(ctx, http.MethodGet, fleetPath(pathFleet, fleetID), nil, &f); err != nil {
		return nil, err
	}
	return &f, nil
}

// RegisterNode registers this machine as a node of a fleet.
//
// Registering again is how a node checks in, so the platform updates the
// node's last-seen time instead of making a second one.
func (c *Client) RegisterNode(ctx context.Context, fleetID, host string, sharedFS bool) (*Node, error) {
	body, err := json.Marshal(struct {
		Host     string `json:"host"`
		SharedFS bool   `json:"shared_fs"`
	}{Host: host, SharedFS: sharedFS})
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}

	var n Node
	if err := c.do(ctx, http.MethodPost, fleetPath(pathFleetNodes, fleetID), body, &n); err != nil {
		return nil, err
	}
	return &n, nil
}

// RemoveNode takes a machine out of a fleet.
//
// The machine is named by id: two machines may report the same host name.
func (c *Client) RemoveNode(ctx context.Context, fleetID, nodeID string) error {
	return c.do(ctx, http.MethodDelete, fleetPath(pathFleetNode, fleetID, nodeID), nil, nil)
}

// ListNodes returns the machines serving a fleet.
func (c *Client) ListNodes(ctx context.Context, fleetID string) ([]Node, error) {
	var raw json.RawMessage
	if err := c.do(ctx, http.MethodGet, fleetPath(pathFleetNodes, fleetID), nil, &raw); err != nil {
		return nil, err
	}

	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return []Node{}, nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var nodes []Node
		if err := json.Unmarshal(raw, &nodes); err != nil {
			return nil, fmt.Errorf("decode node list: %w", err)
		}
		if nodes == nil {
			return []Node{}, nil
		}
		return nodes, nil
	}

	var env struct {
		Nodes []Node `json:"nodes"`
		Items []Node `json:"items"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("decode node list: %w", err)
	}
	switch {
	case env.Nodes != nil:
		return env.Nodes, nil
	case env.Items != nil:
		return env.Items, nil
	}
	return []Node{}, nil
}

// fleetPath fills a fleet path template with escaped path segments.
func fleetPath(format string, args ...string) string {
	escaped := make([]any, len(args))
	for i, arg := range args {
		escaped[i] = url.PathEscape(arg)
	}
	return fmt.Sprintf(format, escaped...)
}
