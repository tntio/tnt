package store

// The platform's database.
//
// The data lives in one SQLite file:
//
//	~/.config/tnt/state.db
//
// SQLite is a library, not a server: the file is the database, and the
// processes that open it are the ones that serve the platform. The
// platform and the gateway are two processes with the same file open at
// the same time, and SQLite's own locking is what keeps them apart — a
// writer takes the write lock for the length of its transaction, and
// everybody else waits for it.
//
// What the database gives that the JSON file did not:
//
//   - The schema says what the data is. The tables carry the rules the
//     code relies on: a fleet's name is unique, a box's name is unique
//     within its project, and a box's state is one of the four the
//     platform knows. The database refuses the rows the code would have
//     to check for.
//   - A write is a transaction. A box and the event that says it was
//     created go in together, or not at all.
//   - Two processes write at the same time without a lock file of our
//     own.
//
// The schema lives in migrations/, one numbered file per change. Every
// file is applied once, in order, and recorded in schema_migrations, so
// a database that is opened again knows what it already has.

import (
	"database/sql"
	"embed"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"tnthub.com/tnt/internal/api"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// databasePragmas are the settings every connection of the database runs.
//
//   - busy_timeout: how long a writer waits for the write lock. The
//     platform and the gateway write the same file, so one of them has
//     to wait, and five seconds is long enough for the other one to
//     finish what it was doing.
//   - journal_mode=WAL: a reader does not block the writer, and a reader
//     sees the last write that was committed.
//   - foreign_keys: the schema's constraints are only words until this
//     is on.
//   - synchronous=NORMAL: with WAL this is safe, and a commit does not
//     have to be a disk flush.
const databasePragmas = "_pragma=busy_timeout(5000)" +
	"&_pragma=journal_mode(WAL)" +
	"&_pragma=foreign_keys(1)" +
	"&_pragma=synchronous(NORMAL)"

// openDatabase opens (or creates) the database at path.
//
// The directory is made here, once: a write does not make it, so that a
// process that is holding a stale path — the gateway writing to a
// database whose directory is gone — does not bring the directory back.
//
// The file is the platform's data, so it is only readable by the person
// who owns it.
func openDatabase(path string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("make the database directory: %w", err)
	}

	db, err := sql.Open("sqlite", databaseURL(path))
	if err != nil {
		return nil, fmt.Errorf("open the database: %w", err)
	}
	// One connection: the store is one writer, and the file's own
	// locking is what keeps the two processes apart. One connection also
	// keeps the copy in memory and the file in step.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("open the database: %w", err)
	}
	// The file holds the platform's data, so it belongs to the person
	// who owns it and to nobody else.
	if err := os.Chmod(path, 0o600); err != nil && !os.IsNotExist(err) {
		db.Close()
		return nil, fmt.Errorf("make the database private: %w", err)
	}
	return db, nil
}

// databaseURL is the address the driver opens.
//
// It is a file: URL, so that a path with a space or a question mark in
// it is still a path — the URL escapes what the file system would not
// take literally. The pragmas ride along: they belong to every
// connection, and a connection the driver makes on its own has to have
// them too.
func databaseURL(path string) string {
	absolute, err := filepath.Abs(path)
	if err != nil {
		absolute = path
	}
	u := url.URL{Scheme: "file", Path: absolute}
	return u.String() + "?" + databasePragmas
}

// migrate brings the database up to date.
//
// The migrations are the numbered files in migrations/, applied in the
// order of their numbers. A file that is not in schema_migrations yet is
// applied inside its own transaction and then recorded, so a database
// that is opened again does not apply it twice.
func migrate(db *sql.DB) error {
	entries, err := migrationFiles.ReadDir("migrations")
	if err != nil {
		return fmt.Errorf("read the migrations: %w", err)
	}

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)

	for _, name := range names {
		applied, err := migrationApplied(db, name)
		if err != nil {
			return err
		}
		if applied {
			continue
		}
		raw, err := migrationFiles.ReadFile("migrations/" + name)
		if err != nil {
			return fmt.Errorf("read the migration %s: %w", name, err)
		}
		if err := applyMigration(db, name, string(raw)); err != nil {
			return err
		}
	}
	return nil
}

// migrationApplied says whether the migration has been applied already.
//
// The table that says so is itself made by the first migration, so it may
// not be there yet — and that means nothing has been applied.
func migrationApplied(db *sql.DB, name string) (bool, error) {
	var tables int
	err := db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'schema_migrations'`,
	).Scan(&tables)
	if err != nil {
		return false, fmt.Errorf("look at the schema: %w", err)
	}
	if tables == 0 {
		return false, nil
	}

	version, _ := migrationID(name)
	var applied int
	err = db.QueryRow(
		`SELECT COUNT(*) FROM schema_migrations WHERE version = ?`, version,
	).Scan(&applied)
	if err != nil {
		return false, fmt.Errorf("look at the applied migrations: %w", err)
	}
	return applied > 0, nil
}

// applyMigration applies one migration file and records it.
//
// The file and the record go in together: a migration that is applied
// but not recorded would be applied again, and one that is recorded but
// not applied would leave the database half way.
func applyMigration(db *sql.DB, name, body string) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("start the migration %s: %w", name, err)
	}
	defer tx.Rollback()

	if _, err := tx.Exec(body); err != nil {
		return fmt.Errorf("apply the migration %s: %w", name, err)
	}

	version, title := migrationID(name)
	if _, err := tx.Exec(
		`INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)`,
		version, title, time.Now().UTC().Format(time.RFC3339),
	); err != nil {
		return fmt.Errorf("record the migration %s: %w", name, err)
	}
	return tx.Commit()
}

// migrationID splits a migration file name into its version and its name.
//
// A file is named <version>_<name>.sql: the version says when it was
// written, and the name says what it did.
func migrationID(file string) (version, name string) {
	base := strings.TrimSuffix(file, ".sql")
	version, name, found := strings.Cut(base, "_")
	if !found {
		return base, base
	}
	return version, name
}

// loadState reads every table of the database into memory.
//
// The store works on a copy of the whole data in memory: it is small —
// a few fleets, a few boxes — and it makes the rules easy to write down.
// The database is where the copy comes from and where it goes back to.
func loadState(db *sql.DB) (state, error) {
	fresh := state{
		Projects:     []Project{},
		Boxes:        []Box{},
		Fleets:       []Fleet{},
		Nodes:        []Node{},
		Publishes:    []Publish{},
		Certificates: []Certificate{},
		Connections:  []Connection{},
	}

	if err := loadProjects(db, &fresh); err != nil {
		return state{}, err
	}
	if err := loadFleets(db, &fresh); err != nil {
		return state{}, err
	}
	if err := loadNodes(db, &fresh); err != nil {
		return state{}, err
	}
	if err := loadBoxes(db, &fresh); err != nil {
		return state{}, err
	}
	if err := loadPublishes(db, &fresh); err != nil {
		return state{}, err
	}
	if err := loadCertificates(db, &fresh); err != nil {
		return state{}, err
	}
	if err := loadConnections(db, &fresh); err != nil {
		return state{}, err
	}
	return fresh, nil
}

// loadProjects reads the projects.
func loadProjects(db *sql.DB, into *state) error {
	rows, err := db.Query(
		`SELECT id, name, login, public_key, admin, created_at FROM projects ORDER BY id`)
	if err != nil {
		return fmt.Errorf("read the projects: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var p Project
		var admin int
		if err := rows.Scan(&p.ID, &p.Name, &p.Login, &p.PublicKey, &admin, &p.CreatedAt); err != nil {
			return fmt.Errorf("read the projects: %w", err)
		}
		p.Admin = admin != 0
		into.Projects = append(into.Projects, p)
	}
	return rows.Err()
}

// loadFleets reads the fleets and the projects that may use them.
//
// The member list is a table of its own: a fleet belongs to the platform
// and not to a project, so the relation between them is a row, not a
// column.
func loadFleets(db *sql.DB, into *state) error {
	rows, err := db.Query(
		`SELECT id, name, public, seq, created_at, idle_minutes, cpus, memory_mib,
		        oversubscription_ratio
		 FROM fleets ORDER BY seq`)
	if err != nil {
		return fmt.Errorf("read the fleets: %w", err)
	}
	defer rows.Close()

	index := map[string]int{}
	for rows.Next() {
		var f Fleet
		var public int
		if err := rows.Scan(&f.ID, &f.Name, &public, &f.Seq, &f.CreatedAt,
			&f.IdleMinutes, &f.CPUs, &f.MemoryMiB, &f.OversubscriptionRatio); err != nil {
			return fmt.Errorf("read the fleets: %w", err)
		}
		f.Public = public != 0
		f.Members = []string{}
		index[f.ID] = len(into.Fleets)
		into.Fleets = append(into.Fleets, f)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	members, err := db.Query(
		`SELECT fleet_id, project_id FROM fleet_members ORDER BY fleet_id, project_id`)
	if err != nil {
		return fmt.Errorf("read the fleet members: %w", err)
	}
	defer members.Close()

	for members.Next() {
		var fleet, project string
		if err := members.Scan(&fleet, &project); err != nil {
			return fmt.Errorf("read the fleet members: %w", err)
		}
		at, ok := index[fleet]
		if !ok {
			continue
		}
		into.Fleets[at].Members = append(into.Fleets[at].Members, project)
	}
	return members.Err()
}

// loadNodes reads the machines.
func loadNodes(db *sql.DB, into *state) error {
	rows, err := db.Query(
		`SELECT id, fleet_id, host, state, last_seen, disconnected_at,
		        cpus, memory_mib, shared_fs
		 FROM nodes ORDER BY id`)
	if err != nil {
		return fmt.Errorf("read the machines: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var n Node
		var disconnected sql.NullString
		var shared int
		if err := rows.Scan(&n.ID, &n.Fleet, &n.Host, &n.State, &n.LastSeen,
			&disconnected, &n.CPUs, &n.MemoryMiB, &shared); err != nil {
			return fmt.Errorf("read the machines: %w", err)
		}
		n.DisconnectedAt = disconnected.String
		n.SharedFS = shared != 0
		into.Nodes = append(into.Nodes, n)
	}
	return rows.Err()
}

// loadBoxes reads the sandboxes and what happened to them.
func loadBoxes(db *sql.DB, into *state) error {
	rows, err := db.Query(
		`SELECT id, name, state, owner_id, fleet_id, node_id, release_node_id
		 FROM boxes ORDER BY id`)
	if err != nil {
		return fmt.Errorf("read the sandboxes: %w", err)
	}
	defer rows.Close()

	index := map[string]int{}
	for rows.Next() {
		var b Box
		var node, release sql.NullString
		if err := rows.Scan(&b.ID, &b.Name, &b.State, &b.Owner, &b.Fleet,
			&node, &release); err != nil {
			return fmt.Errorf("read the sandboxes: %w", err)
		}
		b.Node = node.String
		b.Release = release.String
		b.Events = []api.Event{}
		index[b.ID] = len(into.Boxes)
		into.Boxes = append(into.Boxes, b)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	events, err := db.Query(
		`SELECT box_id, at, kind, message FROM box_events ORDER BY box_id, seq`)
	if err != nil {
		return fmt.Errorf("read the events: %w", err)
	}
	defer events.Close()

	for events.Next() {
		var box string
		var e api.Event
		if err := events.Scan(&box, &e.At, &e.Kind, &e.Message); err != nil {
			return fmt.Errorf("read the events: %w", err)
		}
		at, ok := index[box]
		if !ok {
			continue
		}
		into.Boxes[at].Events = append(into.Boxes[at].Events, e)
	}
	return events.Err()
}

// loadPublishes reads the ways into the boxes.
func loadPublishes(db *sql.DB, into *state) error {
	rows, err := db.Query(
		`SELECT id, box_id, port, owner_id, node_id, created_at
		 FROM publishes ORDER BY id`)
	if err != nil {
		return fmt.Errorf("read the publishes: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var p Publish
		var node sql.NullString
		if err := rows.Scan(&p.ID, &p.Box, &p.Port, &p.Owner, &node, &p.CreatedAt); err != nil {
			return fmt.Errorf("read the publishes: %w", err)
		}
		p.Node = node.String
		into.Publishes = append(into.Publishes, p)
	}
	return rows.Err()
}

// loadCertificates reads the client certificates.
func loadCertificates(db *sql.DB, into *state) error {
	rows, err := db.Query(
		`SELECT serial, project_id, login, issued_at, expires_at, revoked_at
		 FROM certificates ORDER BY serial`)
	if err != nil {
		return fmt.Errorf("read the certificates: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var c Certificate
		var revoked sql.NullString
		if err := rows.Scan(&c.Serial, &c.Project, &c.Login, &c.IssuedAt,
			&c.ExpiresAt, &revoked); err != nil {
			return fmt.Errorf("read the certificates: %w", err)
		}
		c.RevokedAt = revoked.String
		into.Certificates = append(into.Certificates, c)
	}
	return rows.Err()
}

// loadConnections reads the open connections.
func loadConnections(db *sql.DB, into *state) error {
	rows, err := db.Query(
		`SELECT id, box_id, box_name, publish_id, project_id, client,
		        since, last_seen, gateway
		 FROM connections ORDER BY id`)
	if err != nil {
		return fmt.Errorf("read the connections: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var c Connection
		var publish, project sql.NullString
		if err := rows.Scan(&c.ID, &c.Box, &c.BoxName, &publish, &project,
			&c.Client, &c.Since, &c.Last, &c.Gateway); err != nil {
			return fmt.Errorf("read the connections: %w", err)
		}
		c.Publish = publish.String
		c.Project = project.String
		into.Connections = append(into.Connections, c)
	}
	return rows.Err()
}

// writePlatform writes what changed in the platform's own tables.
//
// Only the rows that changed are written. That matters because the
// platform and the gateway are two processes with the same file open: the
// gateway writes the connections and the platform writes the rest, and
// neither of them has to write the other's rows to keep its own.
//
// The order of the writes matters too. The rows that are gone go first,
// the new ones come after, and the changed ones are updated last. A fleet
// that is deleted frees its name for a new one, and a box that is deleted
// frees the machine it was on.
func writePlatform(tx *sql.Tx, base, data state) error {
	// The rows that are gone.
	for _, p := range base.Projects {
		if _, ok := findProject(data.Projects, p.ID); !ok {
			if _, err := tx.Exec(`DELETE FROM projects WHERE id = ?`, p.ID); err != nil {
				return fmt.Errorf("delete the project %s: %w", p.ID, err)
			}
		}
	}
	for _, c := range base.Certificates {
		if _, ok := findCertificate(data.Certificates, c.Serial); !ok {
			if _, err := tx.Exec(`DELETE FROM certificates WHERE serial = ?`, c.Serial); err != nil {
				return fmt.Errorf("delete the certificate %s: %w", c.Serial, err)
			}
		}
	}
	for _, p := range base.Publishes {
		if _, ok := findPublish(data.Publishes, p.ID); !ok {
			if _, err := tx.Exec(`DELETE FROM publishes WHERE id = ?`, p.ID); err != nil {
				return fmt.Errorf("delete the publish %s: %w", p.ID, err)
			}
		}
	}
	for _, b := range base.Boxes {
		if _, ok := findBox(data.Boxes, b.ID); !ok {
			if _, err := tx.Exec(`DELETE FROM boxes WHERE id = ?`, b.ID); err != nil {
				return fmt.Errorf("delete the sandbox %s: %w", b.ID, err)
			}
		}
	}
	for _, n := range base.Nodes {
		if _, ok := findNode(data.Nodes, n.ID); !ok {
			if _, err := tx.Exec(`DELETE FROM nodes WHERE id = ?`, n.ID); err != nil {
				return fmt.Errorf("delete the machine %s: %w", n.ID, err)
			}
		}
	}
	for _, f := range base.Fleets {
		if _, ok := findFleet(data.Fleets, f.ID); !ok {
			if _, err := tx.Exec(`DELETE FROM fleets WHERE id = ?`, f.ID); err != nil {
				return fmt.Errorf("delete the fleet %s: %w", f.ID, err)
			}
		}
	}

	// The rows that are new.
	for _, p := range data.Projects {
		if _, ok := findProject(base.Projects, p.ID); !ok {
			if err := insertProject(tx, p); err != nil {
				return err
			}
		}
	}
	for _, f := range data.Fleets {
		if _, ok := findFleet(base.Fleets, f.ID); !ok {
			if err := insertFleet(tx, f); err != nil {
				return err
			}
		}
	}
	for _, n := range data.Nodes {
		if _, ok := findNode(base.Nodes, n.ID); !ok {
			if err := insertNode(tx, n); err != nil {
				return err
			}
		}
	}
	for _, b := range data.Boxes {
		if _, ok := findBox(base.Boxes, b.ID); !ok {
			if err := insertBox(tx, b); err != nil {
				return err
			}
		}
	}
	for _, p := range data.Publishes {
		if _, ok := findPublish(base.Publishes, p.ID); !ok {
			if err := insertPublish(tx, p); err != nil {
				return err
			}
		}
	}
	for _, c := range data.Certificates {
		if _, ok := findCertificate(base.Certificates, c.Serial); !ok {
			if err := insertCertificate(tx, c); err != nil {
				return err
			}
		}
	}

	// The rows that changed.
	for _, p := range data.Projects {
		old, ok := findProject(base.Projects, p.ID)
		if !ok || sameProject(old, p) {
			continue
		}
		if _, err := tx.Exec(
			`UPDATE projects SET name = ?, login = ?, public_key = ?, admin = ?, created_at = ?
			 WHERE id = ?`,
			p.Name, p.Login, p.PublicKey, boolInt(p.Admin), p.CreatedAt, p.ID,
		); err != nil {
			return fmt.Errorf("update the project %s: %w", p.ID, err)
		}
	}
	for _, f := range data.Fleets {
		old, ok := findFleet(base.Fleets, f.ID)
		if !ok || sameFleet(old, f) {
			continue
		}
		if _, err := tx.Exec(
			`UPDATE fleets SET name = ?, public = ?, seq = ?, created_at = ?,
			        idle_minutes = ?, cpus = ?, memory_mib = ?, oversubscription_ratio = ?
			 WHERE id = ?`,
			f.Name, boolInt(f.Public), f.Seq, f.CreatedAt, f.IdleMinutes,
			f.CPUs, f.MemoryMiB, f.OversubscriptionRatio, f.ID,
		); err != nil {
			return fmt.Errorf("update the fleet %s: %w", f.ID, err)
		}
	}
	for _, n := range data.Nodes {
		old, ok := findNode(base.Nodes, n.ID)
		if !ok || sameNode(old, n) {
			continue
		}
		if _, err := tx.Exec(
			`UPDATE nodes SET fleet_id = ?, host = ?, state = ?, last_seen = ?,
			        disconnected_at = ?, cpus = ?, memory_mib = ?, shared_fs = ?
			 WHERE id = ?`,
			n.Fleet, n.Host, n.State, n.LastSeen, nullString(n.DisconnectedAt),
			n.CPUs, n.MemoryMiB, boolInt(n.SharedFS), n.ID,
		); err != nil {
			return fmt.Errorf("update the machine %s: %w", n.ID, err)
		}
	}
	for _, b := range data.Boxes {
		old, ok := findBox(base.Boxes, b.ID)
		if !ok || sameBox(old, b) {
			continue
		}
		if _, err := tx.Exec(
			`UPDATE boxes SET name = ?, state = ?, owner_id = ?, fleet_id = ?,
			        node_id = ?, release_node_id = ?
			 WHERE id = ?`,
			b.Name, b.State, b.Owner, b.Fleet, nullString(b.Node),
			nullString(b.Release), b.ID,
		); err != nil {
			return fmt.Errorf("update the sandbox %s: %w", b.ID, err)
		}
	}
	for _, p := range data.Publishes {
		old, ok := findPublish(base.Publishes, p.ID)
		if !ok || samePublish(old, p) {
			continue
		}
		if _, err := tx.Exec(
			`UPDATE publishes SET box_id = ?, port = ?, owner_id = ?, node_id = ?, created_at = ?
			 WHERE id = ?`,
			p.Box, p.Port, p.Owner, nullString(p.Node), p.CreatedAt, p.ID,
		); err != nil {
			return fmt.Errorf("update the publish %s: %w", p.ID, err)
		}
	}
	for _, c := range data.Certificates {
		old, ok := findCertificate(base.Certificates, c.Serial)
		if !ok || sameCertificate(old, c) {
			continue
		}
		if _, err := tx.Exec(
			`UPDATE certificates SET project_id = ?, login = ?, issued_at = ?,
			        expires_at = ?, revoked_at = ?
			 WHERE serial = ?`,
			c.Project, c.Login, c.IssuedAt, c.ExpiresAt, nullString(c.RevokedAt), c.Serial,
		); err != nil {
			return fmt.Errorf("update the certificate %s: %w", c.Serial, err)
		}
	}

	// The members of a fleet, and the events of a sandbox: they are rows
	// of their own, and they are written last.
	for _, f := range data.Fleets {
		old, ok := findFleet(base.Fleets, f.ID)
		if !ok {
			continue
		}
		if err := writeMembers(tx, old, f); err != nil {
			return err
		}
	}
	for _, b := range data.Boxes {
		old, ok := findBox(base.Boxes, b.ID)
		if !ok {
			// A new sandbox: its events have not been written yet.
			if err := writeEvents(tx, b); err != nil {
				return err
			}
			continue
		}
		if sameEvents(old.Events, b.Events) {
			continue
		}
		if err := writeEvents(tx, b); err != nil {
			return err
		}
	}
	return nil
}

// writeConnections writes what changed in the connections table.
//
// The connections are the gateway's: the gateway is the one that sees the
// clients arrive and go. The platform reads them, but it does not write
// them, so it never has to write them back.
func writeConnections(tx *sql.Tx, base, data state) error {
	for _, c := range base.Connections {
		if _, ok := findConnection(data.Connections, c.ID); !ok {
			if _, err := tx.Exec(`DELETE FROM connections WHERE id = ?`, c.ID); err != nil {
				return fmt.Errorf("delete the connection %s: %w", c.ID, err)
			}
		}
	}
	for _, c := range data.Connections {
		old, ok := findConnection(base.Connections, c.ID)
		if !ok {
			if err := insertConnection(tx, c); err != nil {
				return err
			}
			continue
		}
		if sameConnection(old, c) {
			continue
		}
		if _, err := tx.Exec(
			`UPDATE connections SET box_id = ?, box_name = ?, publish_id = ?,
			        project_id = ?, client = ?, since = ?, last_seen = ?, gateway = ?
			 WHERE id = ?`,
			c.Box, c.BoxName, nullString(c.Publish), nullString(c.Project),
			c.Client, c.Since, c.Last, c.Gateway, c.ID,
		); err != nil {
			return fmt.Errorf("update the connection %s: %w", c.ID, err)
		}
	}
	return nil
}

// writeMembers writes the projects that may use a fleet.
//
// A project that has left the fleet loses its row, and a project that has
// joined gets one.
func writeMembers(tx *sql.Tx, old, fleet Fleet) error {
	wanted := map[string]bool{}
	for _, member := range fleet.Members {
		wanted[member] = true
	}
	for _, member := range old.Members {
		if wanted[member] {
			continue
		}
		if _, err := tx.Exec(
			`DELETE FROM fleet_members WHERE fleet_id = ? AND project_id = ?`,
			fleet.ID, member,
		); err != nil {
			return fmt.Errorf("take the project %s out of the fleet %s: %w", member, fleet.ID, err)
		}
	}
	for _, member := range fleet.Members {
		if contains(old.Members, member) {
			continue
		}
		if _, err := tx.Exec(
			`INSERT OR IGNORE INTO fleet_members (fleet_id, project_id) VALUES (?, ?)`,
			fleet.ID, member,
		); err != nil {
			return fmt.Errorf("put the project %s into the fleet %s: %w", member, fleet.ID, err)
		}
	}
	return nil
}

// writeEvents writes what happened to a sandbox.
//
// The events are the history of a sandbox: the state says where it is,
// and these say how it got there. They are numbered, and a sandbox keeps
// the last few — the list is written as a whole, because the numbers
// would move if the old ones were dropped.
func writeEvents(tx *sql.Tx, box Box) error {
	if _, err := tx.Exec(`DELETE FROM box_events WHERE box_id = ?`, box.ID); err != nil {
		return fmt.Errorf("clear the events of the sandbox %s: %w", box.ID, err)
	}
	for i, e := range box.Events {
		if _, err := tx.Exec(
			`INSERT INTO box_events (box_id, seq, at, kind, message) VALUES (?, ?, ?, ?, ?)`,
			box.ID, i, e.At, e.Kind, e.Message,
		); err != nil {
			return fmt.Errorf("write an event of the sandbox %s: %w", box.ID, err)
		}
	}
	return nil
}

// insertProject writes a new project.
func insertProject(tx *sql.Tx, p Project) error {
	_, err := tx.Exec(
		`INSERT INTO projects (id, name, login, public_key, admin, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		p.ID, p.Name, p.Login, p.PublicKey, boolInt(p.Admin), p.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("write the project %s: %w", p.ID, err)
	}
	return nil
}

// insertFleet writes a new fleet.
func insertFleet(tx *sql.Tx, f Fleet) error {
	_, err := tx.Exec(
		`INSERT INTO fleets (id, name, public, seq, created_at, idle_minutes,
		                    cpus, memory_mib, oversubscription_ratio)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		f.ID, f.Name, boolInt(f.Public), f.Seq, f.CreatedAt, f.IdleMinutes,
		f.CPUs, f.MemoryMiB, f.OversubscriptionRatio,
	)
	if err != nil {
		return fmt.Errorf("write the fleet %s: %w", f.ID, err)
	}
	return nil
}

// insertNode writes a new machine.
func insertNode(tx *sql.Tx, n Node) error {
	_, err := tx.Exec(
		`INSERT INTO nodes (id, fleet_id, host, state, last_seen, disconnected_at,
		                    cpus, memory_mib, shared_fs)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		n.ID, n.Fleet, n.Host, n.State, n.LastSeen, nullString(n.DisconnectedAt),
		n.CPUs, n.MemoryMiB, boolInt(n.SharedFS),
	)
	if err != nil {
		return fmt.Errorf("write the machine %s: %w", n.ID, err)
	}
	return nil
}

// insertBox writes a new sandbox.
func insertBox(tx *sql.Tx, b Box) error {
	_, err := tx.Exec(
		`INSERT INTO boxes (id, name, state, owner_id, fleet_id, node_id, release_node_id)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		b.ID, b.Name, b.State, b.Owner, b.Fleet, nullString(b.Node), nullString(b.Release),
	)
	if err != nil {
		return fmt.Errorf("write the sandbox %s: %w", b.ID, err)
	}
	return nil
}

// insertPublish writes a new publish.
func insertPublish(tx *sql.Tx, p Publish) error {
	_, err := tx.Exec(
		`INSERT INTO publishes (id, box_id, port, owner_id, node_id, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		p.ID, p.Box, p.Port, p.Owner, nullString(p.Node), p.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("write the publish %s: %w", p.ID, err)
	}
	return nil
}

// insertCertificate writes a new certificate.
func insertCertificate(tx *sql.Tx, c Certificate) error {
	_, err := tx.Exec(
		`INSERT INTO certificates (serial, project_id, login, issued_at, expires_at, revoked_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		c.Serial, c.Project, c.Login, c.IssuedAt, c.ExpiresAt, nullString(c.RevokedAt),
	)
	if err != nil {
		return fmt.Errorf("write the certificate %s: %w", c.Serial, err)
	}
	return nil
}

// insertConnection writes a new connection.
func insertConnection(tx *sql.Tx, c Connection) error {
	_, err := tx.Exec(
		`INSERT INTO connections (id, box_id, box_name, publish_id, project_id,
		                          client, since, last_seen, gateway)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.Box, c.BoxName, nullString(c.Publish), nullString(c.Project),
		c.Client, c.Since, c.Last, c.Gateway,
	)
	if err != nil {
		return fmt.Errorf("write the connection %s: %w", c.ID, err)
	}
	return nil
}

// cloneState makes a copy of the state that shares nothing with it.
//
// The store keeps two copies: the one it is working on and the one it
// loaded, so that it can tell what it changed. The second one has to be
// a copy and not the same slices — otherwise the two would change
// together and nothing would look changed at all.
func cloneState(s state) state {
	fresh := state{
		Projects:     make([]Project, len(s.Projects)),
		Boxes:        make([]Box, len(s.Boxes)),
		Fleets:       make([]Fleet, len(s.Fleets)),
		Nodes:        make([]Node, len(s.Nodes)),
		Publishes:    make([]Publish, len(s.Publishes)),
		Certificates: make([]Certificate, len(s.Certificates)),
		Connections:  make([]Connection, len(s.Connections)),
	}
	copy(fresh.Projects, s.Projects)
	copy(fresh.Nodes, s.Nodes)
	copy(fresh.Publishes, s.Publishes)
	copy(fresh.Certificates, s.Certificates)
	copy(fresh.Connections, s.Connections)
	for i, f := range s.Fleets {
		f.Members = append([]string{}, f.Members...)
		fresh.Fleets[i] = f
	}
	for i, b := range s.Boxes {
		b.Events = append([]api.Event{}, b.Events...)
		fresh.Boxes[i] = b
	}
	return fresh
}

// boolInt is a boolean as the database keeps it: 1 or 0.
func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// nullString is an empty string as the database keeps it: nothing.
//
// The columns that may be empty are the ones that say "there is none of
// this yet": a machine that is connected has no disconnection time, and a
// sandbox that waits for capacity is on no machine at all.
func nullString(v string) any {
	if v == "" {
		return nil
	}
	return v
}

// findProject looks a project up by id.
func findProject(list []Project, id string) (Project, bool) {
	for _, p := range list {
		if p.ID == id {
			return p, true
		}
	}
	return Project{}, false
}

// findFleet looks a fleet up by id.
func findFleet(list []Fleet, id string) (Fleet, bool) {
	for _, f := range list {
		if f.ID == id {
			return f, true
		}
	}
	return Fleet{}, false
}

// findNode looks a machine up by id.
func findNode(list []Node, id string) (Node, bool) {
	for _, n := range list {
		if n.ID == id {
			return n, true
		}
	}
	return Node{}, false
}

// findBox looks a sandbox up by id.
func findBox(list []Box, id string) (Box, bool) {
	for _, b := range list {
		if b.ID == id {
			return b, true
		}
	}
	return Box{}, false
}

// findPublish looks a publish up by id.
func findPublish(list []Publish, id string) (Publish, bool) {
	for _, p := range list {
		if p.ID == id {
			return p, true
		}
	}
	return Publish{}, false
}

// findCertificate looks a certificate up by serial number.
func findCertificate(list []Certificate, serial string) (Certificate, bool) {
	for _, c := range list {
		if c.Serial == serial {
			return c, true
		}
	}
	return Certificate{}, false
}

// findConnection looks a connection up by id.
func findConnection(list []Connection, id string) (Connection, bool) {
	for _, c := range list {
		if c.ID == id {
			return c, true
		}
	}
	return Connection{}, false
}

// contains says whether the list holds the value.
func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

// sameProject says whether two project rows say the same thing.
func sameProject(a, b Project) bool {
	return a.Name == b.Name && a.Login == b.Login && a.PublicKey == b.PublicKey &&
		a.Admin == b.Admin && a.CreatedAt == b.CreatedAt
}

// sameFleet says whether two fleet rows say the same thing.
//
// The members are not part of it: they are rows of their own, and they
// are written on their own.
func sameFleet(a, b Fleet) bool {
	return a.Name == b.Name && a.Public == b.Public && a.Seq == b.Seq &&
		a.CreatedAt == b.CreatedAt && a.IdleMinutes == b.IdleMinutes &&
		a.CPUs == b.CPUs && a.MemoryMiB == b.MemoryMiB &&
		a.OversubscriptionRatio == b.OversubscriptionRatio
}

// sameNode says whether two machine rows say the same thing.
func sameNode(a, b Node) bool {
	return a.Fleet == b.Fleet && a.Host == b.Host && a.State == b.State &&
		a.LastSeen == b.LastSeen && a.DisconnectedAt == b.DisconnectedAt &&
		a.CPUs == b.CPUs && a.MemoryMiB == b.MemoryMiB && a.SharedFS == b.SharedFS
}

// sameBox says whether two sandbox rows say the same thing.
//
// The events are not part of it: they are rows of their own, and they
// are written on their own.
func sameBox(a, b Box) bool {
	return a.Name == b.Name && a.State == b.State && a.Owner == b.Owner &&
		a.Fleet == b.Fleet && a.Node == b.Node && a.Release == b.Release
}

// samePublish says whether two publish rows say the same thing.
func samePublish(a, b Publish) bool {
	return a.Box == b.Box && a.Port == b.Port && a.Owner == b.Owner &&
		a.Node == b.Node && a.CreatedAt == b.CreatedAt
}

// sameCertificate says whether two certificate rows say the same thing.
func sameCertificate(a, b Certificate) bool {
	return a.Project == b.Project && a.Login == b.Login && a.IssuedAt == b.IssuedAt &&
		a.ExpiresAt == b.ExpiresAt && a.RevokedAt == b.RevokedAt
}

// sameConnection says whether two connection rows say the same thing.
func sameConnection(a, b Connection) bool {
	return a.Box == b.Box && a.BoxName == b.BoxName && a.Publish == b.Publish &&
		a.Project == b.Project && a.Client == b.Client && a.Since == b.Since &&
		a.Last == b.Last && a.Gateway == b.Gateway
}

// sameEvents says whether two lists of events are the same.
func sameEvents(a, b []api.Event) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
