package node

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"gitea.com/tnthub/tnt/internal/sandbox"
)

// Gherkin scenario: 箱子删了机器就把箱子收走 (features/boxfleet.feature)
// TestClient_TheMachineTakesTheBoxAwayWhenItIsDeleted is the machine's half of a deleted box.
//
// The platform says so, and the machine takes the box away: its
// container stops and its files go with it.
func TestClient_TheMachineTakesTheBoxAwayWhenItIsDeleted(t *testing.T) {
	stand := sandbox.NewStub()
	defer stand.Close()

	var mu sync.Mutex
	var log bytes.Buffer

	client := &Client{
		Sandbox: stand,
		Logf: func(format string, args ...any) {
			mu.Lock()
			defer mu.Unlock()
			fmt.Fprintf(&log, format+"\n", args...)
		},
	}

	client.removeBox(Message{Type: TypeRemove, BoxID: "box_1a2b3c4d", Box: "web"})

	// The removal runs on its own, so it is waited for.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		got := log.String()
		mu.Unlock()
		if strings.Contains(got, "removed the box web") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	t.Fatalf("the machine did not say it took the box away: %q", log.String())
}

// TestClient_TheMachineStopsTheBoxWhenThePlatformSaysTo is the machine's half.
//
// The platform decides when a box falls asleep: it knows which boxes have
// connections and what has happened to them. The machine carries it out —
// it is the one that has the container — and says what happened.
func TestClient_TheMachineStopsTheBoxWhenThePlatformSaysTo(t *testing.T) {
	stand := sandbox.NewStub()
	defer stand.Close()

	var mu sync.Mutex
	var log bytes.Buffer

	client := &Client{
		Sandbox: stand,
		Logf: func(format string, args ...any) {
			mu.Lock()
			defer mu.Unlock()
			fmt.Fprintf(&log, format+"\n", args...)
		},
	}

	client.sleep(Message{Type: TypeSleep, BoxID: "box_1a2b3c4d", Box: "web", IdleSeconds: 300})

	// The sleep runs on its own, so it is waited for.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		got := log.String()
		mu.Unlock()
		if strings.Contains(got, "put the box web to sleep") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	t.Fatalf("the machine did not put the box to sleep: %q", log.String())
}

// TestClient_DeletingTheBoxDoesNotStallTheControlChannel is about the machine staying alive.
//
// A box takes a moment to stop. The control channel must not wait for
// it: the other boxes are still being served.
func TestClient_DeletingTheBoxDoesNotStallTheControlChannel(t *testing.T) {
	stand := sandbox.NewStub()
	defer stand.Close()

	client := &Client{Sandbox: stand}

	done := make(chan struct{})
	go func() {
		client.removeBox(Message{Type: TypeRemove, BoxID: "box_1a2b3c4d", Box: "web"})
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the removal held the control channel still")
	}
}

type closeRecordingSandbox struct {
	sandbox.Sandbox
	mu      sync.Mutex
	stopped map[string]bool
}

func (s *closeRecordingSandbox) Stop(ctx context.Context, name string) error {
	err := s.Sandbox.Stop(ctx, name)
	s.mu.Lock()
	if err == nil {
		s.stopped[name] = true
	}
	s.mu.Unlock()
	return err
}

func (s *closeRecordingSandbox) wasStopped(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopped[name]
}

type closeRecordingHandle struct {
	boxID   string
	sandbox *closeRecordingSandbox
	mu      sync.Mutex
	closes  int
	stopped bool
}

func (h *closeRecordingHandle) Rootfs() string { return "/mnt/" + h.boxID }

func (h *closeRecordingHandle) Close(context.Context) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closes++
	h.stopped = h.sandbox.wasStopped(h.boxID)
	return nil
}

func (h *closeRecordingHandle) snapshot() (closes int, stopped bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.closes, h.stopped
}

// TestClient_CloseStopsBoxesAndClosesRootBlocks is the shutdown half of the
// box root block lifecycle.
//
// The NBD server for a box root block lives in the node process. If the
// process exits without stopping the box and closing its block, the kernel
// mount stays attached to a dead NBD device and every access returns EIO.
func TestClient_CloseStopsBoxesAndClosesRootBlocks(t *testing.T) {
	stand := sandbox.NewStub()
	defer stand.Close()
	boxes := &closeRecordingSandbox{
		Sandbox: stand,
		stopped: map[string]bool{},
	}
	h1 := &closeRecordingHandle{boxID: "box_a", sandbox: boxes}
	h2 := &closeRecordingHandle{boxID: "box_b", sandbox: boxes}
	client := &Client{
		Sandbox: boxes,
		blockHandles: map[string]BlockHandle{
			"box_a": h1,
			"box_b": h2,
		},
	}

	client.Close()
	for _, h := range []*closeRecordingHandle{h1, h2} {
		closes, stopped := h.snapshot()
		if closes != 1 {
			t.Errorf("block %s closed %d times, want 1", h.boxID, closes)
		}
		if !stopped {
			t.Errorf("block %s was closed before its box was stopped", h.boxID)
		}
	}
	if len(client.blockHandles) != 0 {
		t.Errorf("block handles after Close = %v, want none", client.blockHandles)
	}

	client.Close()
	for _, h := range []*closeRecordingHandle{h1, h2} {
		if closes, _ := h.snapshot(); closes != 1 {
			t.Errorf("block %s closed %d times after second Close, want 1", h.boxID, closes)
		}
	}
}

type countingBlockMounter struct {
	mu      sync.Mutex
	calls   int
	entered chan struct{}
	release chan struct{}
	handle  *closeRecordingHandle
}

func (m *countingBlockMounter) MountRoot(_ context.Context, boxID, _ string, _ BlockStart) (BlockHandle, error) {
	m.mu.Lock()
	m.calls++
	entered, release, handle := m.entered, m.release, m.handle
	m.mu.Unlock()
	if entered != nil {
		close(entered)
	}
	if release != nil {
		<-release
	}
	if handle != nil {
		return handle, nil
	}
	return &closeRecordingHandle{boxID: boxID}, nil
}

func (m *countingBlockMounter) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

func TestClient_CloseRefusesNewRootBlocks(t *testing.T) {
	stand := sandbox.NewStub()
	defer stand.Close()
	mounter := &countingBlockMounter{}
	client := &Client{
		Sandbox:      stand,
		BlockMounter: mounter,
		FleetDir:     t.TempDir(),
	}
	client.Close()

	_, err := client.mountBlock(context.Background(), Message{
		Type: TypeStart, BoxID: "box_a", Box: "a", BlockID: "blk_a",
		BlockName: "a", BlockFS: "ext4", BlockSize: 1 << 30,
		BlockWriter: "box:box_a", BlockTicket: "tkt_a",
	})
	if err == nil || !strings.Contains(err.Error(), "shutting down") {
		t.Fatalf("mountBlock after Close error = %v, want shutting down", err)
	}
	if mounter.callCount() != 0 {
		t.Fatalf("mounter called %d times after Close, want 0", mounter.callCount())
	}
}

func TestClient_CloseWaitsForInFlightRootBlock(t *testing.T) {
	stand := sandbox.NewStub()
	defer stand.Close()
	boxes := &closeRecordingSandbox{
		Sandbox: stand,
		stopped: map[string]bool{},
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	h := &closeRecordingHandle{boxID: "box_a", sandbox: boxes}
	mounter := &countingBlockMounter{entered: entered, release: release, handle: h}
	client := &Client{
		Sandbox:      boxes,
		BlockMounter: mounter,
		FleetDir:     t.TempDir(),
	}

	mountDone := make(chan error, 1)
	go func() {
		_, err := client.mountBlock(context.Background(), Message{
			Type: TypeStart, BoxID: "box_a", Box: "a", BlockID: "blk_a",
			BlockName: "a", BlockFS: "ext4", BlockSize: 1 << 30,
			BlockWriter: "box:box_a", BlockTicket: "tkt_a",
		})
		mountDone <- err
	}()
	<-entered

	closeDone := make(chan struct{})
	go func() {
		client.Close()
		close(closeDone)
	}()
	select {
	case <-closeDone:
		t.Fatal("Close returned before the in-flight root block was closed")
	case <-time.After(50 * time.Millisecond):
	}

	close(release)
	select {
	case err := <-mountDone:
		if err == nil || !strings.Contains(err.Error(), "shutting down") {
			t.Fatalf("in-flight mount error = %v, want shutting down", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("in-flight mount did not return")
	}
	select {
	case <-closeDone:
	case <-time.After(3 * time.Second):
		t.Fatal("Close did not return after the in-flight mount finished")
	}

	closes, stopped := h.snapshot()
	if closes != 1 {
		t.Errorf("in-flight block closed %d times, want 1", closes)
	}
	if !stopped {
		t.Error("in-flight block was closed before its box was stopped")
	}
}
