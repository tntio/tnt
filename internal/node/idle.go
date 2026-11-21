package node

import (
	"context"
	"sync"
	"time"
)

// stopTimeout is how long a box may take to go to sleep.
//
// Stopping a box is a matter of asking the runtime to stop a container:
// it should be quick, and a runtime that cannot do it must not hold the
// machine still.
const stopTimeout = 30 * time.Second

// IdleKeeper puts the boxes nobody is using to sleep.
//
// A box that nobody has connected to for a while is stopped: the
// container goes down, and the box's files stay where they are. The next
// connection starts it again — the box is asleep, not gone.
//
// The keeper counts the connections into each box. The last connection
// to close starts the clock; a connection that arrives before the clock
// runs out cancels it.
//
// The length of the clock is the fleet's answer: the platform says how
// long a box of that fleet may sleep, and the machine is told.
type IdleKeeper struct {
	mu sync.Mutex
	// boxes holds what the keeper knows about each box.
	boxes map[string]*idleBox

	// stop puts a box to sleep.
	stop func(ctx context.Context, box string) error
	// logger writes a line to the log.
	logger func(format string, args ...any)
	// asleep is called when a box has gone to sleep. It is told how
	// long the box was idle: that is the reason it is asleep.
	asleep func(box string, timeout time.Duration)
}

// idleBox is what the keeper knows about one box.
type idleBox struct {
	// timeout is how long the box may sit idle.
	timeout time.Duration
	// connections is the number of connections into the box.
	connections int
	// timer is the clock that stops the box when it falls idle.
	timer *time.Timer
}

// NewIdleKeeper returns a keeper that puts boxes to sleep with stop.
//
// logf and asleep may be nil: a keeper without a log says nothing, and
// a keeper without a listener falls asleep quietly.
func NewIdleKeeper(stop func(ctx context.Context, box string) error, logf func(format string, args ...any), asleep func(box string, timeout time.Duration)) *IdleKeeper {
	return &IdleKeeper{
		boxes:  map[string]*idleBox{},
		stop:   stop,
		logger: logf,
		asleep: asleep,
	}
}

// Timeout says how long a box may sit idle.
//
// It is the fleet's answer, and it arrives with the publish: the
// platform tells the machine how long the boxes of that fleet may sleep.
func (k *IdleKeeper) Timeout(box string, timeout time.Duration) {
	if k == nil || box == "" {
		return
	}

	k.mu.Lock()
	defer k.mu.Unlock()

	b := k.boxFor(box)
	b.timeout = timeout

	// A box that is being waited for does not fall asleep.
	if timeout > 0 && b.connections == 0 {
		k.arm(b, box)
	}
}

// Connected says a connection into the box has arrived.
//
// The box is in use: the clock stops.
func (k *IdleKeeper) Connected(box string) {
	if k == nil || box == "" {
		return
	}

	k.mu.Lock()
	defer k.mu.Unlock()

	b := k.boxFor(box)
	b.connections++
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
}

// Disconnected says a connection into the box has gone.
//
// The clock starts again when the last one goes: a box that nobody
// reaches falls asleep after the fleet's idle time.
func (k *IdleKeeper) Disconnected(box string) {
	if k == nil || box == "" {
		return
	}

	k.mu.Lock()
	defer k.mu.Unlock()

	b := k.boxFor(box)
	if b.connections > 0 {
		b.connections--
	}
	if b.connections > 0 {
		return
	}
	if b.timeout > 0 {
		k.arm(b, box)
	}
}

// Forget says the box is no longer this machine's business.
//
// The box has moved to another machine of the fleet: it must not fall
// asleep here, and nobody is watching it here any more.
func (k *IdleKeeper) Forget(box string) {
	if k == nil || box == "" {
		return
	}

	k.mu.Lock()
	defer k.mu.Unlock()

	b, ok := k.boxes[box]
	if !ok {
		return
	}
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	delete(k.boxes, box)
}

// boxFor returns what the keeper knows about a box, making it up if the
// box is new.
//
// The caller holds the lock.
func (k *IdleKeeper) boxFor(box string) *idleBox {
	if b, ok := k.boxes[box]; ok {
		return b
	}
	b := &idleBox{}
	k.boxes[box] = b
	return b
}

// arm starts the clock on a box that is idle.
//
// The caller holds the lock.
func (k *IdleKeeper) arm(b *idleBox, box string) {
	if b.timer != nil {
		b.timer.Stop()
	}
	timeout := b.timeout
	b.timer = time.AfterFunc(timeout, func() {
		k.sleep(box)
	})
}

// sleep puts a box to sleep.
//
// The box is checked again before it is stopped: a connection that
// arrived while the clock was running means the box is in use after all.
func (k *IdleKeeper) sleep(box string) {
	k.mu.Lock()
	b, ok := k.boxes[box]
	if !ok {
		k.mu.Unlock()
		return
	}
	if b.connections > 0 {
		k.mu.Unlock()
		return
	}
	delete(k.boxes, box)
	timeout := b.timeout
	k.mu.Unlock()

	if k.stop != nil {
		ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
		defer cancel()
		if err := k.stop(ctx, box); err != nil {
			k.logf("could not put the box %s to sleep: %v", box, err)
			return
		}
	}
	k.logf("put the box %s to sleep — nobody has used it for %s", box, timeout)
	if k.asleep != nil {
		k.asleep(box, timeout)
	}
}

// logf writes one log line, if logging is on.
func (k *IdleKeeper) logf(format string, args ...any) {
	if k.logger != nil {
		k.logger(format, args...)
	}
}
