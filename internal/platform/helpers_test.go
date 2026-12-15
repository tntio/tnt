package platform

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gitea.com/tnthub/tnt/internal/blockstore"
	"gitea.com/tnthub/tnt/internal/sign"
	"gitea.com/tnthub/tnt/internal/store"
)

// testProject is a project a test speaks for: its id and the key that
// signs its requests.
//
// The private key never reaches the platform's store — only the public
// half does — so the tests keep it next to the database, where the
// helpers can find it.
type testProject struct {
	id  string
	key sign.Keypair
}

// testKeys are the projects a test made, by name.
//
// The file holds the private key in text: the platform's store only ever
// sees the public half, so the tests have to keep the other half
// somewhere themselves.
type testKeys map[string]testKey

// testKey is one project's key, as it is written down.
type testKey struct {
	ID         string `json:"id"`
	PrivateKey string `json:"private_key"`
}

// testKeysPath is where the keys live: next to the database they
// belong to, so that two tests never share them.
func testKeysPath(statePath string) string {
	return statePath + ".keys.json"
}

// saveTestProject remembers a project and its key.
func saveTestProject(t *testing.T, statePath, name string, p testProject) {
	t.Helper()

	keys := testKeys{}
	if raw, err := os.ReadFile(testKeysPath(statePath)); err == nil {
		if err := json.Unmarshal(raw, &keys); err != nil {
			t.Fatalf("parse the test keys: %v", err)
		}
	}
	keys[name] = testKey{
		ID:         p.id,
		PrivateKey: base64.RawURLEncoding.EncodeToString(p.key.Seed()),
	}
	raw, err := json.MarshalIndent(keys, "", "  ")
	if err != nil {
		t.Fatalf("encode the test keys: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(testKeysPath(statePath)), 0o700); err != nil {
		t.Fatalf("create the test key directory: %v", err)
	}
	if err := os.WriteFile(testKeysPath(statePath), raw, 0o600); err != nil {
		t.Fatalf("write the test keys: %v", err)
	}
}

// loadTestProject returns the project with that name.
func loadTestProject(t *testing.T, statePath, name string) testProject {
	t.Helper()

	raw, err := os.ReadFile(testKeysPath(statePath))
	if err != nil {
		t.Fatalf("there is no project named %q: %v", name, err)
	}
	var keys testKeys
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatalf("parse the test keys: %v", err)
	}
	k, ok := keys[name]
	if !ok {
		t.Fatalf("there is no project named %q", name)
	}
	seed, err := base64.RawURLEncoding.DecodeString(k.PrivateKey)
	if err != nil {
		t.Fatalf("decode the key of %q: %v", name, err)
	}
	return testProject{id: k.ID, key: sign.FromSeed(seed)}
}

// newTestProject makes a project in the store and remembers its key.
//
// The same name always means the same project: a test that asks for it
// twice gets the one it made the first time.
func newTestProject(t *testing.T, db *store.Store, name string) testProject {
	t.Helper()

	if p, ok := tryLoadTestProject(db.Path(), name); ok {
		return p
	}

	key, err := sign.Generate()
	if err != nil {
		t.Fatalf("generate a key: %v", err)
	}
	p, err := db.CreateProject(context.Background(), name, key.PublicKeyBase64(), "")
	if err != nil {
		t.Fatalf("create the project %s: %v", name, err)
	}
	project := testProject{id: p.ID, key: key}
	saveTestProject(t, db.Path(), name, project)
	if p.System {
		seedTestRootfsAt(t, db.Path(), p.ID)
	}
	return project
}

func seedTestRootfsAt(t *testing.T, statePath, projectID string) {
	t.Helper()
	bs, err := blockstore.Open(statePath)
	if err != nil {
		t.Fatalf("open blockstore: %v", err)
	}
	defer bs.Close()
	if existing, err := bs.PublicByName(context.Background(), "rootfs"); err == nil && len(existing) > 0 {
		return
	}
	b, err := bs.Create(context.Background(), projectID, "rootfs", 10<<30, "ext4")
	if err != nil {
		t.Fatalf("create rootfs block: %v", err)
	}
	if _, err := bs.SetPublic(context.Background(), projectID, true, b.ID, true); err != nil {
		t.Fatalf("publish rootfs block: %v", err)
	}
	manifest := `{"size":10737418240,"fs":"ext4","extents":[]}`
	if _, err := bs.DB().Exec(`UPDATE blocks SET head_manifest_key = 'seed:rootfs' WHERE id = ?`, b.ID); err != nil {
		t.Fatalf("seed rootfs head: %v", err)
	}
	if _, err := bs.DB().Exec(`INSERT OR IGNORE INTO block_manifests (key, block_id, size, sha256, created_at) VALUES ('seed:rootfs', ?, ?, '', ?)`, b.ID, len(manifest), time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatalf("seed rootfs manifest: %v", err)
	}
	if _, err := bs.DB().Exec(`INSERT OR IGNORE INTO block_manifest_chunks (manifest_key, chunk_index, data) VALUES ('seed:rootfs', 0, ?)`, []byte(manifest)); err != nil {
		t.Fatalf("seed rootfs manifest chunk: %v", err)
	}
}

// tryLoadTestProject returns the project with that name, if the test
// made one already.
func tryLoadTestProject(statePath, name string) (testProject, bool) {
	raw, err := os.ReadFile(testKeysPath(statePath))
	if err != nil {
		return testProject{}, false
	}
	var keys testKeys
	if err := json.Unmarshal(raw, &keys); err != nil {
		return testProject{}, false
	}
	k, ok := keys[name]
	if !ok {
		return testProject{}, false
	}
	seed, err := base64.RawURLEncoding.DecodeString(k.PrivateKey)
	if err != nil {
		return testProject{}, false
	}
	return testProject{id: k.ID, key: sign.FromSeed(seed)}, true
}

// testBackend returns a backend for a project, making the project if the
// store does not have it yet.
func testBackend(t *testing.T, db *store.Store, name string) *store.Backend {
	t.Helper()
	project := loadTestProject(t, db.Path(), name)
	return store.NewBackend(db, project.id)
}
