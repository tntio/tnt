package store

import (
	"sort"
	"strings"
	"time"
)

// Connection is one client connection into a box.
//
// The gateway writes these: it is the one that sees the clients arrive
// and go. The platform reads them: a box that nobody is connected to is
// a box that may fall asleep.
//
// A connection is **not** an event. An event is history — it happened, and
// it is written down. A connection is now: it is here, and when it goes
// it is gone. Keeping the two apart is what lets a person read a box's
// history without a line for every minute somebody was connected.
type Connection struct {
	// ID is the connection's own name.
	ID string
	// Box is the id of the box the connection goes into.
	Box string
	// Publish is the publish the connection came in on.
	Publish string
	// Project is the project that connected.
	Project string
	// Client is where the connection came from.
	Client string
	// Since is when the connection opened, in RFC 3339.
	Since string
	// Last is when the gateway last heard of it, in RFC 3339.
	//
	// It is the heartbeat: a connection is only as true as the gateway's
	// last word about it. A gateway that died takes its connections with
	// it, and the platform must stop counting them.
	Last string
	// Gateway is the gateway that holds the connection.
	Gateway string
}

// connectionStale is how long a connection may go without a word from the
// gateway before the platform stops counting it.
//
// The gateway says so every half minute; five minutes is a long silence,
// and a connection nobody has heard of in that time is a connection whose
// gateway is gone.
const connectionStale = 5 * time.Minute

// OpenConnection records a connection into a box.
//
// The gateway calls it when a client's bytes start flowing: the client is
// in the box, and the box is in use.
func (s *Store) OpenConnection(c Connection) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	c.ID = strings.TrimSpace(c.ID)
	c.Box = strings.TrimSpace(c.Box)
	if c.ID == "" || c.Box == "" {
		return nil
	}
	if c.Since == "" {
		c.Since = nowStamp()
	}
	c.Last = nowStamp()

	kept := make([]Connection, 0, len(s.data.Connections)+1)
	for _, existing := range s.data.Connections {
		if existing.ID == c.ID {
			continue
		}
		kept = append(kept, existing)
	}
	kept = append(kept, c)
	s.data.Connections = kept

	return s.saveConnections()
}

// CloseConnection forgets a connection.
//
// The gateway calls it when the client's bytes stop: the client is out of
// the box, and the box is idle again.
func (s *Store) CloseConnection(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	id = strings.TrimSpace(id)
	if id == "" {
		return nil
	}

	kept := make([]Connection, 0, len(s.data.Connections))
	for _, existing := range s.data.Connections {
		if existing.ID == id {
			continue
		}
		kept = append(kept, existing)
	}
	if len(kept) == len(s.data.Connections) {
		return nil
	}
	s.data.Connections = kept

	return s.saveConnections()
}

// TouchConnections says the gateway is still there.
//
// Every connection it holds gets a new last word. The platform reads
// those words to know which connections are still real: a connection
// nobody has heard of for a while belongs to a gateway that is gone.
func (s *Store) TouchConnections(gateway string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	gateway = strings.TrimSpace(gateway)
	if gateway == "" {
		return nil
	}

	at := nowStamp()
	touched := false
	for i := range s.data.Connections {
		if s.data.Connections[i].Gateway != gateway {
			continue
		}
		s.data.Connections[i].Last = at
		touched = true
	}
	if !touched {
		return nil
	}

	return s.saveConnections()
}

// DropConnections forgets every connection of a gateway.
//
// It is the reconciliation: a gateway that starts up has no connections
// yet — the ones its last life held died with it — and a gateway that
// stops leaves rows behind that nobody will ever close.
func (s *Store) DropConnections(gateway string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	gateway = strings.TrimSpace(gateway)

	kept := make([]Connection, 0, len(s.data.Connections))
	for _, existing := range s.data.Connections {
		if gateway == "" || existing.Gateway == gateway {
			continue
		}
		kept = append(kept, existing)
	}
	if len(kept) == len(s.data.Connections) {
		return nil
	}
	s.data.Connections = kept

	return s.saveConnections()
}

// Connections returns the connections that are still real.
//
// A connection whose gateway has not been heard of for a while is not
// returned: the gateway that held it is gone, and the connection went with
// it.
func (s *Store) Connections() []Connection {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	connections := make([]Connection, 0, len(s.data.Connections))
	for _, c := range s.data.Connections {
		if staleConnection(c) {
			continue
		}
		connections = append(connections, c)
	}
	sort.Slice(connections, func(i, j int) bool {
		if connections[i].Since == connections[j].Since {
			return connections[i].ID < connections[j].ID
		}
		return connections[i].Since < connections[j].Since
	})
	return connections
}

// BoxConnections returns the connections into one box.
//
// This is what the platform asks when it wants to know whether a box is
// in use: a box somebody is connected to is a box that stays awake.
func (s *Store) BoxConnections(boxID string) []Connection {
	boxID = strings.TrimSpace(boxID)
	if boxID == "" {
		return []Connection{}
	}

	connections := []Connection{}
	for _, c := range s.Connections() {
		if c.Box == boxID {
			connections = append(connections, c)
		}
	}
	return connections
}

// BoxBusy says whether anybody is connected to a box right now.
func (s *Store) BoxBusy(boxID string) bool {
	return len(s.BoxConnections(boxID)) > 0
}

// staleConnection says whether a connection has gone quiet for too long.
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

// nowStamp is the time, as the database writes it.
func nowStamp() string {
	return time.Now().UTC().Format(time.RFC3339)
}

// orderedStamp is a time that sorts as text.
//
// RFC 3339 with a fixed nine-digit fraction: the plain form sometimes has
// a fraction and sometimes does not, and "Z" sorts after "." — so two
// times in the same second would not come back in order. The fixed width
// keeps the order, which is what the fleet choice and the box's events
// rely on. It is still RFC 3339.
func orderedStamp(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000000000Z")
}
