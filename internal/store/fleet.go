package store

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
)

// Fleet is a group of sandboxes.
type Fleet struct {
	ID                    string
	Name                  string
	Public                bool
	Members               []string
	CreatedAt             string
	IdleMinutes           int
	CPUs                  int
	MemoryMiB             int
	OversubscriptionRatio float64

	// Counts filled by the fleet queries, so a fleet view does not need
	// another round trip per fleet.
	boxCount  int
	nodeCount int
}

// Node is a machine that serves a fleet.
type Node struct {
	ID             string
	Fleet          string
	Host           string
	State          string
	LastSeen       string
	DisconnectedAt string
	CPUs           int
	MemoryMiB      int
	SharedFS       bool

	boxCount int
}

// Node states.
const (
	NodeStateReady = "ready"
	NodeStateLost  = "lost"
)

// The assumed size of things nobody has measured.
const (
	defaultNodeCPUs      = 4
	defaultNodeMemoryMiB = 8192
	defaultBoxCPUs       = 1
	defaultBoxMemoryMiB  = 1024
)

const defaultOversubscriptionRatio = 1.0

// maxBoxEvents is how many events a box keeps.
const maxBoxEvents = 10

func fleetRatio(fleet Fleet) float64 {
	if fleet.OversubscriptionRatio <= 0 {
		return defaultOversubscriptionRatio
	}
	return fleet.OversubscriptionRatio
}

func requireSystem(project Project) error {
	if !project.System {
		return api.NewFault(403, api.CodeSystemRequired,
			"this command is for the system project only")
	}
	return nil
}

// CreateFleet creates a fleet owned by the current account.
func (b *Backend) CreateFleet(ctx context.Context, name string, settings api.FleetSettings) (*api.Fleet, error) {
	if b.store.db == nil {
		return nil, errNoDatabase
	}
	tx, err := b.store.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("start the write: %w", err)
	}
	defer tx.Rollback()

	caller, err := requireProjectQ(ctx, tx, b.project)
	if err != nil {
		return nil, err
	}
	if err := requireSystem(caller); err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, api.NewFault(400, "bad_request", "the fleet name is required")
	}
	var existing int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM fleets WHERE name = ?`, name).Scan(&existing); err != nil {
		return nil, err
	}
	if existing > 0 {
		return nil, api.NewFault(409, api.CodeFleetExists, "fleet %q already exists", name)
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
	id, err := randomID("flt_", 6)
	if err != nil {
		return nil, err
	}
	fleet := Fleet{
		ID:                    id,
		Name:                  name,
		Public:                false,
		Members:               []string{},
		IdleMinutes:           settings.IdleMinutes,
		CPUs:                  settings.CPUs,
		MemoryMiB:             settings.MemoryMiB,
		OversubscriptionRatio: settings.OversubscriptionRatio,
		CreatedAt:             orderedStamp(time.Now()),
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO fleets (id, name, public, created_at, idle_minutes,
		                     cpus, memory_mib, oversubscription_ratio)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		fleet.ID, fleet.Name, boolInt(fleet.Public), fleet.CreatedAt,
		fleet.IdleMinutes, fleet.CPUs, fleet.MemoryMiB,
		fleet.OversubscriptionRatio); err != nil {
		if isDuplicateKey(err) {
			return nil, api.NewFault(409, api.CodeFleetExists, "fleet %q already exists", name)
		}
		return nil, fmt.Errorf("write the fleet %s: %w", fleet.ID, err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("write the fleet %s: %w", fleet.ID, err)
	}
	view, _ := fleetView(fleet, caller)
	return view, nil
}

// ListFleets returns the fleets the current account can see.
func (b *Backend) ListFleets(ctx context.Context) ([]api.Fleet, error) {
	if b.store.db == nil {
		return nil, errNoDatabase
	}
	caller, err := requireProjectQ(ctx, b.store.db, b.project)
	if err != nil {
		return nil, err
	}
	if err := requireSystem(caller); err != nil {
		return nil, err
	}
	all, err := listFleetsQ(ctx, b.store.db)
	if err != nil {
		return nil, err
	}
	fleets := []api.Fleet{}
	for _, fleet := range all {
		view, ok := fleetView(fleet, caller)
		if !ok {
			continue
		}
		fleets = append(fleets, *view)
	}
	sort.Slice(fleets, func(i, j int) bool { return fleets[i].Name < fleets[j].Name })
	return fleets, nil
}

// DeleteFleet deletes a fleet.
func (b *Backend) DeleteFleet(ctx context.Context, fleetID string) error {
	if b.store.db == nil {
		return errNoDatabase
	}
	tx, err := b.store.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("start the write: %w", err)
	}
	defer tx.Rollback()
	caller, err := requireProjectQ(ctx, tx, b.project)
	if err != nil {
		return err
	}
	if err := requireSystem(caller); err != nil {
		return err
	}
	fleet, err := getFleetQ(ctx, tx, fleetID)
	if err == sql.ErrNoRows {
		return api.NewFault(404, api.CodeFleetNotFound, "fleet %q does not exist", fleetID)
	}
	if err != nil {
		return err
	}
	if n := fleet.nodeCount; n > 0 {
		return api.NewFault(409, api.CodeFleetNotEmpty,
			"fleet %q still has %d machine(s) in it — disconnect them first", fleet.Name, n)
	}
	if n := fleet.boxCount; n > 0 {
		return api.NewFault(409, api.CodeFleetNotEmpty,
			"fleet %q still holds %d box(es) — delete them first", fleet.Name, n)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM fleets WHERE id = ?`, fleet.ID); err != nil {
		return fmt.Errorf("delete the fleet %s: %w", fleet.ID, err)
	}
	return tx.Commit()
}

func memberForQ(ctx context.Context, q queryer, caller Project, id string) (Project, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return caller, nil
	}
	p, err := getProjectQ(ctx, q, id)
	if err == sql.ErrNoRows {
		return Project{}, api.NewFault(404, api.CodeProjectNotFound,
			"no project %q — members are named by project id", id)
	}
	if err != nil {
		return Project{}, err
	}
	return p, nil
}

// AddMember puts an account on the fleet's member list.
func (b *Backend) AddMember(ctx context.Context, fleetID, account string) (*api.Fleet, error) {
	if b.store.db == nil {
		return nil, errNoDatabase
	}
	tx, err := b.store.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("start the write: %w", err)
	}
	defer tx.Rollback()
	caller, err := requireProjectQ(ctx, tx, b.project)
	if err != nil {
		return nil, err
	}
	if err := requireSystem(caller); err != nil {
		return nil, err
	}
	fleet, err := getFleetQ(ctx, tx, fleetID)
	if err == sql.ErrNoRows {
		return nil, api.NewFault(404, api.CodeFleetNotFound, "fleet %q does not exist", fleetID)
	}
	if err != nil {
		return nil, err
	}
	member, err := memberForQ(ctx, tx, caller, account)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT IGNORE INTO fleet_members (fleet_id, project_id) VALUES (?, ?)`,
		fleet.ID, member.ID); err != nil {
		return nil, fmt.Errorf("put the project %s into the fleet %s: %w", member.ID, fleet.ID, err)
	}
	members, err := loadFleetMembersQ(ctx, tx, fleet.ID)
	if err != nil {
		return nil, err
	}
	fleet.Members = members
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("put the project %s into the fleet %s: %w", member.ID, fleet.ID, err)
	}
	view, _ := fleetView(fleet, caller)
	return view, nil
}

// RemoveMember takes an account off the fleet's member list.
func (b *Backend) RemoveMember(ctx context.Context, fleetID, account string) error {
	if b.store.db == nil {
		return errNoDatabase
	}
	tx, err := b.store.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("start the write: %w", err)
	}
	defer tx.Rollback()
	caller, err := requireProjectQ(ctx, tx, b.project)
	if err != nil {
		return err
	}
	if err := requireSystem(caller); err != nil {
		return err
	}
	fleet, err := getFleetQ(ctx, tx, fleetID)
	if err == sql.ErrNoRows {
		return api.NewFault(404, api.CodeFleetNotFound, "fleet %q does not exist", fleetID)
	}
	if err != nil {
		return err
	}
	member, err := memberForQ(ctx, tx, caller, account)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx,
		`DELETE FROM fleet_members WHERE fleet_id = ? AND project_id = ?`,
		fleet.ID, member.ID)
	if err != nil {
		return fmt.Errorf("take the project %s out of the fleet %s: %w", member.ID, fleet.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return api.NewFault(404, api.CodeMemberNotFound,
			"account %q is not a member of fleet %q", member.ID, fleet.Name)
	}
	return tx.Commit()
}

// ListMembers returns the projects on the fleet's member list.
func (b *Backend) ListMembers(ctx context.Context, fleetID string) ([]api.Member, error) {
	if b.store.db == nil {
		return nil, errNoDatabase
	}
	caller, err := requireProjectQ(ctx, b.store.db, b.project)
	if err != nil {
		return nil, err
	}
	if err := requireSystem(caller); err != nil {
		return nil, err
	}
	if _, err := getFleetQ(ctx, b.store.db, fleetID); err == sql.ErrNoRows {
		return nil, api.NewFault(404, api.CodeFleetNotFound, "fleet %q does not exist", fleetID)
	} else if err != nil {
		return nil, err
	}
	rows, err := b.store.db.QueryContext(ctx,
		`SELECT fm.project_id, COALESCE(p.name, '')
		   FROM fleet_members fm
		   LEFT JOIN projects p ON p.id = fm.project_id
		  WHERE fm.fleet_id = ? ORDER BY COALESCE(p.name, ''), fm.project_id`, fleetID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	members := []api.Member{}
	for rows.Next() {
		var m api.Member
		if err := rows.Scan(&m.ID, &m.Name); err != nil {
			return nil, err
		}
		members = append(members, m)
	}
	return members, rows.Err()
}

// SetFleetPublic changes whether everybody may use the fleet.
func (b *Backend) SetFleetPublic(ctx context.Context, fleetID string, public bool) (*api.Fleet, error) {
	if b.store.db == nil {
		return nil, errNoDatabase
	}
	tx, err := b.store.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("start the write: %w", err)
	}
	defer tx.Rollback()
	caller, err := requireProjectQ(ctx, tx, b.project)
	if err != nil {
		return nil, err
	}
	if err := requireSystem(caller); err != nil {
		return nil, err
	}
	fleet, err := getFleetQ(ctx, tx, fleetID)
	if err == sql.ErrNoRows {
		return nil, api.NewFault(404, api.CodeFleetNotFound, "fleet %q does not exist", fleetID)
	}
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE fleets SET public = ? WHERE id = ?`, boolInt(public), fleet.ID); err != nil {
		return nil, fmt.Errorf("update the fleet %s: %w", fleet.ID, err)
	}
	fleet.Public = public
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("update the fleet %s: %w", fleet.ID, err)
	}
	view, _ := fleetView(fleet, caller)
	return view, nil
}

// GetFleet returns one fleet as the caller sees it.
func (b *Backend) GetFleet(ctx context.Context, fleetID string) (*api.Fleet, error) {
	if b.store.db == nil {
		return nil, errNoDatabase
	}
	caller, err := requireProjectQ(ctx, b.store.db, b.project)
	if err != nil {
		return nil, err
	}
	if err := requireSystem(caller); err != nil {
		return nil, err
	}
	fleet, err := getFleetQ(ctx, b.store.db, fleetID)
	if err == sql.ErrNoRows {
		return nil, api.NewFault(404, api.CodeFleetNotFound, "fleet %q does not exist", fleetID)
	}
	if err != nil {
		return nil, err
	}
	view, _ := fleetView(fleet, caller)
	return view, nil
}

// RegisterNode registers this machine as a node of a fleet.
func (b *Backend) RegisterNode(ctx context.Context, fleetID, host string, sharedFS bool) (*api.Node, error) {
	if b.store.db == nil {
		return nil, errNoDatabase
	}
	tx, err := b.store.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("start the write: %w", err)
	}
	defer tx.Rollback()
	caller, err := requireProjectQ(ctx, tx, b.project)
	if err != nil {
		return nil, err
	}
	fleet, err := getFleetQ(ctx, tx, fleetID)
	if err == sql.ErrNoRows {
		return nil, api.NewFault(404, api.CodeFleetNotFound, "fleet %q does not exist", fleetID)
	}
	if err != nil {
		return nil, err
	}
	node, err := registerNodeTx(ctx, tx, caller, fleet, host, 0, 0, sharedFS)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("write the machine %s: %w", node.ID, err)
	}
	return nodeView(node), nil
}

// RegisterNodeFor registers a machine as a node of a fleet on behalf of a
// project.
func (s *Store) RegisterNodeFor(projectID, fleetName, host string, cpus, memoryMiB int, sharedFS bool) (Node, error) {
	if s.db == nil {
		return Node{}, errNoDatabase
	}
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Node{}, fmt.Errorf("start the write: %w", err)
	}
	defer tx.Rollback()
	project, err := getProjectQ(ctx, tx, projectID)
	if err == sql.ErrNoRows {
		return Node{}, api.NewFault(401, api.CodeUnknownProject, "the project is unknown")
	}
	if err != nil {
		return Node{}, err
	}
	fleet, found, err := findFleetQ(ctx, tx, fleetName)
	if err != nil {
		return Node{}, err
	}
	if !found {
		return Node{}, api.NewFault(404, api.CodeFleetNotFound, "fleet %q does not exist", fleetName)
	}
	node, err := registerNodeTx(ctx, tx, project, fleet, host, cpus, memoryMiB, sharedFS)
	if err != nil {
		return Node{}, err
	}
	if err := tx.Commit(); err != nil {
		return Node{}, fmt.Errorf("write the machine %s: %w", node.ID, err)
	}
	return node, nil
}

func checkFleetMachinesQ(ctx context.Context, q queryer, fleet Fleet, host string, sharedFS bool) error {
	others, err := listNodesQ(ctx, q, "n.fleet_id = ? AND n.host <> ?", fleet.ID, host)
	if err != nil {
		return err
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

func registerNodeTx(ctx context.Context, tx *sql.Tx, project Project, fleet Fleet, host string, cpus, memoryMiB int, sharedFS bool) (Node, error) {
	if err := requireSystem(project); err != nil {
		return Node{}, err
	}
	host = strings.TrimSpace(host)
	if host == "" {
		return Node{}, api.NewFault(400, "bad_request", "the node host is required")
	}
	if err := checkFleetMachinesQ(ctx, tx, fleet, host, sharedFS); err != nil {
		return Node{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	var existingID string
	err := tx.QueryRowContext(ctx,
		`SELECT id FROM nodes WHERE fleet_id = ? AND host = ? FOR UPDATE`,
		fleet.ID, host).Scan(&existingID)
	if err != nil && err != sql.ErrNoRows {
		return Node{}, err
	}
	if err == nil {
		if _, err := tx.ExecContext(ctx,
			`UPDATE nodes SET last_seen = ?, state = ?, disconnected_at = NULL,
			        shared_fs = ?,
			        cpus = CASE WHEN ? > 0 THEN ? ELSE cpus END,
			        memory_mib = CASE WHEN ? > 0 THEN ? ELSE memory_mib END
			  WHERE id = ?`,
			now, NodeStateReady, boolInt(sharedFS),
			cpus, cpus, memoryMiB, memoryMiB, existingID); err != nil {
			return Node{}, fmt.Errorf("update the machine %s: %w", existingID, err)
		}
		node, err := getNodeQ(ctx, tx, existingID)
		if err != nil {
			return Node{}, err
		}
		return node, nil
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
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO nodes (id, fleet_id, host, state, last_seen, disconnected_at,
		                    cpus, memory_mib, shared_fs)
		 VALUES (?, ?, ?, ?, ?, NULL, ?, ?, ?)`,
		node.ID, node.Fleet, node.Host, node.State, node.LastSeen,
		node.CPUs, node.MemoryMiB, boolInt(node.SharedFS)); err != nil {
		return Node{}, fmt.Errorf("write the machine %s: %w", node.ID, err)
	}
	return node, nil
}

// MarkNodeLost records that a node's connection is gone.
func (s *Store) MarkNodeLost(fleetName, host string) error {
	if s.db == nil {
		return errNoDatabase
	}
	ctx := context.Background()
	fleet, found, err := findFleetQ(ctx, s.db, fleetName)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	host = strings.TrimSpace(host)
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := s.db.ExecContext(ctx,
		`UPDATE nodes SET state = ?, last_seen = ?, disconnected_at = ?
		  WHERE fleet_id = ? AND host = ? AND state <> ?`,
		NodeStateLost, now, now, fleet.ID, host, NodeStateLost); err != nil {
		return fmt.Errorf("mark the machine %s lost: %w", host, err)
	}
	return nil
}

// AllNodes returns every machine the platform knows about.
func (s *Store) AllNodes() []Node {
	if s.db == nil {
		return []Node{}
	}
	nodes, err := listNodesQ(context.Background(), s.db, "")
	if err != nil {
		s.logf("could not read the machines: %v", err)
		return []Node{}
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })
	return nodes
}

// BoxesOnNode returns the boxes a machine carries.
func (s *Store) BoxesOnNode(nodeID string) []Box {
	if s.db == nil {
		return []Box{}
	}
	boxes, err := listBoxesQ(context.Background(), s.db, "b.node_id = ?", "b.id", nodeID)
	if err != nil {
		s.logf("could not read the boxes on node %s: %v", nodeID, err)
		return []Box{}
	}
	return boxes
}

// ReclaimBox takes a box back from a machine.
func (s *Store) ReclaimBox(boxID, message string) error {
	if s.db == nil {
		return errNoDatabase
	}
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	box, found, err := getBoxForUpdateQ(ctx, tx, boxID)
	if err != nil {
		return err
	}
	if !found || box.Node == "" {
		return nil
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE boxes SET state = ?, node_id = NULL WHERE id = ?`,
		api.BoxStateSuspend, box.ID); err != nil {
		return err
	}
	if message == "" {
		message = "the machine does not have the box any more"
	}
	if _, err := appendEventTx(ctx, tx, box.ID, api.BoxStateSuspend, message); err != nil {
		return err
	}
	return tx.Commit()
}

// ReclaimNodeBoxes takes back the boxes of a machine that is gone.
func (s *Store) ReclaimNodeBoxes(nodeID string) ([]Box, error) {
	if s.db == nil {
		return []Box{}, errNoDatabase
	}
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx,
		`SELECT id FROM boxes WHERE node_id = ? AND state IN (?, ?, ?) ORDER BY id FOR UPDATE`,
		nodeID, api.BoxStateStarting, api.BoxStateRunning, api.BoxStateStopping)
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	taken := []Box{}
	for _, id := range ids {
		box, found, err := getBoxForUpdateQ(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		if !found {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE boxes SET state = ?, node_id = NULL WHERE id = ?`,
			api.BoxStateSuspend, box.ID); err != nil {
			return nil, err
		}
		event, err := appendEventTx(ctx, tx, box.ID, api.BoxStateSuspend,
			"the machine is gone — the box fell asleep")
		if err != nil {
			return nil, err
		}
		box.State = api.BoxStateSuspend
		box.Node = ""
		box.Events = append(box.Events, event)
		taken = append(taken, box)
	}
	if len(taken) == 0 {
		return taken, nil
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return taken, nil
}

// RemoveNode takes a machine out of a fleet.
func (b *Backend) RemoveNode(ctx context.Context, fleetID, nodeID string) error {
	if b.store.db == nil {
		return errNoDatabase
	}
	tx, err := b.store.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("start the write: %w", err)
	}
	defer tx.Rollback()
	caller, err := requireProjectQ(ctx, tx, b.project)
	if err != nil {
		return err
	}
	if err := requireSystem(caller); err != nil {
		return err
	}
	fleet, err := getFleetQ(ctx, tx, fleetID)
	if err == sql.ErrNoRows {
		return api.NewFault(404, api.CodeFleetNotFound, "fleet %q does not exist", fleetID)
	}
	if err != nil {
		return err
	}
	nodeID = strings.TrimSpace(nodeID)
	res, err := tx.ExecContext(ctx,
		`DELETE FROM nodes WHERE fleet_id = ? AND id = ?`, fleet.ID, nodeID)
	if err != nil {
		return fmt.Errorf("remove the machine %s: %w", nodeID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return api.NewFault(404, api.CodeNodeNotFound,
			"no machine %q in fleet %q", nodeID, fleet.Name)
	}
	return tx.Commit()
}

// ListNodes returns the machines serving a fleet.
func (b *Backend) ListNodes(ctx context.Context, fleetID string) ([]api.Node, error) {
	if b.store.db == nil {
		return nil, errNoDatabase
	}
	caller, err := requireProjectQ(ctx, b.store.db, b.project)
	if err != nil {
		return nil, err
	}
	if err := requireSystem(caller); err != nil {
		return nil, err
	}
	if _, err := getFleetQ(ctx, b.store.db, fleetID); err == sql.ErrNoRows {
		return nil, api.NewFault(404, api.CodeFleetNotFound, "fleet %q does not exist", fleetID)
	} else if err != nil {
		return nil, err
	}
	nodes, err := listNodesQ(ctx, b.store.db, "n.fleet_id = ?", fleetID)
	if err != nil {
		return nil, err
	}
	out := []api.Node{}
	for _, node := range nodes {
		out = append(out, *nodeView(node))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Host < out[j].Host })
	return out, nil
}

// pickFleetQ decides which fleet a new box goes into.
func pickFleetQ(ctx context.Context, q queryer, project Project) (Fleet, error) {
	all, err := listFleetsQ(ctx, q)
	if err != nil {
		return Fleet{}, err
	}
	chosen := Fleet{}
	found := false
	for _, fleet := range all {
		if _, ok := fleetAccess(fleet, project); !ok {
			continue
		}
		if !found || betterFleet(fleet, chosen) {
			chosen = fleet
			found = true
		}
	}
	if !found {
		if project.System {
			if len(all) == 0 {
				return Fleet{}, api.NewFault(409, api.CodeNoFleet,
					"no fleet is available — create one with `tnt fleet create`")
			}
			return Fleet{}, api.NewFault(403, api.CodeNoPermission,
				"you are not on the member list of any fleet, and no fleet is public — put your project on a member list to use one")
		}
		return Fleet{}, api.NewFault(403, api.CodeNoPermission,
			"you do not have permission to create boxes — ask the system project for access")
	}
	return chosen, nil
}

func betterFleet(a, b Fleet) bool {
	if a.Public != b.Public {
		return !a.Public
	}
	if a.CreatedAt != b.CreatedAt {
		return a.CreatedAt > b.CreatedAt
	}
	return true
}

func nodesOfFleetQ(ctx context.Context, q queryer, fleet Fleet) ([]Node, error) {
	nodes, err := listNodesQ(ctx, q, "n.fleet_id = ?", fleet.ID)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(nodes, func(i, j int) bool {
		left := nodeLoad(nodes[i].boxCount, nodes[i].CPUs, nodes[i].MemoryMiB, fleet.CPUs, fleet.MemoryMiB)
		right := nodeLoad(nodes[j].boxCount, nodes[j].CPUs, nodes[j].MemoryMiB, fleet.CPUs, fleet.MemoryMiB)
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
	return nodes, nil
}

// nodeLoad is how loaded a machine is, as a fraction of what it can do.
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

// placeBoxQ picks the connected machine with room and the least load.
func placeBoxQ(ctx context.Context, q queryer, fleet Fleet) (Node, bool, error) {
	nodes, err := nodesOfFleetQ(ctx, q, fleet)
	if err != nil {
		return Node{}, false, err
	}
	ratio := fleetRatio(fleet)
	for _, node := range nodes {
		if node.State != NodeStateReady {
			continue
		}
		load := nodeLoad(node.boxCount, node.CPUs, node.MemoryMiB, fleet.CPUs, fleet.MemoryMiB)
		if load < ratio {
			return node, true, nil
		}
	}
	return Node{}, false, nil
}

// BeginBoxStart moves a box into the starting state, and says whether
// this caller is the one that starts it.
//
// The transition is atomic: a box that is already starting, or already
// running on a machine, is not started a second time. The caller that
// gets false is told what the box is doing and tells its client the same
// answer; it does not send another start to the machine.
func (s *Store) BeginBoxStart(boxID, message string) (Box, bool, error) {
	if s.db == nil {
		return Box{}, false, errNoDatabase
	}
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Box{}, false, fmt.Errorf("start the write: %w", err)
	}
	defer tx.Rollback()

	box, found, err := getBoxForUpdateQ(ctx, tx, boxID)
	if err != nil {
		return Box{}, false, err
	}
	if !found {
		return Box{}, false, api.NewFault(404, api.CodeBoxNotFound, "box %q does not exist", boxID)
	}
	if box.State == api.BoxStateStopping {
		return Box{}, false, api.NewFault(409, api.CodeBoxStopping,
			"the box %q is stopping — wait for it to stop before starting it", box.Name)
	}
	if box.State == api.BoxStateStarting {
		return box, false, nil
	}
	if box.State == api.BoxStateRunning && box.Node != "" {
		return box, false, nil
	}
	if err := setBoxStateTx(ctx, tx, boxID, api.BoxStateStarting, message); err != nil {
		return Box{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return Box{}, false, fmt.Errorf("start the box %s: %w", boxID, err)
	}
	box.State = api.BoxStateStarting
	return box, true, nil
}

// PlaceBox puts a box on a machine of its fleet.
func (s *Store) PlaceBox(boxID string) (Box, Node, string, error) {
	if s.db == nil {
		return Box{}, Node{}, "", errNoDatabase
	}
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Box{}, Node{}, "", fmt.Errorf("start the write: %w", err)
	}
	defer tx.Rollback()

	box, found, err := getBoxForUpdateQ(ctx, tx, boxID)
	if err != nil {
		return Box{}, Node{}, "", err
	}
	if !found {
		return Box{}, Node{}, "", api.NewFault(404, api.CodeBoxNotFound, "box %q does not exist", boxID)
	}
	// A box that is stopping must finish its final checkpoint and release
	// its root block writer before anything may place or start it again.
	if box.State == api.BoxStateStopping {
		return Box{}, Node{}, "", api.NewFault(409, api.CodeBoxStopping,
			"the box %q is stopping — wait for it to stop before starting it", box.Name)
	}
	fleet, err := getFleetQ(ctx, tx, box.Fleet)
	if err == sql.ErrNoRows {
		return Box{}, Node{}, "", api.NewFault(404, api.CodeFleetNotFound,
			"the fleet of the box %q does not exist", box.Name)
	}
	if err != nil {
		return Box{}, Node{}, "", err
	}
	if box.Node != "" {
		node, err := getNodeQ(ctx, tx, box.Node)
		if err != nil && err != sql.ErrNoRows {
			return Box{}, Node{}, "", err
		}
		if err == nil && node.State == NodeStateReady {
			return box, node, "", nil
		}
	}

	node, placed, err := placeBoxQ(ctx, tx, fleet)
	if err != nil {
		return Box{}, Node{}, "", err
	}
	if !placed {
		changed := false
		if box.Node != "" {
			box.Node = ""
			changed = true
		}
		if box.State != api.BoxStateWaitingCapacity {
			box.State = api.BoxStateWaitingCapacity
			changed = true
			if _, err := appendEventTx(ctx, tx, box.ID, api.BoxStateWaitingCapacity,
				"the box is waiting for a machine with room"); err != nil {
				return Box{}, Node{}, "", err
			}
		}
		if changed {
			if _, err := tx.ExecContext(ctx,
				`UPDATE boxes SET state = ?, node_id = NULL WHERE id = ?`,
				box.State, box.ID); err != nil {
				return Box{}, Node{}, "", err
			}
			if err := tx.Commit(); err != nil {
				return Box{}, Node{}, "", err
			}
		}
		return box, Node{}, "", api.NewFault(409, api.CodeWaitingCapacity,
			"the box %q is waiting for a machine with room — every machine of fleet %q is full or gone",
			box.Name, fleet.Name)
	}

	previous := box.Node
	left := ""
	if previous != "" && previous != node.ID {
		left = previous
	}
	if previous != node.ID {
		box.Node = node.ID
		// A box that moved is about to be started on its new machine;
		// a box already starting stays starting.
		if box.State != api.BoxStateStarting {
			box.State = api.BoxStateStarting
		}
		message := fmt.Sprintf("the box moved to the machine %s", node.Host)
		if previous == "" {
			message = fmt.Sprintf("the box is on the machine %s now", node.Host)
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE boxes SET state = ?, node_id = ? WHERE id = ?`,
			box.State, box.Node, box.ID); err != nil {
			return Box{}, Node{}, "", err
		}
		event, err := appendEventTx(ctx, tx, box.ID, api.EventMoved, message)
		if err != nil {
			return Box{}, Node{}, "", err
		}
		box.Events = append(box.Events, event)
	}
	if err := tx.Commit(); err != nil {
		return Box{}, Node{}, "", err
	}
	return box, node, left, nil
}

// PromoteWaitingBox puts a box that was waiting for capacity on a machine.
func (s *Store) PromoteWaitingBox(boxID string) (Box, Node, bool, error) {
	if s.db == nil {
		return Box{}, Node{}, false, errNoDatabase
	}
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Box{}, Node{}, false, fmt.Errorf("start the write: %w", err)
	}
	defer tx.Rollback()
	box, found, err := getBoxForUpdateQ(ctx, tx, boxID)
	if err != nil {
		return Box{}, Node{}, false, err
	}
	if !found {
		return Box{}, Node{}, false, api.NewFault(404, api.CodeBoxNotFound, "box %q does not exist", boxID)
	}
	fleet, err := getFleetQ(ctx, tx, box.Fleet)
	if err == sql.ErrNoRows {
		return Box{}, Node{}, false, api.NewFault(404, api.CodeFleetNotFound,
			"the fleet of the box %q does not exist", box.Name)
	}
	if err != nil {
		return Box{}, Node{}, false, err
	}
	node, placed, err := placeBoxQ(ctx, tx, fleet)
	if err != nil {
		return Box{}, Node{}, false, err
	}
	if !placed {
		return box, Node{}, false, nil
	}
	previous := box.Node
	message := fmt.Sprintf("the box is on the machine %s now", node.Host)
	if previous != "" && previous != node.ID {
		message = fmt.Sprintf("the box moved to the machine %s", node.Host)
	}
	box.Node = node.ID
	box.State = api.BoxStateStarting
	if _, err := tx.ExecContext(ctx,
		`UPDATE boxes SET state = ?, node_id = ? WHERE id = ?`,
		box.State, box.Node, box.ID); err != nil {
		return Box{}, Node{}, false, err
	}
	event, err := appendEventTx(ctx, tx, box.ID, api.EventMoved, message)
	if err != nil {
		return Box{}, Node{}, false, err
	}
	box.Events = append(box.Events, event)
	if err := tx.Commit(); err != nil {
		return Box{}, Node{}, false, err
	}
	return box, node, true, nil
}

// WaitForCapacity puts a box back in the waiting state.
func (s *Store) WaitForCapacity(boxID, message string) error {
	if s.db == nil {
		return errNoDatabase
	}
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	box, found, err := getBoxForUpdateQ(ctx, tx, boxID)
	if err != nil || !found {
		return err
	}
	if box.State == api.BoxStateWaitingCapacity {
		if box.Node != "" {
			if _, err := tx.ExecContext(ctx,
				`UPDATE boxes SET node_id = NULL WHERE id = ?`, box.ID); err != nil {
				return err
			}
			return tx.Commit()
		}
		return nil
	}
	if message == "" {
		message = "the box is waiting for a machine with room"
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE boxes SET state = ?, node_id = NULL WHERE id = ?`,
		api.BoxStateWaitingCapacity, box.ID); err != nil {
		return err
	}
	if _, err := appendEventTx(ctx, tx, box.ID, api.BoxStateWaitingCapacity, message); err != nil {
		return err
	}
	return tx.Commit()
}

// WaitingBoxes returns the boxes that are waiting for a machine.
func (s *Store) WaitingBoxes() []Box {
	if s.db == nil {
		return []Box{}
	}
	boxes, err := listBoxesQ(context.Background(), s.db,
		"b.state = ?", "b.id", api.BoxStateWaitingCapacity)
	if err != nil {
		s.logf("could not read the waiting boxes: %v", err)
		return []Box{}
	}
	return boxes
}

// ReportState records what a machine says about a box.
func (s *Store) ReportState(nodeID, boxID, state, message string) error {
	if s.db == nil {
		return errNoDatabase
	}
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if nodeID != "" {
		var node sql.NullString
		err := tx.QueryRowContext(ctx,
			`SELECT node_id FROM boxes WHERE id = ? FOR UPDATE`, boxID).Scan(&node)
		if err == sql.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		if !node.Valid || node.String != nodeID {
			return nil
		}
	}
	if err := setBoxStateTx(ctx, tx, boxID, state, message); err != nil {
		return err
	}
	return tx.Commit()
}

// SetBoxState records the state of a box.
func (s *Store) SetBoxState(boxID, state, message string) error {
	if s.db == nil {
		return errNoDatabase
	}
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := setBoxStateTx(ctx, tx, boxID, state, message); err != nil {
		return err
	}
	return tx.Commit()
}

// RecordEvent writes one thing that happened to a box.
func (s *Store) RecordEvent(boxID, kind, message string) error {
	if s.db == nil {
		return errNoDatabase
	}
	kind = strings.TrimSpace(kind)
	message = strings.TrimSpace(message)
	if boxID == "" || kind == "" || message == "" {
		return nil
	}
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var one int
	err = tx.QueryRowContext(ctx,
		`SELECT 1 FROM boxes WHERE id = ? FOR UPDATE`, boxID).Scan(&one)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	if isStateKind(kind) {
		var lastKind, lastMessage string
		err := tx.QueryRowContext(ctx,
			`SELECT kind, message FROM box_events WHERE box_id = ? ORDER BY created_at DESC LIMIT 1`,
			boxID).Scan(&lastKind, &lastMessage)
		if err == nil && lastKind == kind && lastMessage == message {
			return nil
		}
		if err != nil && err != sql.ErrNoRows {
			return err
		}
	}
	if _, err := appendEventTx(ctx, tx, boxID, kind, message); err != nil {
		return err
	}
	return tx.Commit()
}

func isStateKind(kind string) bool {
	switch kind {
	case api.BoxStateStarting, api.BoxStateRunning, api.BoxStateStopping,
		api.BoxStateSuspend, api.BoxStateError, api.BoxStateWaitingCapacity:
		return true
	}
	return false
}

// BoxEvents returns what happened to a box, the newest first.
func (s *Store) BoxEvents(boxID string, limit int) []api.Event {
	if s.db == nil {
		return []api.Event{}
	}
	query := `SELECT created_at, kind, message FROM box_events
	           WHERE box_id = ? ORDER BY created_at DESC`
	args := []any{boxID}
	if limit > 0 {
		query += " LIMIT ?"
		args = append(args, limit)
	}
	rows, err := s.db.QueryContext(context.Background(), query, args...)
	if err != nil {
		s.logf("could not read the events of %s: %v", boxID, err)
		return []api.Event{}
	}
	defer rows.Close()
	events := []api.Event{}
	for rows.Next() {
		var e api.Event
		if err := rows.Scan(&e.At, &e.Kind, &e.Message); err != nil {
			return []api.Event{}
		}
		events = append(events, e)
	}
	if err := rows.Err(); err != nil {
		s.logf("could not read the events of %s: %v", boxID, err)
		return []api.Event{}
	}
	return events
}

// FleetByID returns a fleet by its id.
func (s *Store) FleetByID(id string) (Fleet, bool) {
	if s.db == nil {
		return Fleet{}, false
	}
	fleet, err := getFleetQ(context.Background(), s.db, id)
	if err != nil {
		if err != sql.ErrNoRows {
			s.logf("could not read the fleet %s: %v", id, err)
		}
		return Fleet{}, false
	}
	return fleet, true
}

// fleetAccess says how the project may use the fleet.
func fleetAccess(fleet Fleet, project Project) (string, bool) {
	if containsID(fleet.Members, project.ID) {
		return api.AccessMember, true
	}
	if fleet.Public {
		return api.AccessPublic, true
	}
	return "", false
}

func containsID(list []string, id string) bool {
	for _, item := range list {
		if item == id {
			return true
		}
	}
	return false
}

// fleetView projects a fleet for the API.
func fleetView(fleet Fleet, project Project) (*api.Fleet, bool) {
	access, ok := fleetAccess(fleet, project)
	if !ok {
		if !project.System {
			return nil, false
		}
		access = api.AccessNone
	}
	view := &api.Fleet{
		ID:                    fleet.ID,
		Name:                  fleet.Name,
		Access:                access,
		Public:                fleet.Public,
		Members:               len(fleet.Members),
		Boxes:                 fleet.boxCount,
		Nodes:                 fleet.nodeCount,
		CreatedAt:             fleet.CreatedAt,
		IdleMinutes:           fleet.IdleMinutes,
		CPUs:                  fleet.CPUs,
		MemoryMiB:             fleet.MemoryMiB,
		OversubscriptionRatio: fleetRatio(fleet),
	}
	return view, true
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
