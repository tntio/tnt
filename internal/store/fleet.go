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

	// IdleMinutes is how long a box of this fleet may sit with nobody
	// connected to it before the machine puts it to sleep.
	//
	// A sleeping box is stopped, not gone: its files stay, and the next
	// connection starts it again. Zero means the boxes of this fleet
	// never sleep — they run until they are deleted.
	IdleMinutes int `json:"idle_minutes"`
	// CPUs is how many CPUs each box of this fleet gets. Zero leaves it
	// to the container runtime.
	CPUs int `json:"cpus"`
	// MemoryMiB is how much memory each box of this fleet gets, in
	// MiB. Zero leaves it to the container runtime.
	MemoryMiB int `json:"memory_mib"`
	// OversubscriptionRatio is how full a machine of this fleet may get.
	//
	// It is a factor: 1.0 means a machine is full when the boxes on it
	// ask for everything it has, and 2.0 means it may be asked for twice
	// as much. Zero means the default — 1.0, no oversubscription.
	//
	// The ratio is the line between "there is room" and "this machine
	// is full": a box is only put on a machine that is still under it.
	OversubscriptionRatio float64 `json:"oversubscription_ratio"`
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
	// DisconnectedAt is when the node's connection went away.
	//
	// It is empty while the node is connected. The platform waits a
	// while before it takes the node's boxes away — a machine that is
	// restarting comes back, and its boxes should not have moved — and
	// this is when the wait started.
	DisconnectedAt string `json:"disconnected_at,omitempty"`
	// CPUs is how many CPUs the machine said it has. Zero means it has
	// not said, and the platform measures it as if it had the default.
	CPUs int `json:"cpus"`
	// MemoryMiB is how much memory the machine said it has, in MiB.
	// Zero means it has not said.
	MemoryMiB int `json:"memory_mib"`
	// SharedFS says the machine keeps its fleet directory on a shared
	// filesystem — JuiceFS — where another machine of the same fleet
	// sees the same files.
	//
	// It is what lets a fleet have more than one machine: a box that
	// moves from one machine to the other keeps its files only when
	// the two share the directory they are in.
	SharedFS bool `json:"shared_fs"`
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

// The assumed size of things nobody has measured.
//
// A machine that has not said how big it is is measured as if it were
// this big, and a box whose fleet has not said how big it is is sized
// like this. The numbers are the ones the fleet layer has always used;
// what matters is that they are the same everywhere, so a load means
// the same thing on every machine.
//
// The box is much smaller than the machine on purpose. The numbers are
// the platform's guess at what a box is worth — the runtime may give a
// box more than that, and an operator who wants the boxes to be bigger
// says so on the fleet, or lets the machines be asked for more than they
// have with the fleet's oversubscription ratio. A guess that said "one
// box is the whole machine" would mean a machine could never hold two
// boxes, and the pool would be no pool at all.
const (
	// defaultNodeCPUs is the CPU count of a machine that has not said.
	defaultNodeCPUs = 4
	// defaultNodeMemoryMiB is the memory of a machine that has not said.
	defaultNodeMemoryMiB = 8192
	// defaultBoxCPUs is the CPU count of a box whose fleet has not said.
	defaultBoxCPUs = 1
	// defaultBoxMemoryMiB is the memory of a box whose fleet has not
	// said, in MiB.
	defaultBoxMemoryMiB = 1024
)

// The default oversubscription ratio.
//
// A machine is full when the boxes on it ask for everything it has: no
// oversubscription at all. A fleet that wants its machines asked for
// more says so.
const defaultOversubscriptionRatio = 1.0

// fleetRatio is how full a machine of the fleet may get.
//
// A ratio that is not a number — zero, or something an administrator
// typed wrongly — is no oversubscription: the platform does not guess.
func fleetRatio(fleet Fleet) float64 {
	if fleet.OversubscriptionRatio <= 0 {
		return defaultOversubscriptionRatio
	}
	return fleet.OversubscriptionRatio
}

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
func (s *Store) requireAdmin(project Project) error {
	if !project.Admin {
		return api.NewFault(403, api.CodeAdminRequired,
			"this command is for administrators only")
	}
	return nil
}

// CreateFleet creates a fleet owned by the current account.
func (b *Backend) CreateFleet(ctx context.Context, name string, settings api.FleetSettings) (*api.Fleet, error) {
	b.store.mu.Lock()
	defer b.store.mu.Unlock()
	b.store.reloadLocked()

	caller, err := b.store.projectByID(b.project)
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

	if settings.IdleMinutes < 0 {
		return nil, api.NewFault(400, "bad_request",
			"the idle time cannot be negative — it is a number of minutes")
	}
	if settings.CPUs < 0 {
		return nil, api.NewFault(400, "bad_request",
			"the CPUs of a box cannot be negative")
	}
	if settings.MemoryMiB < 0 {
		return nil, api.NewFault(400, "bad_request",
			"the memory of a box cannot be negative")
	}
	if settings.OversubscriptionRatio < 0 {
		return nil, api.NewFault(400, "bad_request",
			"the oversubscription ratio cannot be negative — it is a factor")
	}

	fleet := Fleet{
		ID:                    id,
		Name:                  name,
		Public:                false,
		Members:               []string{},
		Seq:                   seq + 1,
		IdleMinutes:           settings.IdleMinutes,
		CPUs:                  settings.CPUs,
		MemoryMiB:             settings.MemoryMiB,
		OversubscriptionRatio: settings.OversubscriptionRatio,
		CreatedAt:             time.Now().UTC().Format(time.RFC3339),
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

	caller, err := b.store.projectByID(b.project)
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

	caller, err := b.store.projectByID(b.project)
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

	caller, err := b.store.projectByID(b.project)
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

	caller, err := b.store.projectByID(b.project)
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

	caller, err := b.store.projectByID(b.project)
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
		if p, found := b.store.findProject(id); found {
			member.Name = p.Name
		}
		members = append(members, member)
	}
	sort.Slice(members, func(i, j int) bool {
		if members[i].Name == members[j].Name {
			return members[i].ID < members[j].ID
		}
		return members[i].Name < members[j].Name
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

	caller, err := b.store.projectByID(b.project)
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

	caller, err := b.store.projectByID(b.project)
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
// An empty name is the caller. Anything else must be a project id: an id
// is the project's identity, and a name can be used by more than one
// project.
func (s *Store) memberFor(caller Project, id string) (Project, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return caller, nil
	}
	if p, ok := s.findProject(id); ok {
		return p, nil
	}
	return Project{}, api.NewFault(404, api.CodeProjectNotFound,
		"no project %q — members are named by project id", id)
}

// RegisterNode registers this machine as a node of a fleet.
//
// Registering again is how a node checks in: the same host on the same
// fleet keeps its identity and gets a fresh last-seen time.
func (b *Backend) RegisterNode(ctx context.Context, fleetName, host string, sharedFS bool) (*api.Node, error) {
	b.store.mu.Lock()
	defer b.store.mu.Unlock()
	b.store.reloadLocked()

	caller, err := b.store.projectByID(b.project)
	if err != nil {
		return nil, err
	}

	node, err := b.store.registerNodeLocked(caller, fleetName, host, 0, 0, sharedFS)
	if err != nil {
		return nil, err
	}
	return nodeView(node), nil
}

// RegisterNodeFor registers a machine as a node of a fleet on behalf of a
// project.
//
// The project id is all the node channel has: it learns who is calling
// from the signed hello, and the hello carries nothing but the project.
func (s *Store) RegisterNodeFor(projectID, fleetName, host string, cpus, memoryMiB int, sharedFS bool) (Node, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	project, ok := s.findProject(projectID)
	if !ok {
		return Node{}, api.NewFault(401, api.CodeUnknownProject, "the project is unknown")
	}
	return s.registerNodeLocked(project, fleetName, host, cpus, memoryMiB, sharedFS)
}

// registerNodeLocked does the work of registering a node.
//
// The caller holds the lock.
func (s *Store) registerNodeLocked(project Project, fleetName, host string, cpus, memoryMiB int, sharedFS bool) (Node, error) {
	if err := s.requireAdmin(project); err != nil {
		return Node{}, err
	}

	fleet, ok := s.findFleet(fleetName)
	if !ok {
		return Node{}, api.NewFault(404, api.CodeFleetNotFound, "fleet %q does not exist", fleetName)
	}
	if _, ok := s.fleetAccess(fleet, project); !ok {
		return Node{}, api.NewFault(403, api.CodeFleetForbidden,
			"you are not allowed to use fleet %q", fleet.Name)
	}

	host = strings.TrimSpace(host)
	if host == "" {
		return Node{}, api.NewFault(400, "bad_request", "the node host is required")
	}

	// The fleet's rule about machines: one machine, unless every
	// machine keeps its fleet directory on a shared filesystem.
	if err := s.checkFleetMachines(fleet, host, sharedFS); err != nil {
		return Node{}, err
	}

	now := time.Now().UTC().Format(time.RFC3339)
	for i, node := range s.data.Nodes {
		if node.Fleet != fleet.ID || node.Host != host {
			continue
		}
		s.data.Nodes[i].LastSeen = now
		s.data.Nodes[i].State = NodeStateReady
		// The machine is here again: the wait for it is over.
		s.data.Nodes[i].DisconnectedAt = ""
		// The machine says where it keeps its boxes: it knows, and
		// the platform does not.
		s.data.Nodes[i].SharedFS = sharedFS
		// The machine says how big it is, so the platform can tell
		// how loaded it is. A machine that says nothing is measured
		// as if it were the default size.
		if cpus > 0 {
			s.data.Nodes[i].CPUs = cpus
		}
		if memoryMiB > 0 {
			s.data.Nodes[i].MemoryMiB = memoryMiB
		}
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
		ID:        id,
		Fleet:     fleet.ID,
		Host:      host,
		State:     NodeStateReady,
		LastSeen:  now,
		CPUs:      cpus,
		MemoryMiB: memoryMiB,
		SharedFS:  sharedFS,
	}
	s.data.Nodes = append(s.data.Nodes, node)

	if err := s.save(); err != nil {
		return Node{}, err
	}
	return node, nil
}

// checkFleetMachines says whether another machine may join the fleet.
//
// A fleet's boxes live in the machine's fleet directory: the rootfs
// template, and one directory per box with the box's own files in it.
// Two machines that keep their directories on their own disks cannot
// hand a box over — the box would come back on the other machine
// without its files, because the new machine copies the template
// again.
//
// So a fleet has one machine, unless every machine keeps its fleet
// directory on a shared filesystem — JuiceFS — where the files are the
// same wherever the box goes.
//
// The machine that is joining is not counted against itself: a machine
// that comes back is the machine that was there.
//
// The caller must hold the lock.
func (s *Store) checkFleetMachines(fleet Fleet, host string, sharedFS bool) error {
	others := []Node{}
	for _, node := range s.data.Nodes {
		if node.Fleet != fleet.ID || node.Host == host {
			continue
		}
		others = append(others, node)
	}
	if len(others) == 0 {
		return nil
	}

	if !sharedFS {
		return api.NewFault(409, api.CodeFleetMachineConflict,
			"the fleet %q already has a machine, and this machine's fleet directory is not on JuiceFS — a box cannot be handed over between machines, so every machine of a fleet has to keep its fleet directory on JuiceFS",
			fleet.Name)
	}
	for _, node := range others {
		if !node.SharedFS {
			return api.NewFault(409, api.CodeFleetMachineConflict,
				"the fleet %q has a machine whose fleet directory is not on JuiceFS — a box cannot be handed over between machines, so every machine of a fleet has to keep its fleet directory on JuiceFS",
				fleet.Name)
		}
	}
	return nil
}

// MarkNodeLost records that a node's connection is gone.
//
// The node is not deleted: it keeps its identity, so the next connection is
// the same node again. Only its state changes — from ready to lost — and
// the moment it went is written down: the platform waits a while before
// it takes the machine's boxes away, and this is when the wait started.
func (s *Store) MarkNodeLost(fleetName, host string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	fleet, ok := s.findFleet(fleetName)
	if !ok {
		return nil
	}
	host = strings.TrimSpace(host)
	now := time.Now().UTC().Format(time.RFC3339)
	for i, node := range s.data.Nodes {
		if node.Fleet != fleet.ID || node.Host != host {
			continue
		}
		if s.data.Nodes[i].State == NodeStateLost {
			return nil
		}
		s.data.Nodes[i].State = NodeStateLost
		s.data.Nodes[i].LastSeen = now
		s.data.Nodes[i].DisconnectedAt = now
		return s.save()
	}
	return nil
}

// AllNodes returns every machine the platform knows about.
//
// The reconciler looks at them all: a machine that has been gone for a
// while has to have its boxes taken away.
func (s *Store) AllNodes() []Node {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	nodes := make([]Node, 0, len(s.data.Nodes))
	nodes = append(nodes, s.data.Nodes...)
	return nodes
}

// BoxesOnNode returns the boxes a machine carries.
//
// It is the platform's picture of the machine, and the machine's own
// report of what it has running is checked against it.
func (s *Store) BoxesOnNode(nodeID string) []Box {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	boxes := []Box{}
	for _, box := range s.data.Boxes {
		if box.Node == nodeID {
			boxes = append(boxes, box)
		}
	}
	return boxes
}

// ReclaimBox takes a box back from a machine.
//
// The box is not running any more — the machine does not have it, or the
// machine is gone — so it is put to sleep and left without a machine.
// Its files stay where they are, and the next connection to the box puts
// it on a machine again.
func (s *Store) ReclaimBox(boxID, message string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	idx := s.boxIndex(boxID)
	if idx < 0 {
		return nil
	}
	box := &s.data.Boxes[idx]
	if box.Node == "" {
		return nil
	}
	box.State = api.BoxStateSuspend
	box.Node = ""
	box.Release = ""
	if message == "" {
		message = "the machine does not have the box any more"
	}
	addEvent(box, api.BoxStateSuspend, message)
	return s.save()
}

// ReclaimNodeBoxes takes back the boxes of a machine that is gone.
//
// The machine is not there, so the boxes it was running are not running
// either: they are put to sleep and left without a machine. The boxes
// that were already asleep keep their machine — the machine may come
// back, and the box's files are there.
//
// The boxes that were taken back are returned, so the caller can say what
// happened.
func (s *Store) ReclaimNodeBoxes(nodeID string) ([]Box, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	taken := []Box{}
	for i := range s.data.Boxes {
		box := &s.data.Boxes[i]
		if box.Node != nodeID {
			continue
		}
		if box.State != api.BoxStateRunning {
			// The box is already asleep. It keeps its machine.
			continue
		}
		box.State = api.BoxStateSuspend
		box.Node = ""
		box.Release = ""
		addEvent(box, api.BoxStateSuspend,
			"the machine is gone — the box fell asleep")
		taken = append(taken, *box)
	}
	if len(taken) == 0 {
		return taken, nil
	}
	if err := s.save(); err != nil {
		return nil, err
	}
	return taken, nil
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

	caller, err := b.store.projectByID(b.project)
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

	caller, err := b.store.projectByID(b.project)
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
func (s *Store) pickFleet(project Project) (Fleet, error) {
	newest := Fleet{}
	found := false
	for _, fleet := range s.data.Fleets {
		if _, ok := s.fleetAccess(fleet, project); !ok {
			continue
		}
		if !found || fleet.Seq >= newest.Seq {
			newest = fleet
			found = true
		}
	}

	if !found {
		if project.Admin {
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
// One rule narrows it down further: **room.** A machine that is already
// full is not asked to take another box. The fleet says how full a
// machine may get, and the line is the fleet's oversubscription ratio.
//
// When every machine of the fleet is full there is no machine to pick:
// the box waits for capacity, and that is not an error — the platform
// puts it on a machine as soon as one has room.
//
// The caller must hold the lock.
func (s *Store) pickNode(project Project, fleet Fleet) (Node, bool, error) {
	nodes := s.readyNodes(fleet)

	// Only a machine that is connected can take a new box: a box on a
	// machine that is not there is a box that does not run.
	if len(nodes) == 0 {
		if project.Admin {
			return Node{}, false, api.NewFault(409, api.CodeNoNode,
				"no machine is serving fleet %q — connect one with `tnt fleet connect`", fleet.Name)
		}
		// The account is not told about fleets, and the machine is part
		// of that layer, so the platform says the only thing that
		// matters to the user: no permission.
		return Node{}, false, api.NewFault(403, api.CodeNoPermission,
			"no machine is available to run the box — ask an administrator for access")
	}

	free := s.withRoom(nodes, fleet)
	if len(free) == 0 {
		// Every machine is full. The box waits.
		return Node{}, false, nil
	}

	return free[0], true, nil
}

// readyNodes returns the fleet's machines that are connected.
//
// The caller must hold the lock.
func (s *Store) readyNodes(fleet Fleet) []Node {
	nodes := []Node{}
	for _, node := range s.nodesOfFleet(fleet) {
		if node.State != NodeStateReady {
			continue
		}
		nodes = append(nodes, node)
	}
	return nodes
}

// withRoom keeps the machines that still have room for another box.
//
// The order is kept: the caller picks the first one it wants, and the
// first one is the least loaded.
//
// The caller must hold the lock.
func (s *Store) withRoom(nodes []Node, fleet Fleet) []Node {
	free := make([]Node, 0, len(nodes))
	for _, node := range nodes {
		if s.nodeAccepts(node, fleet) {
			free = append(free, node)
		}
	}
	return free
}

// nodeAccepts says whether a machine still has room for another box.
//
// The fleet says how full a machine may get, and the ratio is the line:
// a machine whose load has reached it is full. The load is measured
// against the machine's own size, so a machine that has not said how
// big it is is measured against the default.
//
// The caller must hold the lock.
func (s *Store) nodeAccepts(node Node, fleet Fleet) bool {
	return s.nodeLoad(node, fleet) < fleetRatio(fleet)
}

// nodesOfFleet returns the fleet's machines, ordered by load.
//
// The order is the placement order: the least loaded machine first, and
// a machine that is connected before one that is not.
//
// The caller must hold the lock.
func (s *Store) nodesOfFleet(fleet Fleet) []Node {
	nodes := []Node{}
	for _, node := range s.data.Nodes {
		if node.Fleet != fleet.ID {
			continue
		}
		nodes = append(nodes, node)
	}

	sort.SliceStable(nodes, func(i, j int) bool {
		left, right := s.nodeLoad(nodes[i], fleet), s.nodeLoad(nodes[j], fleet)
		if left != right {
			return left < right
		}
		leftReady := nodes[i].State == NodeStateReady
		rightReady := nodes[j].State == NodeStateReady
		if leftReady != rightReady {
			return leftReady
		}
		return nodes[i].Host < nodes[j].Host
	})
	return nodes
}

// nodeLoad is how loaded a machine is, as a fraction of what it can do.
//
// It is the larger of the two: the CPUs the boxes ask for against the
// CPUs the machine has, and the memory against the memory. A machine
// that is out of memory is as full as one that is out of CPU.
//
// Every box of a fleet is the same size, so the boxes on the machine are
// counted and multiplied by that size.
//
// The caller must hold the lock.
func (s *Store) nodeLoad(node Node, fleet Fleet) float64 {
	return nodeLoad(s.boxesOnNode(node.ID), node.CPUs, node.MemoryMiB, fleet.CPUs, fleet.MemoryMiB)
}

// nodeLoad is how loaded a machine is, as a fraction of what it can do.
//
// Zeroes mean "nobody said": a machine that has not reported its size
// is measured against the default, and a box whose fleet has not said
// how big it is is sized like the default box.
func nodeLoad(boxes, nodeCPUs, nodeMemoryMiB, boxCPUs, boxMemoryMiB int) float64 {
	if nodeCPUs <= 0 {
		nodeCPUs = defaultNodeCPUs
	}
	if nodeMemoryMiB <= 0 {
		nodeMemoryMiB = defaultNodeMemoryMiB
	}
	if boxCPUs <= 0 {
		boxCPUs = defaultBoxCPUs
	}
	if boxMemoryMiB <= 0 {
		boxMemoryMiB = defaultBoxMemoryMiB
	}
	if boxes <= 0 {
		return 0
	}

	cpu := float64(boxes*boxCPUs) / float64(nodeCPUs)
	memory := float64(boxes*boxMemoryMiB) / float64(nodeMemoryMiB)
	if memory > cpu {
		return memory
	}
	return cpu
}

// placeBox picks the machine a box that is not running should run on.
//
// It is the wake-up path: the machine that carried the box is gone, so
// the box is put on the fleet's least loaded machine that still has
// room.
//
// A machine that is not connected is not picked at all. The platform
// does not wait for a machine to come back — the box waits for capacity
// instead, and the client is told at once.
//
// The caller must hold the lock.
func (s *Store) placeBox(fleet Fleet) (Node, bool) {
	// A box never crosses a fleet: the machine it goes to is a
	// machine of the fleet the box was placed in, and of no other.
	free := s.withRoom(s.readyNodes(fleet), fleet)
	if len(free) == 0 {
		return Node{}, false
	}
	return free[0], true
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

// maxBoxEvents is how many events a box keeps.
//
// The state says where the box is; the events say how it got there. Ten
// is enough to see what happened, and enough not to let the state file
// grow without end.
const maxBoxEvents = 10

// PlaceBox puts a box on a machine of its fleet.
//
// It is the wake-up path. The machine that carried the box is kept when
// it is connected; when it is not, the box goes to the fleet's least
// loaded machine — the one with the most room left.
//
// When no machine has room the box **waits**: it is left without a
// machine, in the waiting_capacity state, and the caller is told so.
// Nobody waits with the platform — the client is told at once, and the
// box goes on a machine as soon as one has room.
//
// The box and the machine are returned: the box because its machine may
// have changed, the machine because the caller has to talk to it.
func (s *Store) PlaceBox(boxID string) (Box, Node, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	idx := s.boxIndex(boxID)
	if idx < 0 {
		return Box{}, Node{}, api.NewFault(404, api.CodeBoxNotFound, "box %q does not exist", boxID)
	}
	box := &s.data.Boxes[idx]

	fleet, ok := s.fleetByID(box.Fleet)
	if !ok {
		return Box{}, Node{}, api.NewFault(404, api.CodeFleetNotFound,
			"the fleet of the box %q does not exist", box.Name)
	}

	// The machine that already carries the box keeps it: the box's
	// files are on that machine, and a box that comes back somewhere
	// else comes back without them.
	if node, ok := s.nodeByID(box.Node); ok && node.State == NodeStateReady {
		return *box, node, nil
	}

	// The machine is one of the fleet's own: a box never crosses a
	// fleet, and the fleet is what says where a box may run.
	node, ok := s.placeBoxOn(box, fleet)
	if !ok {
		// There is nowhere for the box to go: it waits for a machine
		// with room, and the caller is told at once.
		s.waitForCapacity(box)
		if err := s.save(); err != nil {
			return Box{}, Node{}, err
		}
		return *box, Node{}, api.NewFault(409, api.CodeWaitingCapacity,
			"the box %q is waiting for a machine with room — every machine of fleet %q is full or gone",
			box.Name, fleet.Name)
	}

	if err := s.save(); err != nil {
		return Box{}, Node{}, err
	}
	return *box, node, nil
}

// placeBoxOn puts a box on a machine of its fleet.
//
// The box is changed in place: the machine it is on, the note that the
// machine it left still has to let it go, the state and the history.
//
// The machine is returned when there was one to put it on.
//
// The caller holds the lock.
func (s *Store) placeBoxOn(box *Box, fleet Fleet) (Node, bool) {
	previous := box.Node

	node, ok := s.placeBox(fleet)
	if !ok {
		return Node{}, false
	}

	box.Node = node.ID
	box.Release = ""
	if previous != "" && previous != node.ID {
		// The machine that carried the box before still has the
		// box's container. It has to let the box go, or two
		// machines would write to one box's files.
		box.Release = previous
	}
	if previous != node.ID {
		// The box is on a machine now, and the machine it moved to is
		// starting it right now — so it is not asleep, and it is not
		// an error either. The machine says which it is when it is
		// done.
		box.State = api.BoxStateRunning
		if previous == "" {
			// It had no machine at all: it was waiting for one.
			addEvent(box, api.EventMoved,
				fmt.Sprintf("the box is on the machine %s now", node.Host))
		} else {
			addEvent(box, api.EventMoved,
				fmt.Sprintf("the box moved to the machine %s", node.Host))
		}
	}
	return node, true
}

// waitForCapacity puts a box in the waiting state.
//
// The box has no machine to run on: every machine of the fleet is full,
// or none of them is there. It waits — the platform puts it on a
// machine as soon as one has room — and the client is told at once.
//
// The caller holds the lock.
func (s *Store) waitForCapacity(box *Box) {
	box.Node = ""
	box.Release = ""
	if box.State == api.BoxStateWaitingCapacity {
		return
	}
	box.State = api.BoxStateWaitingCapacity
	addEvent(box, api.BoxStateWaitingCapacity,
		"the box is waiting for a machine with room")
}

// PromoteWaitingBox puts a box that was waiting for capacity on a
// machine.
//
// It is what the platform does when a machine has room again. The box
// and the machine are returned when there was room; the third answer is
// false when there is still no room anywhere, and the box keeps waiting.
//
// The caller holds the lock.
func (s *Store) PromoteWaitingBox(boxID string) (Box, Node, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	idx := s.boxIndex(boxID)
	if idx < 0 {
		return Box{}, Node{}, false, api.NewFault(404, api.CodeBoxNotFound, "box %q does not exist", boxID)
	}
	box := &s.data.Boxes[idx]

	fleet, ok := s.fleetByID(box.Fleet)
	if !ok {
		return Box{}, Node{}, false, api.NewFault(404, api.CodeFleetNotFound,
			"the fleet of the box %q does not exist", box.Name)
	}

	node, ok := s.placeBoxOn(box, fleet)
	if !ok {
		return *box, Node{}, false, nil
	}
	if err := s.save(); err != nil {
		return Box{}, Node{}, false, err
	}
	return *box, node, true, nil
}

// WaitForCapacity puts a box back in the waiting state.
//
// It is what happens when a machine that was to carry the box does not
// take it after all: the box has no machine again, so it waits, and the
// reconciler tries somewhere else.
func (s *Store) WaitForCapacity(boxID, message string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	idx := s.boxIndex(boxID)
	if idx < 0 {
		return nil
	}
	box := &s.data.Boxes[idx]
	box.Node = ""
	box.Release = ""
	if box.State == api.BoxStateWaitingCapacity {
		return nil
	}
	box.State = api.BoxStateWaitingCapacity
	if message == "" {
		message = "the box is waiting for a machine with room"
	}
	addEvent(box, api.BoxStateWaitingCapacity, message)
	return s.save()
}

// WaitingBoxes returns the boxes that are waiting for a machine.//
// They are the boxes the platform could not place: every machine of
// their fleet is full, or none of them is there.
func (s *Store) WaitingBoxes() []Box {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	boxes := []Box{}
	for _, box := range s.data.Boxes {
		if box.State == api.BoxStateWaitingCapacity {
			boxes = append(boxes, box)
		}
	}
	return boxes
}

// boxIndex returns where the box is in the store, or -1.
//
// The caller holds the lock.
func (s *Store) boxIndex(id string) int {
	for i := range s.data.Boxes {
		if s.data.Boxes[i].ID == id {
			return i
		}
	}
	return -1
}

// BoxesToRelease returns the boxes a machine still has to let go.
//
// A box that moved to another machine of the fleet leaves a container
// behind: the machine that carried it has to stop it, or two machines
// would write to one box's files.
//
// The answer is kept until the machine has done it: a machine that was
// not there when the box moved is told when it comes back.
func (s *Store) BoxesToRelease(nodeID string) []Box {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	boxes := []Box{}
	for _, box := range s.data.Boxes {
		if box.Release == nodeID {
			boxes = append(boxes, box)
		}
	}
	return boxes
}

// ClearRelease says the machine has let the box go.
func (s *Store) ClearRelease(boxID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	for i := range s.data.Boxes {
		if s.data.Boxes[i].ID != boxID {
			continue
		}
		if s.data.Boxes[i].Release == "" {
			return nil
		}
		s.data.Boxes[i].Release = ""
		return s.save()
	}
	return nil
}

// ReportState records what a machine says about a box.
//
// The states a box is in live in the api package: they are what the
// platform says out loud — running, suspend or error.
//
// The machine that carries the box is the one that knows: it is the one
// running it, and the one that puts it to sleep. A machine that does not
// carry the box any more — the box has moved to another machine — is
// ignored: what it says is about a box that is not there any more.
func (s *Store) ReportState(nodeID, boxID, state, message string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	// The box belongs to another machine now. What this one says about
	// it is about the past.
	if nodeID != "" && !s.carriesBoxLocked(nodeID, boxID) {
		return nil
	}

	return s.setBoxStateLocked(boxID, state, message)
}

// setBoxStateLocked records the state of a box and the event that goes
// with it.
//
// The caller holds the lock.
func (s *Store) setBoxStateLocked(boxID, state, message string) error {
	state = strings.TrimSpace(state)
	if state == "" {
		return nil
	}
	switch state {
	case api.BoxStateRunning, api.BoxStateSuspend, api.BoxStateError, api.BoxStateWaitingCapacity:
	default:
		return fmt.Errorf("the state %q is not a state of a box", state)
	}
	message = strings.TrimSpace(message)

	for i := range s.data.Boxes {
		box := &s.data.Boxes[i]
		if box.ID != boxID {
			continue
		}

		if box.State == state {
			// The state did not change. A new reason is still worth
			// writing down — the box failed a second time and this
			// time it said something else — but the same words again
			// are not news.
			if message == "" {
				return nil
			}
			if len(box.Events) > 0 && box.Events[len(box.Events)-1].Message == message {
				return nil
			}
			addEvent(box, state, message)
			return s.save()
		}

		box.State = state
		addEvent(box, state, message)
		return s.save()
	}
	return nil
}

// carriesBoxLocked says whether a machine carries a box.
//
// The caller holds the lock.
func (s *Store) carriesBoxLocked(nodeID, boxID string) bool {
	for _, box := range s.data.Boxes {
		if box.ID == boxID {
			return box.Node == nodeID
		}
	}
	return false
}

// RecordEvent writes one thing that happened to a box.
//
// It does not change the state: the machine is the one that says where a
// box is. The platform writes a line of its own when a client could not
// be served at all.
//
// The same state, said again, is not news: a client that keeps failing
// for the same reason does not fill the box's history with the same line.
// A thing that happens again and again — a client asking for the box —
// is news every time.
func (s *Store) RecordEvent(boxID, kind, message string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	kind = strings.TrimSpace(kind)
	message = strings.TrimSpace(message)
	if boxID == "" || kind == "" || message == "" {
		return nil
	}

	for i := range s.data.Boxes {
		box := &s.data.Boxes[i]
		if box.ID != boxID {
			continue
		}
		if isStateKind(kind) && len(box.Events) > 0 {
			last := box.Events[len(box.Events)-1]
			if last.Kind == kind && last.Message == message {
				return nil
			}
		}
		addEvent(box, kind, message)
		return s.save()
	}
	return nil
}

// isStateKind says whether a kind is one of the states a box is in.
//
// The states are what the machine says, and the machine may say the same
// thing twice: that is not news. The other kinds are things that happened
// to the box, and they are news every time they happen.
func isStateKind(kind string) bool {
	switch kind {
	case api.BoxStateRunning, api.BoxStateSuspend, api.BoxStateError, api.BoxStateWaitingCapacity:
		return true
	}
	return false
}

// BoxEvents returns what happened to a box, the newest first.
//
// The limit says how many are wanted. Zero means all of them.
func (s *Store) BoxEvents(boxID string, limit int) []api.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	for _, box := range s.data.Boxes {
		if box.ID != boxID {
			continue
		}
		events := make([]api.Event, 0, len(box.Events))
		for i := len(box.Events) - 1; i >= 0; i-- {
			events = append(events, box.Events[i])
		}
		if limit > 0 && len(events) > limit {
			events = events[:limit]
		}
		return events
	}
	return []api.Event{}
}

// addEvent writes one thing that happened to a box.
//
// Only the last few are kept: the state file is read by people, and a
// box that has been up and down a hundred times does not need a hundred
// lines of history.
func addEvent(box *Box, kind, message string) {
	box.Events = append(box.Events, api.Event{
		At:      time.Now().UTC().Format(time.RFC3339),
		Kind:    kind,
		Message: message,
	})
	if len(box.Events) > maxBoxEvents {
		box.Events = box.Events[len(box.Events)-maxBoxEvents:]
	}
}

// FleetByID returns a fleet by its id.
//
// The node channel needs it: the fleet says how big its boxes are and
// how long they may sleep, and the machine is told.
func (s *Store) FleetByID(id string) (Fleet, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()
	return s.fleetByID(id)
}

// boxView projects a box for the API.
//
// The fleet and the machine are administrative facts: an ordinary account
// is told neither.
func (s *Store) boxView(project Project, box Box) api.Box {
	view := api.Box{
		ID:    box.ID,
		Name:  box.Name,
		State: box.State,
	}
	if !project.Admin {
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
func (s *Store) fleetAccess(fleet Fleet, project Project) (string, bool) {
	if containsID(fleet.Members, project.ID) {
		return api.AccessMember, true
	}
	if fleet.Public {
		return api.AccessPublic, true
	}
	if project.Admin {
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
func (s *Store) fleetView(fleet Fleet, project Project) (*api.Fleet, bool) {
	access, ok := s.fleetAccess(fleet, project)
	if !ok {
		return nil, false
	}

	view := &api.Fleet{
		ID:                    fleet.ID,
		Name:                  fleet.Name,
		Access:                access,
		Public:                fleet.Public,
		Members:               len(fleet.Members),
		Boxes:                 s.countBoxes(fleet.ID),
		Nodes:                 s.countNodes(fleet.ID),
		CreatedAt:             fleet.CreatedAt,
		IdleMinutes:           fleet.IdleMinutes,
		CPUs:                  fleet.CPUs,
		MemoryMiB:             fleet.MemoryMiB,
		OversubscriptionRatio: fleetRatio(fleet),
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

// findProject looks a project up by id.
//
// This is the quiet lookup: it says no instead of making a fuss. The
// callers that have to report a missing project use projectByID.
func (s *Store) findProject(id string) (Project, bool) {
	for _, p := range s.data.Projects {
		if p.ID == id {
			return p, true
		}
	}
	return Project{}, false
}

// nodeView projects a node for the API.
func nodeView(node Node) *api.Node {
	return &api.Node{
		ID:       node.ID,
		Fleet:    node.Fleet,
		Host:     node.Host,
		State:    node.State,
		LastSeen: node.LastSeen,
		SharedFS: node.SharedFS,
	}
}

// ErrNotFound is returned when something does not exist.
var ErrNotFound = fmt.Errorf("not found")
