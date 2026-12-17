package store

// Direct database queries for the platform's records.
//
// The platform and the gateway can run as many processes as needed behind
// a load balancer: every operation reads and writes the database itself
// instead of keeping a copy of the tables in memory.

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"gitea.com/tnthub/tnt/internal/api"

	"github.com/go-sql-driver/mysql"
)

// queryer is the part of *sql.DB and *sql.Tx the store uses.
type queryer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type scanner interface {
	Scan(dest ...any) error
}

func scanProject(row scanner) (Project, error) {
	var p Project
	var system int
	err := row.Scan(&p.ID, &p.Name, &p.PublicKey, &system, &p.CreatedAt)
	if err != nil {
		return Project{}, err
	}
	p.System = system != 0
	return p, nil
}

const projectColumns = "id, name, public_key, `system`, created_at"

func getProjectQ(ctx context.Context, q queryer, id string) (Project, error) {
	row := q.QueryRowContext(ctx,
		"SELECT "+projectColumns+" FROM projects WHERE id = ?", id)
	return scanProject(row)
}

func firstProjectByNameQ(ctx context.Context, q queryer, name string) (Project, error) {
	row := q.QueryRowContext(ctx,
		"SELECT "+projectColumns+" FROM projects WHERE name = ? ORDER BY id LIMIT 1", name)
	return scanProject(row)
}

func findProjectQ(ctx context.Context, q queryer, id string) (Project, bool, error) {
	p, err := getProjectQ(ctx, q, id)
	if err == sql.ErrNoRows {
		return Project{}, false, nil
	}
	if err != nil {
		return Project{}, false, err
	}
	return p, true, nil
}

func requireProjectQ(ctx context.Context, q queryer, id string) (Project, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return Project{}, api.NewFault(401, api.CodeUnknownProject,
			"the request names no project")
	}
	p, err := getProjectQ(ctx, q, id)
	if err == sql.ErrNoRows {
		return Project{}, api.NewFault(401, api.CodeUnknownProject,
			"the platform does not know the project %q", id)
	}
	if err != nil {
		return Project{}, err
	}
	return p, nil
}

func scanFleet(row scanner) (Fleet, error) {
	var f Fleet
	var public int
	err := row.Scan(&f.ID, &f.Name, &public, &f.CreatedAt,
		&f.IdleMinutes, &f.CPUs, &f.MemoryMiB, &f.OversubscriptionRatio,
		&f.boxCount, &f.nodeCount)
	if err != nil {
		return Fleet{}, err
	}
	f.Public = public != 0
	f.Members = []string{}
	return f, nil
}

const fleetSelect = `SELECT f.id, f.name, f.public, f.created_at, f.idle_minutes,
       f.cpus, f.memory_mib, f.oversubscription_ratio,
       (SELECT COUNT(*) FROM boxes b WHERE b.fleet_id = f.id),
       (SELECT COUNT(*) FROM nodes n WHERE n.fleet_id = f.id)
  FROM fleets f`

func loadFleetMembersQ(ctx context.Context, q queryer, fleetID string) ([]string, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT project_id FROM fleet_members WHERE fleet_id = ? ORDER BY project_id`, fleetID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	members := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		members = append(members, id)
	}
	return members, rows.Err()
}

func getFleetQ(ctx context.Context, q queryer, id string) (Fleet, error) {
	row := q.QueryRowContext(ctx, fleetSelect+" WHERE f.id = ?", id)
	f, err := scanFleet(row)
	if err != nil {
		return Fleet{}, err
	}
	members, err := loadFleetMembersQ(ctx, q, id)
	if err != nil {
		return Fleet{}, err
	}
	f.Members = members
	return f, nil
}

func findFleetQ(ctx context.Context, q queryer, nameOrID string) (Fleet, bool, error) {
	nameOrID = strings.TrimSpace(nameOrID)
	if nameOrID == "" {
		return Fleet{}, false, nil
	}
	row := q.QueryRowContext(ctx,
		fleetSelect+" WHERE f.name = ? OR f.id = ? ORDER BY f.created_at, f.seq LIMIT 1",
		nameOrID, nameOrID)
	f, err := scanFleet(row)
	if err == sql.ErrNoRows {
		return Fleet{}, false, nil
	}
	if err != nil {
		return Fleet{}, false, err
	}
	members, err := loadFleetMembersQ(ctx, q, f.ID)
	if err != nil {
		return Fleet{}, false, err
	}
	f.Members = members
	return f, true, nil
}

func listFleetsQ(ctx context.Context, q queryer) ([]Fleet, error) {
	rows, err := q.QueryContext(ctx, fleetSelect+" ORDER BY f.created_at, f.seq")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	fleets := []Fleet{}
	index := map[string]int{}
	for rows.Next() {
		f, err := scanFleet(rows)
		if err != nil {
			return nil, err
		}
		index[f.ID] = len(fleets)
		fleets = append(fleets, f)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	members, err := q.QueryContext(ctx,
		`SELECT fleet_id, project_id FROM fleet_members ORDER BY fleet_id, project_id`)
	if err != nil {
		return nil, err
	}
	defer members.Close()
	for members.Next() {
		var fleet, project string
		if err := members.Scan(&fleet, &project); err != nil {
			return nil, err
		}
		if at, ok := index[fleet]; ok {
			fleets[at].Members = append(fleets[at].Members, project)
		}
	}
	return fleets, members.Err()
}

func countFleetBoxesQ(ctx context.Context, q queryer, fleetID string) (int, error) {
	var n int
	err := q.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM boxes WHERE fleet_id = ?`, fleetID).Scan(&n)
	return n, err
}

func countFleetNodesQ(ctx context.Context, q queryer, fleetID string) (int, error) {
	var n int
	err := q.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM nodes WHERE fleet_id = ?`, fleetID).Scan(&n)
	return n, err
}

// nodeSelect carries the number of boxes on a machine, because placement
// needs it for every candidate.
const nodeSelect = `SELECT n.id, n.fleet_id, n.host, n.state, n.last_seen,
       COALESCE(n.disconnected_at, ''), n.cpus, n.memory_mib, n.shared_fs,
       (SELECT COUNT(*) FROM boxes b WHERE b.node_id = n.id)
  FROM nodes n`

func scanNode(row scanner) (Node, error) {
	var n Node
	var shared int
	err := row.Scan(&n.ID, &n.Fleet, &n.Host, &n.State, &n.LastSeen,
		&n.DisconnectedAt, &n.CPUs, &n.MemoryMiB, &shared, &n.boxCount)
	if err != nil {
		return Node{}, err
	}
	n.SharedFS = shared != 0
	return n, nil
}

func getNodeQ(ctx context.Context, q queryer, id string) (Node, error) {
	return scanNode(q.QueryRowContext(ctx, nodeSelect+" WHERE n.id = ?", id))
}

func listNodesQ(ctx context.Context, q queryer, where string, args ...any) ([]Node, error) {
	query := nodeSelect
	if where != "" {
		query += " WHERE " + where
	}
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	nodes := []Node{}
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, n)
	}
	return nodes, rows.Err()
}

const boxColumns = `b.id, b.name, b.state, b.project_id, b.fleet_id, COALESCE(b.node_id, '')`

func scanBox(row scanner) (Box, error) {
	var b Box
	err := row.Scan(&b.ID, &b.Name, &b.State, &b.Project, &b.Fleet, &b.Node)
	if err != nil {
		return Box{}, err
	}
	b.Events = []api.Event{}
	return b, nil
}

// listBoxesQ reads the boxes matching cond and, in a second query, their
// histories. It reads only boxes the caller asked for, never the whole
// platform.
func listBoxesQ(ctx context.Context, q queryer, cond, order string, args ...any) ([]Box, error) {
	query := "SELECT " + boxColumns + " FROM boxes b"
	if cond != "" {
		query += " WHERE " + cond
	}
	if order != "" {
		query += " ORDER BY " + order
	}
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	boxes := []Box{}
	index := map[string]int{}
	for rows.Next() {
		b, err := scanBox(rows)
		if err != nil {
			return nil, err
		}
		index[b.ID] = len(boxes)
		boxes = append(boxes, b)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(boxes) == 0 {
		return boxes, nil
	}

	eventQuery := `SELECT e.box_id, e.created_at, e.kind, e.message
	                 FROM box_events e JOIN boxes b ON b.id = e.box_id`
	if cond != "" {
		eventQuery += " WHERE " + cond
	}
	eventQuery += " ORDER BY e.box_id, e.created_at"
	events, err := q.QueryContext(ctx, eventQuery, args...)
	if err != nil {
		return nil, err
	}
	defer events.Close()
	for events.Next() {
		var boxID string
		var e api.Event
		if err := events.Scan(&boxID, &e.At, &e.Kind, &e.Message); err != nil {
			return nil, err
		}
		if at, ok := index[boxID]; ok {
			boxes[at].Events = append(boxes[at].Events, e)
		}
	}
	return boxes, events.Err()
}

func getBoxQ(ctx context.Context, q queryer, id string) (Box, bool, error) {
	boxes, err := listBoxesQ(ctx, q, "b.id = ?", "", id)
	if err != nil {
		return Box{}, false, err
	}
	if len(boxes) == 0 {
		return Box{}, false, nil
	}
	return boxes[0], true, nil
}

func getBoxForUpdateQ(ctx context.Context, q queryer, id string) (Box, bool, error) {
	row := q.QueryRowContext(ctx, "SELECT "+boxColumns+" FROM boxes b WHERE b.id = ? FOR UPDATE", id)
	b, err := scanBox(row)
	if err == sql.ErrNoRows {
		return Box{}, false, nil
	}
	if err != nil {
		return Box{}, false, err
	}
	rows, err := q.QueryContext(ctx,
		`SELECT created_at, kind, message FROM box_events WHERE box_id = ? ORDER BY created_at`, id)
	if err != nil {
		return Box{}, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var e api.Event
		if err := rows.Scan(&e.At, &e.Kind, &e.Message); err != nil {
			return Box{}, false, err
		}
		b.Events = append(b.Events, e)
	}
	return b, true, rows.Err()
}

// appendEventTx adds one event to a box, trimming the history to the newest
// maxBoxEvents. The caller must hold the box's row lock in tx so event
// timestamps are unique and ordered.
func appendEventTx(ctx context.Context, tx *sql.Tx, boxID, kind, message string) (api.Event, error) {
	var last string
	err := tx.QueryRowContext(ctx,
		`SELECT created_at FROM box_events WHERE box_id = ? ORDER BY created_at DESC LIMIT 1`,
		boxID).Scan(&last)
	if err != nil && err != sql.ErrNoRows {
		return api.Event{}, err
	}
	at := time.Now().UTC()
	if last != "" {
		if prev, parseErr := time.Parse(time.RFC3339, last); parseErr == nil && !at.After(prev) {
			at = prev.Add(time.Nanosecond)
		}
	}
	e := api.Event{At: orderedStamp(at), Kind: kind, Message: message}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO box_events (box_id, created_at, kind, message) VALUES (?, ?, ?, ?)`,
		boxID, e.At, e.Kind, e.Message); err != nil {
		return api.Event{}, err
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM box_events
		  WHERE box_id = ? AND created_at <= (
		    SELECT created_at FROM (
		      SELECT created_at FROM box_events
		       WHERE box_id = ? ORDER BY created_at DESC LIMIT 1 OFFSET ?
		    ) keep
		  )`, boxID, boxID, maxBoxEvents); err != nil {
		return api.Event{}, err
	}
	return e, nil
}

func setBoxStateTx(ctx context.Context, tx *sql.Tx, boxID, state, message string) error {
	state = strings.TrimSpace(state)
	if state == "" {
		return nil
	}
	switch state {
	case api.BoxStateStarting, api.BoxStateRunning, api.BoxStateStopping,
		api.BoxStateSuspend, api.BoxStateError, api.BoxStateWaitingCapacity:
	default:
		return api.NewFault(400, api.CodeBadRequest, "the state %q is not a state of a box", state)
	}
	message = strings.TrimSpace(message)

	var current string
	err := tx.QueryRowContext(ctx,
		`SELECT state FROM boxes WHERE id = ? FOR UPDATE`, boxID).Scan(&current)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}

	if current == state {
		if message == "" {
			return nil
		}
		var lastKind, lastMessage string
		err := tx.QueryRowContext(ctx,
			`SELECT kind, message FROM box_events WHERE box_id = ? ORDER BY created_at DESC LIMIT 1`,
			boxID).Scan(&lastKind, &lastMessage)
		if err == nil && lastKind == state && lastMessage == message {
			return nil
		}
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		_, err = appendEventTx(ctx, tx, boxID, state, message)
		return err
	}

	if _, err := tx.ExecContext(ctx,
		`UPDATE boxes SET state = ? WHERE id = ?`, state, boxID); err != nil {
		return err
	}
	_, err = appendEventTx(ctx, tx, boxID, state, message)
	return err
}

const publishColumns = `p.id, p.box_id, COALESCE(p.port, 0), p.kind,
       p.project_id, p.public, p.created_at`

func scanPublish(row scanner) (Publish, error) {
	var p Publish
	var public int
	err := row.Scan(&p.ID, &p.Box, &p.Port, &p.Kind, &p.Project, &public, &p.CreatedAt)
	if err != nil {
		return Publish{}, err
	}
	p.Public = public != 0
	return p, nil
}

func listPublishesQ(ctx context.Context, q queryer, where, order string, args ...any) ([]Publish, error) {
	query := "SELECT " + publishColumns + " FROM publishes p"
	if where != "" {
		query += " WHERE " + where
	}
	if order != "" {
		query += " ORDER BY " + order
	}
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	publishes := []Publish{}
	for rows.Next() {
		p, err := scanPublish(rows)
		if err != nil {
			return nil, err
		}
		publishes = append(publishes, p)
	}
	return publishes, rows.Err()
}

func getPublishQ(ctx context.Context, q queryer, id string) (Publish, bool, error) {
	publishes, err := listPublishesQ(ctx, q, "p.id = ?", "", id)
	if err != nil {
		return Publish{}, false, err
	}
	if len(publishes) == 0 {
		return Publish{}, false, nil
	}
	return publishes[0], true, nil
}

func scanCertificate(row scanner) (Certificate, error) {
	var c Certificate
	var revoked sql.NullString
	err := row.Scan(&c.Serial, &c.Project, &c.IssuedAt, &c.ExpiresAt, &revoked)
	if err != nil {
		return Certificate{}, err
	}
	c.RevokedAt = revoked.String
	return c, nil
}

func isDuplicateKey(err error) bool {
	var me *mysql.MySQLError
	return errors.As(err, &me) && me.Number == 1062
}
