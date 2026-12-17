package store

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Connection is one client connection into a box.
type Connection struct {
	ID      string
	Box     string
	Publish string
	Project string
	Client  string
	Since   string
	Last    string
	Gateway string
}

const connectionStale = 5 * time.Minute

// OpenConnection records a connection into a box.
func (s *Store) OpenConnection(c Connection) error {
	if s.db == nil {
		return errNoDatabase
	}
	c.ID = strings.TrimSpace(c.ID)
	c.Box = strings.TrimSpace(c.Box)
	if c.ID == "" || c.Box == "" {
		return nil
	}
	if c.Since == "" {
		c.Since = nowStamp()
	}
	c.Last = nowStamp()
	_, err := s.db.ExecContext(context.Background(),
		`INSERT INTO connections (id, box_id, publish_id, project_id, client, since, last_seen, gateway)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 ON DUPLICATE KEY UPDATE
		   box_id = VALUES(box_id), publish_id = VALUES(publish_id),
		   project_id = VALUES(project_id), client = VALUES(client),
		   since = VALUES(since), last_seen = VALUES(last_seen),
		   gateway = VALUES(gateway)`,
		c.ID, c.Box, nullString(c.Publish), nullString(c.Project),
		c.Client, c.Since, c.Last, c.Gateway)
	if err != nil {
		return fmt.Errorf("record the connection %s: %w", c.ID, err)
	}
	return nil
}

// CloseConnection forgets a connection.
func (s *Store) CloseConnection(id string) error {
	if s.db == nil {
		return errNoDatabase
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}
	if _, err := s.db.ExecContext(context.Background(),
		`DELETE FROM connections WHERE id = ?`, id); err != nil {
		return fmt.Errorf("close the connection %s: %w", id, err)
	}
	return nil
}

// TouchConnections says the gateway is still there.
func (s *Store) TouchConnections(gateway string) error {
	if s.db == nil {
		return errNoDatabase
	}
	gateway = strings.TrimSpace(gateway)
	if gateway == "" {
		return nil
	}
	if _, err := s.db.ExecContext(context.Background(),
		`UPDATE connections SET last_seen = ? WHERE gateway = ?`,
		nowStamp(), gateway); err != nil {
		return fmt.Errorf("touch the connections of %s: %w", gateway, err)
	}
	return nil
}

// DropConnections forgets every connection of a gateway, or all of them
// when gateway is empty.
func (s *Store) DropConnections(gateway string) error {
	if s.db == nil {
		return errNoDatabase
	}
	gateway = strings.TrimSpace(gateway)
	query := `DELETE FROM connections`
	args := []any{}
	if gateway != "" {
		query += ` WHERE gateway = ?`
		args = append(args, gateway)
	}
	if _, err := s.db.ExecContext(context.Background(), query, args...); err != nil {
		return fmt.Errorf("drop the connections: %w", err)
	}
	return nil
}

func listConnectionsQ(ctx context.Context, q queryer, where string, args ...any) ([]Connection, error) {
	query := `SELECT id, box_id, COALESCE(publish_id, ''), COALESCE(project_id, ''),
	                 client, since, last_seen, gateway
	            FROM connections`
	if where != "" {
		query += " WHERE " + where
	}
	query += " ORDER BY since, id"
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Connection{}
	for rows.Next() {
		var c Connection
		if err := rows.Scan(&c.ID, &c.Box, &c.Publish, &c.Project,
			&c.Client, &c.Since, &c.Last, &c.Gateway); err != nil {
			return nil, err
		}
		if staleConnection(c) {
			continue
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Connections returns the connections that are still real.
func (s *Store) Connections() []Connection {
	if s.db == nil {
		return []Connection{}
	}
	out, err := listConnectionsQ(context.Background(), s.db, "")
	if err != nil {
		s.logf("could not read the connections: %v", err)
		return []Connection{}
	}
	return out
}

// BoxConnections returns the connections into one box.
func (s *Store) BoxConnections(boxID string) []Connection {
	boxID = strings.TrimSpace(boxID)
	if boxID == "" || s.db == nil {
		return []Connection{}
	}
	out, err := listConnectionsQ(context.Background(), s.db, "box_id = ?", boxID)
	if err != nil {
		s.logf("could not read the connections of %s: %v", boxID, err)
		return []Connection{}
	}
	return out
}

// BoxBusy says whether anybody is connected to a box right now.
func (s *Store) BoxBusy(boxID string) bool {
	return len(s.BoxConnections(boxID)) > 0
}

func staleConnection(c Connection) bool {
	if c.Last == "" {
		return true
	}
	last, err := time.Parse(time.RFC3339, c.Last)
	if err != nil {
		return true
	}
	return time.Since(last) > connectionStale
}

func nowStamp() string {
	return time.Now().UTC().Format(time.RFC3339)
}

func orderedStamp(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000000000Z")
}
