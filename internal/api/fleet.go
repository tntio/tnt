package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// Fleet is a group of sandboxes.
//
// A box always lives in exactly one fleet. The fleet decides who may
// create boxes in it — its owner, its members, everybody if it is public,
// and the users on its allow list.
type Fleet struct {
	// ID is the fleet's identifier.
	ID string `json:"id"`
	// Name is the fleet's name, unique across the platform.
	Name string `json:"name"`
	// Owner is the id of the account that created the fleet.
	Owner string `json:"owner"`
	// OwnerLogin is the owner's login name, for display.
	OwnerLogin string `json:"owner_login,omitempty"`
	// Access says how the caller may use this fleet: "owner", "member",
	// "whitelist" or "public".
	Access string `json:"access"`
	// Public reports whether everybody may use the fleet.
	Public bool `json:"public"`
	// Members is the number of accounts that joined the fleet.
	Members int `json:"members"`
	// Boxes is the number of sandboxes in the fleet.
	Boxes int `json:"boxes"`
	// Nodes is the number of machines serving the fleet.
	Nodes int `json:"nodes"`
	// CreatedAt is when the fleet was created.
	CreatedAt string `json:"created_at,omitempty"`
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
}

// pathNodeChannel is where a node asks where the node channel is.
const pathNodeChannel = "/nodes/channel"

// Fleet access levels, as the platform reports them.
const (
	// AccessOwner means the caller created the fleet.
	AccessOwner = "owner"
	// AccessMember means the caller joined the fleet.
	AccessMember = "member"
	// AccessWhitelist means the caller is on the fleet's allow list.
	AccessWhitelist = "whitelist"
	// AccessPublic means the fleet is open to everybody.
	AccessPublic = "public"
)

// CreateFleet creates a fleet owned by the current account.
func (c *Client) CreateFleet(ctx context.Context, name string) (*Fleet, error) {
	body, err := json.Marshal(map[string]string{"name": name})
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
// can use the fleet may still create and delete boxes in it.
func (c *Client) DeleteFleet(ctx context.Context, name string) error {
	return c.do(ctx, http.MethodDelete, fleetPath(pathDeleteFleet, name), nil, nil)
}

// JoinFleet joins the current account to a fleet.
//
// The fleet must be open for joining: public, or the account is on its
// allow list.
func (c *Client) JoinFleet(ctx context.Context, name string) (*Fleet, error) {
	var f Fleet
	if err := c.do(ctx, http.MethodPost, fleetPath(pathJoinFleet, name), nil, &f); err != nil {
		return nil, err
	}
	return &f, nil
}

// ChannelInfo says where the platform's node channel listens.
type ChannelInfo struct {
	// Address is the node channel's address, e.g. "127.0.0.1:8444".
	Address string `json:"address"`
}

// NodeChannel returns the address of the platform's node channel.
//
// A node does not have to be told where the channel is: the platform
// knows where its own control plane listens, and says so.
func (c *Client) NodeChannel(ctx context.Context) (*ChannelInfo, error) {
	var info ChannelInfo
	if err := c.do(ctx, http.MethodGet, pathNodeChannel, nil, &info); err != nil {
		return nil, err
	}
	if strings.TrimSpace(info.Address) == "" {
		return nil, fmt.Errorf("the platform did not say where its node channel is")
	}
	return &info, nil
}

// RegisterNode registers this machine as a node of a fleet.
//
// Registering again is how a node checks in, so the platform updates the
// node's last-seen time instead of making a second one.
func (c *Client) RegisterNode(ctx context.Context, fleet, host string) (*Node, error) {
	body, err := json.Marshal(map[string]string{"host": host})
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}

	var n Node
	if err := c.do(ctx, http.MethodPost, fleetPath(pathFleetNodes, fleet), body, &n); err != nil {
		return nil, err
	}
	return &n, nil
}

// RemoveNode takes a machine out of a fleet.
func (c *Client) RemoveNode(ctx context.Context, fleet, host string) error {
	path := fleetPath(pathFleetNodes, fleet) + "/" + url.PathEscape(host)
	return c.do(ctx, http.MethodDelete, path, nil, nil)
}

// ListNodes returns the machines serving a fleet.
func (c *Client) ListNodes(ctx context.Context, fleet string) ([]Node, error) {
	var raw json.RawMessage
	if err := c.do(ctx, http.MethodGet, fleetPath(pathFleetNodes, fleet), nil, &raw); err != nil {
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

// fleetPath fills a fleet path template with an escaped fleet name.
func fleetPath(format, name string) string {
	return fmt.Sprintf(format, url.PathEscape(name))
}
