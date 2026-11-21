package node

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestIdleKeeper_没人用了就睡着 is the sleep itself.
//
// The last connection into a box goes, the fleet's idle time passes,
// and the box is put to sleep.
func TestIdleKeeper_没人用了就睡着(t *testing.T) {
	slept := make(chan string, 1)
	keeper := NewIdleKeeper(func(_ context.Context, box string) error {
		slept <- box
		return nil
	}, nil, nil)

	keeper.Timeout("box_1", 50*time.Millisecond)
	keeper.Connected("box_1")
	keeper.Disconnected("box_1")

	select {
	case box := <-slept:
		if box != "box_1" {
			t.Errorf("the box %q fell asleep, want box_1", box)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the box did not fall asleep")
	}
}

// TestIdleKeeper_有人来了就不睡 is the other half.
//
// Somebody comes back before the clock runs out: the box stays awake.
func TestIdleKeeper_有人来了就不睡(t *testing.T) {
	slept := make(chan string, 1)
	keeper := NewIdleKeeper(func(_ context.Context, box string) error {
		slept <- box
		return nil
	}, nil, nil)

	keeper.Timeout("box_1", 150*time.Millisecond)
	keeper.Connected("box_1")
	keeper.Disconnected("box_1")

	// Somebody comes back while the clock is running.
	time.Sleep(40 * time.Millisecond)
	keeper.Connected("box_1")

	select {
	case box := <-slept:
		t.Fatalf("the box %q fell asleep while somebody was in it", box)
	case <-time.After(300 * time.Millisecond):
	}
}

// TestIdleKeeper_机群说不睡就不睡 is the fleet's answer.
//
// A fleet that says nothing about idleness has boxes that never sleep.
func TestIdleKeeper_机群说不睡就不睡(t *testing.T) {
	slept := make(chan string, 1)
	keeper := NewIdleKeeper(func(_ context.Context, box string) error {
		slept <- box
		return nil
	}, nil, nil)

	keeper.Timeout("box_1", 0)
	keeper.Connected("box_1")
	keeper.Disconnected("box_1")

	select {
	case box := <-slept:
		t.Fatalf("the box %q fell asleep, but the fleet said it never sleeps", box)
	case <-time.After(200 * time.Millisecond):
	}
}

// TestIdleKeeper_睡着了要说一声 is the machine telling the platform.
//
// The platform has to know that a box went to sleep: a sleeping box is
// a box that has to be woken.
func TestIdleKeeper_睡着了要说一声(t *testing.T) {
	asleep := make(chan string, 1)
	keeper := NewIdleKeeper(func(_ context.Context, box string) error {
		return nil
	}, nil, func(box string, _ time.Duration) {
		asleep <- box
	})

	keeper.Timeout("box_1", 30*time.Millisecond)
	keeper.Connected("box_1")
	keeper.Disconnected("box_1")

	select {
	case box := <-asleep:
		if box != "box_1" {
			t.Errorf("the machine said %q fell asleep, want box_1", box)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the machine did not say the box fell asleep")
	}
}

// TestIdleKeeper_停不下来要说清楚 is the failure.
//
// A runtime that cannot stop the box says so: the machine does not
// pretend the box is asleep.
func TestIdleKeeper_停不下来要说清楚(t *testing.T) {
	log := &safeLog{}
	keeper := NewIdleKeeper(func(_ context.Context, box string) error {
		return context.DeadlineExceeded
	}, func(format string, args ...any) {
		log.write(format, args...)
	}, nil)

	keeper.Timeout("box_1", 20*time.Millisecond)
	keeper.Connected("box_1")
	keeper.Disconnected("box_1")

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(log.String(), "could not put the box") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the machine did not say the box could not be put to sleep: %q", log.String())
}

// safeLog is a log the machine and the test can both write to.
type safeLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *safeLog) write(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintf(&l.b, format+"\n", args...)
}

func (l *safeLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}
