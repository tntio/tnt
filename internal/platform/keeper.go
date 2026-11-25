package platform

import (
	"context"
	"io"
	"log"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/store"
)

// keeperTick is how often the boxes are looked at.
//
// The rule the keeper applies is in minutes, so it does not have to be
// quick — but it should not be late either: a box that has been idle for
// its whole allowance falls asleep within a tick of the moment it was due.
const keeperTick = 5 * time.Second

// askAgain is how long the keeper waits before asking about the same box
// again.
//
// The machine may take a moment to say that it put the box to sleep, and
// a machine that is gone will not say anything at all: the keeper asks
// once, and waits.
const askAgain = time.Minute

// BoxKeeper puts the boxes nobody is using to sleep.
//
// The platform decides, and the machine carries it out. The platform is
// the one that can decide, because it holds the two things that make a
// box idle:
//
//   - the connections the gateway knows about: is anybody in the box?
//   - the box's events: has anything happened to it, and when?
//
// A box falls asleep when **nobody is connected to it and nothing has
// happened to it for as long as the fleet allows**:
//
//	sleep = no connections && (no events || the last event is older than the fleet's rule)
//
// The clock runs from the last event, not from the moment the last client
// left: a box that came up a minute ago has not been idle for five
// minutes. A box with no events at all is asleep too — there is nothing
// running behind it.
type BoxKeeper struct {
	store  *store.Store
	hub    *NodeHub
	logger *log.Logger

	// now says what time it is.
	//
	// It is a field so that a test can move the clock without waiting
	// for it.
	now func() time.Time

	// tick is how often the boxes are looked at.
	tick time.Duration

	// asked holds the boxes the keeper has already asked about, and when.
	asked map[string]time.Time
}

// NewBoxKeeper returns a keeper over the store at hand.
func NewBoxKeeper(st *store.Store, hub *NodeHub) *BoxKeeper {
	return &BoxKeeper{
		store: st,
		hub:   hub,
		now:   time.Now,
		tick:  keeperTick,
		asked: map[string]time.Time{},
	}
}

// SetLogger sends the keeper's log to w. Passing nil turns it off.
func (k *BoxKeeper) SetLogger(w io.Writer) {
	if w == nil {
		k.logger = nil
		return
	}
	k.logger = log.New(w, "", log.LstdFlags|log.Lmicroseconds)
}

// Run looks at the boxes until the context is done.
func (k *BoxKeeper) Run(ctx context.Context) {
	ticker := time.NewTicker(k.tick)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			k.Sweep()
		}
	}
}

// Sweep looks at the boxes once.
//
// It is the whole rule: a box that nobody is connected to, and that has
// had nothing happen to it for as long as the fleet allows, is put to
// sleep.
func (k *BoxKeeper) Sweep() {
	now := k.now()

	// What is in use, and what the fleets allow: read once, not once per
	// box.
	busy := map[string]bool{}
	for _, c := range k.store.Connections() {
		busy[c.Box] = true
	}
	rules := map[string]time.Duration{}
	for _, fleet := range k.store.AllFleets() {
		rules[fleet.ID] = time.Duration(fleet.IdleMinutes) * time.Minute
	}

	for _, box := range k.store.AllBoxes() {
		if box.State != api.BoxStateRunning {
			// Only a running box can fall asleep. A box that is
			// already asleep is asleep, and a box in error is
			// asleep with a reason.
			k.forget(box.ID)
			continue
		}

		idle, ok := rules[box.Fleet]
		if !ok || idle <= 0 {
			// The fleet says these boxes never sleep.
			continue
		}

		if busy[box.ID] {
			// Somebody is in it. The box stays awake.
			k.forget(box.ID)
			continue
		}

		if last, ok := lastEvent(box); ok && now.Sub(last) < idle {
			// Something happened to it recently: it is not idle.
			k.forget(box.ID)
			continue
		}

		if asked, ok := k.asked[box.ID]; ok && now.Sub(asked) < askAgain {
			// The machine was asked already. It has not answered
			// yet, and asking again would not make it answer
			// sooner.
			continue
		}
		k.asked[box.ID] = now

		if err := k.hub.Sleep(box.Node, box.ID, box.Name, int(idle/time.Minute)*60); err != nil {
			k.logf("could not put the box %s to sleep: %v", box.Name, err)
			continue
		}
		k.logf("the box %s has nobody in it — it is put to sleep", box.Name)
	}
}

// forget drops what the keeper remembers about a box.
//
// A box that is awake and in use is a box the keeper has no business
// asking about.
func (k *BoxKeeper) forget(boxID string) {
	delete(k.asked, boxID)
}

// lastEvent says when something last happened to a box.
//
// The events are kept oldest first, so the last one is the newest. A box
// with no events has nothing to say, and the second answer says so.
func lastEvent(box store.Box) (time.Time, bool) {
	if len(box.Events) == 0 {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339, box.Events[len(box.Events)-1].At)
	if err != nil {
		return time.Time{}, false
	}
	return at, true
}

// logf writes one log line, if logging is on.
func (k *BoxKeeper) logf(format string, args ...any) {
	if k.logger != nil {
		k.logger.Printf(format, args...)
	}
}
