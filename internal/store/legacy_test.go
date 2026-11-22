package store

// The old state file.
//
// The platform kept its data in one JSON file before it had a database.
// The file is read once — when the database is still empty — so that a
// platform that has not moved yet does not lose anything on the way.

import (
	"os"
	"path/filepath"
	"testing"
)

// writeLegacyState writes an old state file next to the database.
//
// It is the file the platform used to keep: the same records, in the same
// shape, as JSON.
func writeLegacyState(t *testing.T, dir string) string {
	t.Helper()

	raw := `{
  "projects": [
    {"id": "prj_OLD000001", "name": "old", "login": "joshua",
     "public_key": "FaHn7mAXbqdNlg96f9CIwU5cc9b6S4NRRGoq7Avxmlg",
     "admin": true, "created_at": "2026-01-01T00:00:00Z"}
  ],
  "boxes": [
    {"id": "box_OLD00001", "name": "web", "state": "running",
     "owner": "prj_OLD000001", "fleet": "flt_OLD000001", "node": "nod_OLD000001",
     "events": [{"at": "2026-01-01T00:00:00Z", "kind": "created",
                 "message": "the box was created"}]}
  ],
  "fleets": [
    {"id": "flt_OLD000001", "name": "team", "public": false,
     "members": ["prj_OLD000001"], "seq": 1, "created_at": "2026-01-01T00:00:00Z",
     "idle_minutes": 0, "cpus": 0, "memory_mib": 0, "oversubscription_ratio": 0}
  ],
  "nodes": [
    {"id": "nod_OLD000001", "fleet": "flt_OLD000001", "host": "old-host",
     "state": "ready", "last_seen": "2026-01-01T00:00:00Z", "cpus": 0,
     "memory_mib": 0, "shared_fs": false}
  ],
  "publishes": [],
  "certificates": [],
  "connections": []
}`
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatalf("write the old state file: %v", err)
	}
	return path
}

// TestImportLegacy_旧状态文件读进数据库 is the move.
//
// The file is read into the database, and everything in it is there:
// the project, the fleet, the machine, the sandbox and the sandbox's
// history.
func TestImportLegacy_旧状态文件读进数据库(t *testing.T) {
	dir := t.TempDir()
	writeLegacyState(t, dir)

	s := NewStore(filepath.Join(dir, "state.db"))

	project, ok := s.ProjectByID("prj_OLD000001")
	if !ok {
		t.Fatal("the project of the old state file is not in the database")
	}
	if project.Name != "old" || !project.Admin {
		t.Errorf("the project is %+v, want the old one, and an administrator", project)
	}

	fleets := s.AllFleets()
	if len(fleets) != 1 || fleets[0].Name != "team" {
		t.Fatalf("the database holds %d fleet(s), want the old one: %+v", len(fleets), fleets)
	}
	if len(fleets[0].Members) != 1 || fleets[0].Members[0] != "prj_OLD000001" {
		t.Errorf("the fleet's members are %v, want the old project", fleets[0].Members)
	}

	nodes := s.AllNodes()
	if len(nodes) != 1 || nodes[0].Host != "old-host" {
		t.Errorf("the database holds %d machine(s), want the old one: %+v", len(nodes), nodes)
	}

	boxes := s.AllBoxes()
	if len(boxes) != 1 || boxes[0].Name != "web" || boxes[0].State != "running" {
		t.Fatalf("the database holds %d box(es), want the old one: %+v", len(boxes), boxes)
	}
	if len(boxes[0].Events) != 1 {
		t.Errorf("the box has %d event(s), want the old one", len(boxes[0].Events))
	}

	// The file is left where it is: it is the operator's file.
	if _, err := os.Stat(filepath.Join(dir, "state.json")); err != nil {
		t.Errorf("the old state file is gone: %v", err)
	}
}

// TestImportLegacy_数据库里有东西就不读 is the other side.
//
// The database is the truth. A file that is still lying around does not
// change that.
func TestImportLegacy_数据库里有东西就不读(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")

	// The database has a project of its own already.
	s := NewStore(path)
	ensureProject(t, s, "new")

	// Now the old file turns up.
	writeLegacyState(t, dir)

	// The store is opened again: the old file is not read.
	again := NewStore(path)
	if _, ok := again.ProjectByID("prj_OLD000001"); ok {
		t.Error("the old state file was read into a database that had data of its own")
	}
}

// TestImportLegacy_没有旧文件也没事 is the ordinary case.
//
// A database that has never seen a state file is a database that works.
func TestImportLegacy_没有旧文件也没事(t *testing.T) {
	s := NewStore(filepath.Join(t.TempDir(), "state.db"))
	if s.db == nil {
		t.Fatal("the database did not open")
	}
	if len(s.AllFleets()) != 0 {
		t.Error("there are fleets in a database that was never written to")
	}
}
