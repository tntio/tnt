package platform

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"tnthub.com/tnt/internal/sign"
	"tnthub.com/tnt/internal/store"
)

// testProject is a project a test speaks for: its id and the key that
// signs its requests.
//
// The private key never reaches the platform's store — only the public
// half does — so the tests keep it next to the state file, where the
// helpers can find it.
type testProject struct {
	id    string
	login string
	key   sign.Keypair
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
	Login      string `json:"login"`
	PrivateKey string `json:"private_key"`
}

// testKeysPath is where the keys live: next to the state file they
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
		Login:      p.login,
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
	return testProject{id: k.ID, login: k.Login, key: sign.FromSeed(seed)}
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
	project := testProject{id: p.ID, login: p.Login, key: key}
	saveTestProject(t, db.Path(), name, project)
	return project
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
	return testProject{id: k.ID, login: k.Login, key: sign.FromSeed(seed)}, true
}

// testBackend returns a backend for a project, making the project if the
// store does not have it yet.
func testBackend(t *testing.T, db *store.Store, name string) *store.Backend {
	t.Helper()
	project := loadTestProject(t, db.Path(), name)
	return store.NewBackend(db, project.id)
}
