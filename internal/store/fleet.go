package store

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"tnthub.com/tnt/internal/api"
)

// Fleet is a group of sandboxes.
//
// The fleet is the unit of access: who may create boxes in it. It has no
// owner — fleets are the platform's administrative layer, and every
// administrator manages them — so access is decided by two things only:
// the fleet's **public** flag, and its **members**.
//
// A member is an account id. Members are added and removed by an
// administrator, either through the API or through `tnt fleet join` for
// the administrator's own account.
type Fleet struct {
	// ID is the fleet's identifier.
	ID string `json:"id"`
	// Name is the fleet's name, unique across the platform.
	Name string `json:"name"`
	// Public opens the fleet to everybody.
	Public bool `json:"public"`
	// Members are the ids of the accounts that may use the fleet.
	Members []string `json:"members"`
	// Seq is the creation sequence: the newest fleet has the highest
	// number. The platform puts a box into the newest fleet an account
	// may use, so "newest" has to be a fact, not a guess from the clock.
	Seq int `json:"seq"`
	// CreatedAt is when the fleet was created.
	CreatedAt string `json:"created_at"`
}

// Node is a machine that serves a fleet.
type Node struct {
	// ID is the node's identifier.
	ID string `json:"id"`
	// Fleet is the id of the fleet the node serves.
	Fleet string `json:"fleet"`
	// Host is the machine's name.
	Host string `json:"host"`
	// State is the node's state.
	State string `json:"state"`
	// LastSeen is when the node last checked in.
	LastSeen string `json:"last_seen"`
}

// Node states.
//
// A node is ready while it holds a connection to the platform, and lost
// once that connection is gone. The node itself stays: the next connection
// is the same node again.
const (
	// NodeStateReady means the node is connected.
	NodeStateReady = "ready"
	// NodeStateLost means the node is not connected.
	NodeStateLost = "lost"
)

// requireAdmin refuses the operation when the account is not an
// administrator.
//
// The fleets are the platform's administrative layer, so they are for
// administrators only. Everybody else gets **usage rights** — the right to
// create and delete boxes in a fleet — and an administrator hands those
// out by putting the account on the fleet's member list, or by making the
// fleet public.
//
// The caller must hold the lock.
func (s *Store) requireAdmin(user User) error {
	if !user.Admin {
		return api.NewFault(403, api.CodeAdminRequired,
			"this command is for administrators only")
	}
	return nil
}

// CreateFleet creates a fleet owned by the current account.
func (b *Backend) CreateFleet(ctx context.Context, name string) (*api.Fleet, error) {
	b.store.mu.Lock()
	defer b.store.mu.Unlock()
	b.store.reloadLocked()

	caller, err := b.store.userForToken(b.token)
	if err != nil {
		return nil, err
	}
	if err := b.store.requireAdmin(caller); err != nil {
		return nil, err
	}

	name = strings.TrimSpace(name)
	if name == "" {
		return nil, api.NewFault(400, "bad_request", "the fleet name is required")
	}
	if _, ok := b.store.findFleet(name); ok {
		return nil, api.NewFault(409, api.CodeFleetExists, "fleet %q already exists", name)
	}

	id, err := randomID("flt_", 6)
	if err != nil {
		return nil, err
	}

	// The creation sequence is what "newest" means when a box is created
	// without choosing a fleet.
	seq := 0
	for _, existing := range b.store.data.Fleets {
		if existing.Seq > seq {
			seq = existing.Seq
		}
	}

	fleet := Fleet{
		ID:        id,
		Name:      name,
		Public:    false,
		Members:   []string{},
		Seq:       seq + 1,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	b.store.data.Fleets = append(b.store.data.Fleets, fleet)

	if err := b.store.save(); err != nil {
		return nil, err
	}
	view, _ := b.store.fleetView(fleet, caller)
	return view, nil
}

// ListFleets returns the fleets the current account can see.
//
// A fleet is visible when the account owns it, joined it, may use it
// because it is public, or is on its allow list.
//
// Listing is an administrative act: the accounts that only have usage
// rights see their fleets through the boxes they own, not through the
// fleet list.
func (b *Backend) ListFleets(ctx context.Context) ([]api.Fleet, error) {
	b.store.mu.Lock()
	defer b.store.mu.Unlock()
	b.store.reloadLocked()

	caller, err := b.store.userForToken(b.token)
	if err != nil {
		return nil, err
	}
	if err := b.store.requireAdmin(caller); err != nil {
		return nil, err
	}

	fleets := []api.Fleet{}
	for _, fleet := range b.store.data.Fleets {
		view, ok := b.store.fleetView(fleet, caller)
		if !ok {
			continue
		}
		fleets = append(fleets, *view)
	}

	sort.Slice(fleets, func(i, j int) bool { return fleets[i].Name < fleets[j].Name })
	return fleets, nil
}

// DeleteFleet deletes a fleet.
//
// Only the account that created a fleet may delete it. The accounts that
// merely may use it — members, the public, the allow list — may create and
// delete boxes in it, but never the fleet itself.
//
// A fleet that still holds boxes is not deleted: the boxes would lose
// their home, so the caller is told to empty it first.
func (b *Backend) DeleteFleet(ctx context.Context, name string) error {
	b.store.mu.Lock()
	defer b.store.mu.Unlock()
	b.store.reloadLocked()

	caller, err := b.store.userForToken(b.token)
	if err != nil {
		return err
	}
	if err := b.store.requireAdmin(caller); err != nil {
		return err
	}

	fleet, ok := b.store.findFleet(name)
	if !ok {
		return api.NewFault(404, api.CodeFleetNotFound, "fleet %q does not exist", name)
	}

	// The machines are the fleet's nodes: a pool with machines in it is
	// not empty, and the boxes on those machines are still running.
	if n := b.store.countNodes(fleet.ID); n > 0 {
		return api.NewFault(409, api.CodeFleetNotEmpty,
			"fleet %q still has %d machine(s) in it — disconnect them first", fleet.Name, n)
	}
	if n := b.store.countBoxes(fleet.ID); n > 0 {
		return api.NewFault(409, api.CodeFleetNotEmpty,
			"fleet %q still holds %d box(es) — delete them first", fleet.Name, n)
	}

	kept := b.store.data.Fleets[:0]
	for _, f := range b.store.data.Fleets {
		if f.ID != fleet.ID {
			kept = append(kept, f)
		}
	}
	b.store.data.Fleets = kept

	nodes := b.store.data.Nodes[:0]
	for _, node := range b.store.data.Nodes {
		if node.Fleet != fleet.ID {
			nodes = append(nodes, node)
		}
	}
	b.store.data.Nodes = nodes

	return b.store.save()
}

// AddMember puts an account on the fleet's member list.
//
// Membership is how a fleet is handed to an ordinary account: a member may
// create and delete boxes in it, and the platform may place its boxes
// there. Adding an account that is already a member changes nothing.
//
// An empty account means the caller — that is the self-service half of
// `tnt fleet join`. Everybody else is named by id: an id is the account's
// identity, and a login name is not unique.
func (b *Backend) AddMember(ctx context.Context, fleetName, account string) (*api.Fleet, error) {
	b.store.mu.Lock()
	defer b.store.mu.Unlock()
	b.store.reloadLocked()

	caller, err := b.store.userForToken(b.token)
	if err != nil {
		return nil, err
	}
	if err := b.store.requireAdmin(caller); err != nil {
		return nil, err
	}

	fleet, ok := b.store.findFleet(fleetName)
	if !ok {
		return nil, api.NewFault(404, api.CodeFleetNotFound, "fleet %q does not exist", fleetName)
	}

	member, err := b.store.memberFor(caller, account)
	if err != nil {
		return nil, err
	}

	if !containsID(fleet.Members, member.ID) {
		for i := range b.store.data.Fleets {
			if b.store.data.Fleets[i].ID != fleet.ID {
				continue
			}
			b.store.data.Fleets[i].Members = append(b.store.data.Fleets[i].Members, member.ID)
			fleet = b.store.data.Fleets[i]
		}
		if err := b.store.save(); err != nil {
			return nil, err
		}
	}

	view, _ := b.store.fleetView(fleet, caller)
	return view, nil
}

// RemoveMember takes an account off the fleet's member list.
func (b *Backend) RemoveMember(ctx context.Context, fleetName, account string) error {
	b.store.mu.Lock()
	defer b.store.mu.Unlock()
	b.store.reloadLocked()

	caller, err := b.store.userForToken(b.token)
	if err != nil {
		return err
	}
	if err := b.store.requireAdmin(caller); err != nil {
		return err
	}

	fleet, ok := b.store.findFleet(fleetName)
	if !ok {
		return api.NewFault(404, api.CodeFleetNotFound, "fleet %q does not exist", fleetName)
	}
	member, err := b.store.memberFor(caller, account)
	if err != nil {
		return err
	}

	for i := range b.store.data.Fleets {
		if b.store.data.Fleets[i].ID != fleet.ID {
			continue
		}
		kept := b.store.data.Fleets[i].Members[:0]
		found := false
		for _, id := range b.store.data.Fleets[i].Members {
			if id == member.ID {
				found = true
				continue
			}
			kept = append(kept, id)
		}
		if !found {
			return api.NewFault(404, api.CodeMemberNotFound,
				"account %q is not a member of fleet %q", member.ID, fleet.Name)
		}
		b.store.data.Fleets[i].Members = kept
		return b.store.save()
	}
	return api.NewFault(404, api.CodeFleetNotFound, "fleet %q does not exist", fleetName)
}

// ListMembers returns the accounts on the fleet's member list.
//
// The list is by account id; the login is resolved for display, and left
// empty for an id that no longer names an account (the state file can be
// edited by hand).
func (b *Backend) ListMembers(ctx context.Context, fleetName string) ([]api.Member, error) {
	b.store.mu.Lock()
	defer b.store.mu.Unlock()
	b.store.reloadLocked()

	caller, err := b.store.userForToken(b.token)
	if err != nil {
		return nil, err
	}
	if err := b.store.requireAdmin(caller); err != nil {
		return nil, err
	}

	fleet, ok := b.store.findFleet(fleetName)
	if !ok {
		return nil, api.NewFault(404, api.CodeFleetNotFound, "fleet %q does not exist", fleetName)
	}

	members := []api.Member{}
	for _, id := range fleet.Members {
		member := api.Member{ID: id}
		if user, found := b.store.userByID(id); found {
			member.Login = user.Login
		}
		members = append(members, member)
	}
	sort.Slice(members, func(i, j int) bool {
		if members[i].Login == members[j].Login {
			return members[i].ID < members[j].ID
		}
		return members[i].Login < members[j].Login
	})
	return members, nil
}

// SetFleetPublic changes whether everybody may use the fleet.
//
// It is a property of the fleet, not a membership: public fleets have a
// member list too, and a public fleet can be closed again.
func (b *Backend) SetFleetPublic(ctx context.Context, fleetName string, public bool) (*api.Fleet, error) {
	b.store.mu.Lock()
	defer b.store.mu.Unlock()
	b.store.reloadLocked()

	caller, err := b.store.userForToken(b.token)
	if err != nil {
		return nil, err
	}
	if err := b.store.requireAdmin(caller); err != nil {
		return nil, err
	}

	fleet, ok := b.store.findFleet(fleetName)
	if !ok {
		return nil, api.NewFault(404, api.CodeFleetNotFound, "fleet %q does not exist", fleetName)
	}

	for i := range b.store.data.Fleets {
		if b.store.data.Fleets[i].ID == fleet.ID {
			b.store.data.Fleets[i].Public = public
			fleet = b.store.data.Fleets[i]
		}
	}
	if err := b.store.save(); err != nil {
		return nil, err
	}

	view, _ := b.store.fleetView(fleet, caller)
	return view, nil
}

// GetFleet returns one fleet as the caller sees it.
func (b *Backend) GetFleet(ctx context.Context, fleetName string) (*api.Fleet, error) {
	b.store.mu.Lock()
	defer b.store.mu.Unlock()
	b.store.reloadLocked()

	caller, err := b.store.userForToken(b.token)
	if err != nil {
		return nil, err
	}
	if err := b.store.requireAdmin(caller); err != nil {
		return nil, err
	}

	fleet, ok := b.store.findFleet(fleetName)
	if !ok {
		return nil, api.NewFault(404, api.CodeFleetNotFound, "fleet %q does not exist", fleetName)
	}
	view, _ := b.store.fleetView(fleet, caller)
	return view, nil
}

// memberFor resolves who a member request names.
//
// An empty account is the caller. Anything else must be an account id: an
// id is the account's identity, and a login name can name more than one
// account.
func (s *Store) memberFor(caller User, account string) (User, error) {
	account = strings.TrimSpace(account)
	if account == "" {
		return caller, nil
	}
	if user, ok := s.userByID(account); ok {
		return user, nil
	}
	return User{}, api.NewFault(404, api.CodeAccountNotFound,
		"no account %q — members are named by account id", account)
}

// RegisterNode registers this machine as a node of a fleet.
//
// Registering again is how a node checks in: the same host on the same
// fleet keeps its identity and gets a fresh last-seen time.
func (b *Backend) RegisterNode(ctx context.Context, fleetName, host string) (*api.Node, error) {
	b.store.mu.Lock()
	defer b.store.mu.Unlock()
	b.store.reloadLocked()

	caller, err := b.store.userForToken(b.token)
	if err != nil {
		return nil, err
	}

	node, err := b.store.registerNodeLocked(caller, fleetName, host)
	if err != nil {
		return nil, err
	}
	return nodeView(node), nil
}

// RegisterNodeFor registers a machine as a node of a fleet on behalf of an
// account.
//
// The account id is all the node channel has: it learns who is calling from
// the client certificate, and the certificate carries nothing but the
// account.
func (s *Store) RegisterNodeFor(accountID, fleetName, host string) (Node, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	user, ok := s.userByID(accountID)
	if !ok {
		return Node{}, api.NewFault(401, "invalid_token", "the account is unknown")
	}
	return s.registerNodeLocked(user, fleetName, host)
}

// registerNodeLocked does the work of registering a node.
//
// The caller holds the lock.
func (s *Store) registerNodeLocked(user User, fleetName, host string) (Node, error) {
	if err := s.requireAdmin(user); err != nil {
		return Node{}, err
	}

	fleet, ok := s.findFleet(fleetName)
	if !ok {
		return Node{}, api.NewFault(404, api.CodeFleetNotFound, "fleet %q does not exist", fleetName)
	}
	if _, ok := s.fleetAccess(fleet, user); !ok {
		return Node{}, api.NewFault(403, api.CodeFleetForbidden,
			"you are not allowed to use fleet %q", fleet.Name)
	}

	host = strings.TrimSpace(host)
	if host == "" {
		return Node{}, api.NewFault(400, "bad_request", "the node host is required")
	}

	now := time.Now().UTC().Format(time.RFC3339)
	for i, node := range s.data.Nodes {
		if node.Fleet != fleet.ID || node.Host != host {
			continue
		}
		s.data.Nodes[i].LastSeen = now
		s.data.Nodes[i].State = NodeStateReady
		if err := s.save(); err != nil {
			return Node{}, err
		}
		return s.data.Nodes[i], nil
	}

	id, err := randomID("nod_", 6)
	if err != nil {
		return Node{}, err
	}
	node := Node{
		ID:       id,
		Fleet:    fleet.ID,
		Host:     host,
		State:    NodeStateReady,
		LastSeen: now,
	}
	s.data.Nodes = append(s.data.Nodes, node)

	if err := s.save(); err != nil {
		return Node{}, err
	}
	return node, nil
}

// MarkNodeLost records that a node's connection is gone.
//
// The node is not deleted: it keeps its identity, so the next connection is
// the same node again. Only its state changes — from ready to lost.
func (s *Store) MarkNodeLost(fleetName, host string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	fleet, ok := s.findFleet(fleetName)
	if !ok {
		return nil
	}
	host = strings.TrimSpace(host)
	for i, node := range s.data.Nodes {
		if node.Fleet != fleet.ID || node.Host != host {
			continue
		}
		if s.data.Nodes[i].State == NodeStateLost {
			return nil
		}
		s.data.Nodes[i].State = NodeStateLost
		s.data.Nodes[i].LastSeen = time.Now().UTC().Format(time.RFC3339)
		return s.save()
	}
	return nil
}

// RemoveNode takes a machine out of a fleet.
//
// The machine is named by **id**, not by host: the id is the node's
// identity, and two machines may report the same host name.
//
// This is how a pool empties: a machine that is not serving anything is
// not a member of it any more. The boxes that ran on it keep their
// record — a workload does not vanish because its machine left — but
// nothing new is placed there.
func (b *Backend) RemoveNode(ctx context.Context, fleetName, nodeID string) error {
	b.store.mu.Lock()
	defer b.store.mu.Unlock()
	b.store.reloadLocked()

	caller, err := b.store.userForToken(b.token)
	if err != nil {
		return err
	}
	if err := b.store.requireAdmin(caller); err != nil {
		return err
	}

	fleet, ok := b.store.findFleet(fleetName)
	if !ok {
		return api.NewFault(404, api.CodeFleetNotFound, "fleet %q does not exist", fleetName)
	}

	nodeID = strings.TrimSpace(nodeID)
	kept := b.store.data.Nodes[:0]
	found := false
	for _, node := range b.store.data.Nodes {
		if node.Fleet == fleet.ID && node.ID == nodeID {
			found = true
			continue
		}
		kept = append(kept, node)
	}
	if !found {
		return api.NewFault(404, api.CodeNodeNotFound,
			"no machine %q in fleet %q", nodeID, fleet.Name)
	}
	b.store.data.Nodes = kept

	return b.store.save()
}

// ListNodes returns the machines serving a fleet.
func (b *Backend) ListNodes(ctx context.Context, fleetName string) ([]api.Node, error) {
	b.store.mu.Lock()
	defer b.store.mu.Unlock()
	b.store.reloadLocked()

	caller, err := b.store.userForToken(b.token)
	if err != nil {
		return nil, err
	}
	if err := b.store.requireAdmin(caller); err != nil {
		return nil, err
	}

	fleet, ok := b.store.findFleet(fleetName)
	if !ok {
		return nil, api.NewFault(404, api.CodeFleetNotFound, "fleet %q does not exist", fleetName)
	}
	if _, ok := b.store.fleetAccess(fleet, caller); !ok {
		return nil, api.NewFault(403, api.CodeFleetForbidden,
			"you are not allowed to use fleet %q", fleet.Name)
	}

	nodes := []api.Node{}
	for _, node := range b.store.data.Nodes {
		if node.Fleet != fleet.ID {
			continue
		}
		nodes = append(nodes, *nodeView(node))
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Host < nodes[j].Host })
	return nodes, nil
}

// pickFleet decides which fleet a new box goes into.
//
// The fleet is **not** the client's to choose: the platform decides, and
// the client never sends one. What the platform picks is the **newest**
// fleet the account may use — the one that was set up most recently, which
// is the one an administrator had in mind when the account was given
// access.
//
// The fleets are kept in the order they were created, and Seq says so
// explicitly — a fleet an administrator added to the file by hand has no
// Seq, which makes it the oldest, as it should be: the platform did not
// create it.
func (s *Store) pickFleet(user User) (Fleet, error) {
	newest := Fleet{}
	found := false
	for _, fleet := range s.data.Fleets {
		if _, ok := s.fleetAccess(fleet, user); !ok {
			continue
		}
		if !found || fleet.Seq >= newest.Seq {
			newest = fleet
			found = true
		}
	}

	if !found {
		if user.Admin {
			return Fleet{}, api.NewFault(409, api.CodeNoFleet,
				"no fleet is available — create one with `tnt fleet create`")
		}
		// The account is not in any fleet. Saying "no fleet" would tell
		// it about a concept it is not supposed to know, so the platform
		// says the only thing that matters to the user: no permission.
		return Fleet{}, api.NewFault(403, api.CodeNoPermission,
			"you do not have permission to create boxes — ask an administrator for access")
	}

	return newest, nil
}

// pickNode picks the machine a new box runs on.
//
// A fleet is a **pool of machines**, and the machines are its members. A
// box goes on one of the ones that are connected — a machine that is not
// there cannot run anything — and the least busy one gets it, so a pool of
// two spreads the work instead of stacking everything on the first.
//
// The caller must hold the lock.
func (s *Store) pickNode(user User, fleet Fleet) (Node, error) {
	best := Node{}
	bestBoxes := 0
	found := false

	for _, node := range s.data.Nodes {
		if node.Fleet != fleet.ID || node.State != NodeStateReady {
			continue
		}
		boxes := s.boxesOnNode(node.ID)
		switch {
		case !found:
		case boxes < bestBoxes:
		case boxes == bestBoxes && node.Host < best.Host:
		default:
			continue
		}
		best = node
		bestBoxes = boxes
		found = true
	}

	if !found {
		if user.Admin {
			return Node{}, api.NewFault(409, api.CodeNoNode,
				"no machine is serving fleet %q — connect one with `tnt fleet connect`", fleet.Name)
		}
		// The account is not told about fleets, and the machine is part
		// of that layer, so the platform says the only thing that
		// matters to the user: no permission.
		return Node{}, api.NewFault(403, api.CodeNoPermission,
			"no machine is available to run the box — ask an administrator for access")
	}
	return best, nil
}

// boxesOnNode counts the boxes running on a machine.
//
// The caller must hold the lock.
func (s *Store) boxesOnNode(nodeID string) int {
	n := 0
	for _, box := range s.data.Boxes {
		if box.Node == nodeID {
			n++
		}
	}
	return n
}

// nodeByID looks a machine up by id.
//
// The caller must hold the lock.
func (s *Store) nodeByID(id string) (Node, bool) {
	for _, node := range s.data.Nodes {
		if node.ID == id {
			return node, true
		}
	}
	return Node{}, false
}

// boxView projects a box for the API.
//
// The fleet and the machine are administrative facts: an ordinary account
// is told neither.
func (s *Store) boxView(user User, box Box) api.Box {
	view := api.Box{
		ID:    box.ID,
		Name:  box.Name,
		State: box.State,
	}
	if !user.Admin {
		return view
	}
	if fleet, ok := s.fleetByID(box.Fleet); ok {
		view.Fleet = fleet.Name
	}
	if node, ok := s.nodeByID(box.Node); ok {
		view.Node = node.ID
		view.NodeHost = node.Host
	}
	return view
}

// fleetAccess says how the user may use the fleet.
//
// Membership and the public flag are the only grants. Every administrator
// may use every fleet as well — fleets have no owner, and an administrator
// who could manage a fleet but not put a box in it would be a strange
// thing — but that is reported last, so a listing still says "member" or
// "public" when that is the more specific reason.
func (s *Store) fleetAccess(fleet Fleet, user User) (string, bool) {
	if containsID(fleet.Members, user.ID) {
		return api.AccessMember, true
	}
	if fleet.Public {
		return api.AccessPublic, true
	}
	if user.Admin {
		return api.AccessAdmin, true
	}
	return "", false
}

// containsID reports whether the list holds the id.
func containsID(list []string, id string) bool {
	for _, item := range list {
		if item == id {
			return true
		}
	}
	return false
}

// findFleet looks a fleet up by name or by id.
func (s *Store) findFleet(name string) (Fleet, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Fleet{}, false
	}
	for _, fleet := range s.data.Fleets {
		if fleet.Name == name || fleet.ID == name {
			return fleet, true
		}
	}
	return Fleet{}, false
}

// fleetByID looks a fleet up by id.
func (s *Store) fleetByID(id string) (Fleet, bool) {
	if id == "" {
		return Fleet{}, false
	}
	for _, fleet := range s.data.Fleets {
		if fleet.ID == id {
			return fleet, true
		}
	}
	return Fleet{}, false
}

// countBoxes returns how many boxes live in the fleet.
func (s *Store) countBoxes(fleetID string) int {
	n := 0
	for _, box := range s.data.Boxes {
		if box.Fleet == fleetID {
			n++
		}
	}
	return n
}

// fleetView projects a fleet for the API.
func (s *Store) fleetView(fleet Fleet, user User) (*api.Fleet, bool) {
	access, ok := s.fleetAccess(fleet, user)
	if !ok {
		return nil, false
	}

	view := &api.Fleet{
		ID:        fleet.ID,
		Name:      fleet.Name,
		Access:    access,
		Public:    fleet.Public,
		Members:   len(fleet.Members),
		Boxes:     s.countBoxes(fleet.ID),
		Nodes:     s.countNodes(fleet.ID),
		CreatedAt: fleet.CreatedAt,
	}
	return view, true
}

// countNodes returns how many machines serve the fleet.
func (s *Store) countNodes(fleetID string) int {
	n := 0
	for _, node := range s.data.Nodes {
		if node.Fleet == fleetID {
			n++
		}
	}
	return n
}

// userByID looks an account up by id.
func (s *Store) userByID(id string) (User, bool) {
	for _, u := range s.data.Users {
		if u.ID == id {
			return u, true
		}
	}
	return User{}, false
}

// nodeView projects a node for the API.
func nodeView(node Node) *api.Node {
	return &api.Node{
		ID:       node.ID,
		Fleet:    node.Fleet,
		Host:     node.Host,
		State:    node.State,
		LastSeen: node.LastSeen,
	}
}

// ErrNotFound is returned when something does not exist.
var ErrNotFound = fmt.Errorf("not found")
