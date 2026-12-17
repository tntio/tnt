package platform

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/blockstore"
	"gitea.com/tnthub/tnt/internal/node"
	"gitea.com/tnthub/tnt/internal/sandbox"
	"gitea.com/tnthub/tnt/internal/store"
)

// leaseCheckingMounter mounts a fake root block and records what the block
// metadata looked like when the node closed it during box removal.
type leaseCheckingMounter struct {
	blocks blockstore.Metadata
	rootfs string

	mu                sync.Mutex
	boxID             string
	blockID           string
	closed            bool
	boundDuringClose  bool
	writerDuringClose bool
}

func (m *leaseCheckingMounter) MountRoot(_ context.Context, boxID, _ string, spec node.BlockStart) (node.BlockHandle, error) {
	m.mu.Lock()
	m.boxID = boxID
	m.blockID = spec.ID
	m.mu.Unlock()
	return &leaseCheckingHandle{m: m}, nil
}

func (m *leaseCheckingMounter) snapshot() (closed, bound, writer bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closed, m.boundDuringClose, m.writerDuringClose
}

type leaseCheckingHandle struct{ m *leaseCheckingMounter }

func (h *leaseCheckingHandle) Rootfs() string { return h.m.rootfs }

func (h *leaseCheckingHandle) Close(ctx context.Context) error {
	h.m.mu.Lock()
	boxID, blockID := h.m.boxID, h.m.blockID
	h.m.mu.Unlock()
	b, err := h.m.blocks.Get(ctx, blockID)
	if err != nil {
		return err
	}
	h.m.mu.Lock()
	h.m.closed = true
	h.m.boundDuringClose = b.BoxID == boxID
	h.m.writerDuringClose = b.WriterID == "box:"+boxID && b.Ticket != ""
	h.m.mu.Unlock()
	return nil
}

func startMachineWithMounter(t *testing.T, srv *Server, ts *httptest.Server, token, fleet, host string, boxes sandbox.Sandbox, mounter node.BlockMounter) {
	t.Helper()

	url, err := node.ControlURL(ts.URL)
	if err != nil {
		t.Fatalf("the control URL: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	project := loadTestProject(t, srv.store.DSN(), token)
	client := &node.Client{
		URL:          url,
		Project:      project.id,
		Key:          &project.key,
		Publisher:    node.NewPublisher(nil),
		Sandbox:      boxes,
		BlockMounter: mounter,
		FleetDir:     t.TempDir(),
		Fleet:        fleet,
		Host:         host,
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		client.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		client.Close()
		<-done
		waitOffline(t, srv, host)
	})
}

// TestDeleteBox_FinishesRootBlockBeforeUnbinding is the deletion order.
//
// A running box's root block must finish its final checkpoint and release
// its writer before the platform unbinds the block and deletes the box:
// the final checkpoint needs the binding and the writer lease to still be
// there.
func TestDeleteBox_FinishesRootBlockBeforeUnbinding(t *testing.T) {
	srv, ts, statePath := startHub(t)
	stand := &countingSandbox{}
	mounter := &leaseCheckingMounter{
		blocks: srv.blocks,
		rootfs: t.TempDir(),
	}
	startMachineWithMounter(t, srv, ts, "tok_abc", "team", "web-01", stand, mounter)
	waitNodeState(t, statePath, "team", "web-01", store.NodeStateReady)

	code, out := do(t, srv, http.MethodPost, "/api/v1/boxes", "tok_abc", `{"name":"web","from":"rootfs"}`)
	if code != http.StatusCreated {
		t.Fatalf("create box: status = %d, want 201\nbody: %v", code, out)
	}
	boxID, _ := out["id"].(string)
	if boxID == "" {
		t.Fatalf("the box has no id: %v", out)
	}
	waitBoxState(t, statePath, boxID, api.BoxStateRunning)

	code, out = do(t, srv, http.MethodDelete, "/api/v1/boxes/"+boxID, "tok_abc", "")
	if code != http.StatusOK {
		t.Fatalf("delete box: status = %d, want 200\nbody: %v", code, out)
	}

	closed, bound, writer := mounter.snapshot()
	if !closed {
		t.Fatal("the box delete returned before the node closed the root block")
	}
	if !bound {
		t.Error("the block was unbound before the node's final checkpoint")
	}
	if !writer {
		t.Error("the block's writer lease was released before the node's final checkpoint")
	}

	mounter.mu.Lock()
	blockID := mounter.blockID
	mounter.mu.Unlock()
	b, err := srv.blocks.Get(context.Background(), blockID)
	if err != nil {
		t.Fatalf("get block: %v", err)
	}
	if b.BoxID != "" || b.State != api.BlockStateDetached || b.WriterID != "" {
		t.Errorf("block after delete = %+v, want detached and unbound", b)
	}
}
