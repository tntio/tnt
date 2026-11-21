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
// A box sleeps when **nobody is connected to it and nothing has happened
// to it for as long as the fleet allows**. The clock runs from the last
// thing that happened — the box came up, it failed, it went to sleep —
// not from the moment the last client left: a box that was used a minute
// ago has not been idle for five minutes.
//
// A box with no events at all is asleep too. There is nothing running
// behind it, so there is nothing to keep awake.
//
// The keeper counts the connections into each box and is told when
// something happens to one.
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
	// lastEvent is when something last happened to the box.
	//
	// It is what the clock runs from: a box that was used a minute ago
	// has not been idle for five minutes.
	lastEvent time.Time
	// slept says the keeper has put the box to sleep. It is not news
	// again until somebody uses the box.
	slept bool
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
//
// It does not start the clock. The clock runs from the last thing that
// happened to the box, and that is not known yet: the machine is about
// to start the box and to say so.
func (k *IdleKeeper) Timeout(box string, timeout time.Duration) {
	if k == nil || box == "" {
		return
	}

	k.mu.Lock()
	defer k.mu.Unlock()

	k.boxFor(box).timeout = timeout
}

// Event says that something happened to a box.
//
// It is what the machine reports when a box comes up, when it could not
// be started, and when it goes to sleep. The clock runs from here: a box
// that just came up is not a box that has been idle for an hour.
func (k *IdleKeeper) Event(box string) {
	if k == nil || box == "" {
		return
	}

	k.mu.Lock()
	defer k.mu.Unlock()

	b := k.boxFor(box)
	b.lastEvent = time.Now()

	// A box that is asleep stays asleep until somebody uses it. The
	// machine saying so again is not news.
	if b.slept {
		return
	}

	if b.connections == 0 {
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
	// The box is awake now, whatever it was before.
	b.slept = false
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
// The clock runs from the last thing that happened to the box: what is
// left of the fleet's idle time, and no more. A box with no events at
// all has been idle for as long as anyone knows — there is nothing
// running behind it — so it goes to sleep at once.
//
// The caller holds the lock.
func (k *IdleKeeper) arm(b *idleBox, box string) {
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	if b.timeout <= 0 {
		// The fleet says these boxes never sleep.
		return
	}
	if b.connections > 0 {
		// Somebody is in it.
		return
	}
	if b.slept {
		// It is already asleep. Nothing to do until somebody uses it.
		return
	}

	delay := b.timeout
	if b.lastEvent.IsZero() {
		// Nothing has happened to this box that the machine knows of.
		delay = 0
	} else {
		delay -= time.Since(b.lastEvent)
		if delay < 0 {
			delay = 0
		}
	}

	b.timer = time.AfterFunc(delay, func() {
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
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	// The box is asleep now. It stays that way until somebody uses it.
	b.slept = true
	timeout := b.timeout
	k.mu.Unlock()

	if k.stop != nil {
		ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
		defer cancel()
		if err := k.stop(ctx, box); err != nil {
			k.logf("could not put the box %s to sleep: %v", box, err)
			// The box is still running: it did not sleep, so it must
			// not be treated as asleep.
			k.mu.Lock()
			b.slept = false
			k.mu.Unlock()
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
