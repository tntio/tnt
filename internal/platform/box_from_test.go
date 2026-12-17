package platform

import (
	"context"
	"net/http"
	"testing"

	"gitea.com/tnthub/tnt/internal/api"
)

func allowFleet(t *testing.T, srv *Server, fleetName, projectID string) {
	t.Helper()
	var fleetID string
	if err := srv.blocks.DB().QueryRow(`SELECT id FROM fleets WHERE name = ?`, fleetName).Scan(&fleetID); err != nil {
		t.Fatalf("find fleet %s: %v", fleetName, err)
	}
	if _, err := srv.blocks.DB().Exec(`INSERT INTO fleet_members (fleet_id, project_id) VALUES (?, ?)`, fleetID, projectID); err != nil {
		t.Fatalf("add project to fleet: %v", err)
	}
}

func TestCreateBoxFromBlockForksAndBinds(t *testing.T) {
	srv, _ := newTestServer(t)
	project := newProject(t, srv)
	newFleet(t, srv, project, "pool")
	p := loadTestProject(t, srv.store.DSN(), project)
	ctx := context.Background()

	src, err := srv.blocks.Create(ctx, p.id, "base", 1<<20, api.BlockFSXFS)
	if err != nil {
		t.Fatalf("create source block: %v", err)
	}
	if _, err := srv.blocks.DB().Exec(`UPDATE blocks SET head_manifest_key = 'seed:base' WHERE id = ?`, src.ID); err != nil {
		t.Fatalf("seed source head: %v", err)
	}

	code, out := do(t, srv, http.MethodPost, "/api/v1/boxes", project,
		jsonBody(t, map[string]string{"name": "web", "from": src.ID}))
	if code != http.StatusCreated {
		t.Fatalf("create box from block: status %d body %v", code, out)
	}
	boxID, _ := out["id"].(string)
	if boxID == "" {
		t.Fatalf("create box from block: no box id in %v", out)
	}

	var rootID string
	if err := srv.blocks.DB().QueryRow(`SELECT id FROM blocks WHERE box_id = ?`, boxID).Scan(&rootID); err != nil {
		t.Fatalf("find root block of box: %v", err)
	}
	root, err := srv.blocks.Get(ctx, rootID)
	if err != nil {
		t.Fatalf("get root block: %v", err)
	}
	if root.ID == src.ID {
		t.Fatal("the source block was bound directly instead of forked")
	}
	if root.Name != "web" || root.ProjectID != p.id || root.ParentID != src.ID {
		t.Errorf("root block = %+v, want name=web project=%s parent=%s", root, p.id, src.ID)
	}
	if root.FS != api.BlockFSXFS || root.SizeBytes != 1<<20 {
		t.Errorf("root fs=%s size=%d, want %s %d", root.FS, root.SizeBytes, api.BlockFSXFS, int64(1<<20))
	}
	if root.HeadManifestKey != "seed:base" {
		t.Errorf("root head = %q, want seed:base", root.HeadManifestKey)
	}

	source, err := srv.blocks.Get(ctx, src.ID)
	if err != nil {
		t.Fatalf("get source block: %v", err)
	}
	if source.BoxID != "" || source.ParentID != "" {
		t.Errorf("source block changed after fork: %+v", source)
	}
}

func TestCreateBoxFromPublicBlock(t *testing.T) {
	srv, _ := newTestServer(t)
	owner := newProject(t, srv)
	requester := newProject(t, srv)
	newFleet(t, srv, owner, "pool")
	ownerP := loadTestProject(t, srv.store.DSN(), owner)
	requesterP := loadTestProject(t, srv.store.DSN(), requester)
	ctx := context.Background()
	allowFleet(t, srv, "pool", requesterP.id)

	src, err := srv.blocks.Create(ctx, ownerP.id, "ubuntu", 1<<20, api.BlockFSExt4)
	if err != nil {
		t.Fatalf("create source block: %v", err)
	}
	if _, err := srv.blocks.SetPublic(ctx, ownerP.id, true, src.ID, true); err != nil {
		t.Fatalf("publish source block: %v", err)
	}

	code, out := do(t, srv, http.MethodPost, "/api/v1/boxes", requester,
		jsonBody(t, map[string]string{"name": "web", "from": src.ID}))
	if code != http.StatusCreated {
		t.Fatalf("create box from public block: status %d body %v", code, out)
	}
	boxID, _ := out["id"].(string)
	var rootID string
	if err := srv.blocks.DB().QueryRow(`SELECT id FROM blocks WHERE box_id = ?`, boxID).Scan(&rootID); err != nil {
		t.Fatalf("find root block of box: %v", err)
	}
	root, err := srv.blocks.Get(ctx, rootID)
	if err != nil {
		t.Fatalf("get root block: %v", err)
	}
	if root.ProjectID != requesterP.id || root.ParentID != src.ID || root.Public {
		t.Errorf("root block = %+v, want private fork of %s owned by %s", root, src.ID, requesterP.id)
	}
}

func TestCreateBoxFromDefaultsOnTheClient(t *testing.T) {
	srv, _ := newTestServer(t)
	project := newProject(t, srv)
	newFleet(t, srv, project, "pool")
	ctx := context.Background()
	p := loadTestProject(t, srv.store.DSN(), project)
	rootfs, err := srv.blocks.PublicByName(ctx, "rootfs")
	if err != nil || len(rootfs) == 0 {
		t.Fatalf("find public rootfs: %v (%d)", err, len(rootfs))
	}

	// The default is sent as from=rootfs and resolved by name.
	code, out := do(t, srv, http.MethodPost, "/api/v1/boxes", project,
		jsonBody(t, map[string]string{"name": "web", "from": "rootfs"}))
	if code != http.StatusCreated {
		t.Fatalf("create box from rootfs: status %d body %v", code, out)
	}
	boxID, _ := out["id"].(string)
	var rootID string
	if err := srv.blocks.DB().QueryRow(`SELECT id FROM blocks WHERE box_id = ?`, boxID).Scan(&rootID); err != nil {
		t.Fatalf("find root block: %v", err)
	}
	root, err := srv.blocks.Get(ctx, rootID)
	if err != nil {
		t.Fatalf("get root block: %v", err)
	}
	if root.ParentID != rootfs[0].ID || root.ProjectID != p.id {
		t.Errorf("root = %+v, want fork of %s by %s", root, rootfs[0].ID, p.id)
	}
}

func TestCreateBoxFromNamePrefersOwnBlock(t *testing.T) {
	srv, _ := newTestServer(t)
	owner := newProject(t, srv)
	requester := newProject(t, srv)
	newFleet(t, srv, owner, "pool")
	ownerP := loadTestProject(t, srv.store.DSN(), owner)
	requesterP := loadTestProject(t, srv.store.DSN(), requester)
	ctx := context.Background()
	allowFleet(t, srv, "pool", requesterP.id)

	pub, err := srv.blocks.Create(ctx, ownerP.id, "ubuntu", 1<<20, api.BlockFSExt4)
	if err != nil {
		t.Fatalf("create public block: %v", err)
	}
	if _, err := srv.blocks.SetPublic(ctx, ownerP.id, true, pub.ID, true); err != nil {
		t.Fatalf("publish block: %v", err)
	}
	own, err := srv.blocks.Create(ctx, requesterP.id, "ubuntu", 2<<20, api.BlockFSXFS)
	if err != nil {
		t.Fatalf("create own block: %v", err)
	}

	code, out := do(t, srv, http.MethodPost, "/api/v1/boxes", requester,
		jsonBody(t, map[string]string{"name": "web", "from": "ubuntu"}))
	if code != http.StatusCreated {
		t.Fatalf("create box from own block: status %d body %v", code, out)
	}
	boxID, _ := out["id"].(string)
	var rootID string
	if err := srv.blocks.DB().QueryRow(`SELECT id FROM blocks WHERE box_id = ?`, boxID).Scan(&rootID); err != nil {
		t.Fatalf("find root block: %v", err)
	}
	root, err := srv.blocks.Get(ctx, rootID)
	if err != nil {
		t.Fatalf("get root block: %v", err)
	}
	if root.ParentID != own.ID || root.FS != api.BlockFSXFS || root.SizeBytes != 2<<20 {
		t.Errorf("root = %+v, want fork of own block %s", root, own.ID)
	}
}

func TestCreateBoxFromBlockRejectsInvalidRequests(t *testing.T) {
	srv, _ := newTestServer(t)
	owner := newProject(t, srv)
	requester := newProject(t, srv)
	newFleet(t, srv, owner, "pool")
	ownerP := loadTestProject(t, srv.store.DSN(), owner)
	requesterP := loadTestProject(t, srv.store.DSN(), requester)
	ctx := context.Background()
	allowFleet(t, srv, "pool", requesterP.id)

	priv, err := srv.blocks.Create(ctx, ownerP.id, "theirs", 1<<20, api.BlockFSExt4)
	if err != nil {
		t.Fatalf("create private block: %v", err)
	}
	own := createBlockAPI(t, srv, requester, "mine")

	code, out := do(t, srv, http.MethodPost, "/api/v1/boxes", requester,
		jsonBody(t, map[string]string{"name": "none"}))
	if code != http.StatusBadRequest || errorCode(out) != api.CodeBadRequest {
		t.Fatalf("neither block nor from: status %d body %v, want 400 bad_request", code, out)
	}

	code, out = do(t, srv, http.MethodPost, "/api/v1/boxes", requester,
		jsonBody(t, map[string]string{"name": "both", "block": own, "from": own}))
	if code != http.StatusBadRequest || errorCode(out) != api.CodeBadRequest {
		t.Fatalf("both block and from: status %d body %v, want 400 bad_request", code, out)
	}

	code, out = do(t, srv, http.MethodPost, "/api/v1/boxes", requester,
		jsonBody(t, map[string]string{"name": "foreign", "from": priv.ID}))
	if code != http.StatusNotFound || errorCode(out) != api.CodeBlockNotFound {
		t.Fatalf("from foreign private block: status %d body %v, want 404 block_not_found", code, out)
	}

	code, out = do(t, srv, http.MethodPost, "/api/v1/boxes", requester,
		jsonBody(t, map[string]string{"name": "ghost", "from": "blk_missing"}))
	if code != http.StatusNotFound || errorCode(out) != api.CodeBlockNotFound {
		t.Fatalf("from missing block: status %d body %v, want 404 block_not_found", code, out)
	}
}
