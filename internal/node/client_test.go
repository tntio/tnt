package node

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"tnthub.com/tnt/internal/sandbox"
)

// TestClient_删箱子机器把箱子收走 is the machine's half of a deleted box.
//
// The platform says so, and the machine takes the box away: its
// container stops and its files go with it.
func TestClient_删箱子机器把箱子收走(t *testing.T) {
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

// TestClient_平台说睡觉机器就把箱子停下 is the machine's half.
//
// The platform decides when a box falls asleep: it knows which boxes have
// connections and what has happened to them. The machine carries it out —
// it is the one that has the container — and says what happened.
func TestClient_平台说睡觉机器就把箱子停下(t *testing.T) {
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

// TestClient_删箱子不会卡住控制通道 is about the machine staying alive.
//
// A box takes a moment to stop. The control channel must not wait for
// it: the other boxes are still being served.
func TestClient_删箱子不会卡住控制通道(t *testing.T) {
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
