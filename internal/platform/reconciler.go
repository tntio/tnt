package platform

import (
	"context"
	"io"
	"log"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
	nodecontrol "gitea.com/tnthub/tnt/internal/node"
	"gitea.com/tnthub/tnt/internal/store"
)

// reconcileTick is how often the platform looks at the fleet.
//
// The two rules it applies have a clock in them that is measured in tens of
// seconds, so the tick does not have to be quick — but it should not be
// late either: a box that was waiting for a machine is put on one within a
// tick of the moment one had room.
const reconcileTick = 5 * time.Second

// nodeDisconnectGrace is how long a machine may be gone before its boxes
// are taken away.
//
// A machine that is restarting comes back, and its boxes should not have
// moved. Ninety seconds is long enough for a restart, and short enough
// that a machine that is never coming back does not hold its boxes
// forever.
const nodeDisconnectGrace = 90 * time.Second

// Reconciler keeps the platform's picture of the fleet true.
//
// It is the half of the platform that acts without being asked. Two things
// need it:
//
//   - **A machine that is gone.** The platform waits before it takes a
//     machine's boxes away, because a machine that is restarting comes
//     back. When the wait is over, the boxes it carried are put to sleep:
//     they are not running, and their files are still there.
//   - **A box that has no machine.** A box waits for capacity instead of
//     making the client wait, and the reconciler is what puts it on a
//     machine as soon as one has room.
//
// Nothing here decides that a box is awake: a box that is put on a machine
// is started, and the machine says whether it came up.
type Reconciler struct {
	store  *store.Store
	hub    *NodeHub
	logger *log.Logger

	// now says what time it is.
	//
	// It is a field so that a test can move the clock without waiting
	// for it.
	now func() time.Time

	// tick is how often the fleet is looked at.
	tick time.Duration
}

// NewReconciler returns a reconciler over the store at hand.
func NewReconciler(st *store.Store, hub *NodeHub) *Reconciler {
	return &Reconciler{
		store: st,
		hub:   hub,
		now:   time.Now,
		tick:  reconcileTick,
	}
}

// SetLogger sends the reconciler's log to w. Passing nil turns it off.
func (r *Reconciler) SetLogger(w io.Writer) {
	if w == nil {
		r.logger = nil
		return
	}
	r.logger = log.New(w, "", log.LstdFlags|log.Lmicroseconds)
}

// Run looks at the fleet until the context is done.
func (r *Reconciler) Run(ctx context.Context) {
	ticker := time.NewTicker(r.tick)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.Sweep()
		}
	}
}

// Sweep looks at the fleet once.
func (r *Reconciler) Sweep() {
	now := r.now()
	r.reclaimDeadNodes(now)
	r.promoteWaiting()
}

// reclaimDeadNodes takes back the boxes of machines that are gone.
func (r *Reconciler) reclaimDeadNodes(now time.Time) {
	for _, node := range r.store.AllNodes() {
		if node.DisconnectedAt == "" {
			continue
		}
		at, err := time.Parse(time.RFC3339, node.DisconnectedAt)
		if err != nil {
			continue
		}
		if now.Sub(at) < nodeDisconnectGrace {
			// The machine may be coming back. Its boxes stay where
			// they are.
			continue
		}

		boxes, err := r.store.ReclaimNodeBoxes(node.ID)
		if err != nil {
			r.logf("could not take the boxes of the machine %s back: %v", node.Host, err)
			continue
		}
		for _, box := range boxes {
			r.hub.releaseBoxBlock(box.ID)
			r.logf("the machine %s has been gone for %s — the box %s is put to sleep",
				node.Host, now.Sub(at).Round(time.Second), box.Name)
		}
	}
}

// promoteWaiting puts the boxes that were waiting for capacity on a
// machine, when one has room.
func (r *Reconciler) promoteWaiting() {
	for _, box := range r.store.WaitingBoxes() {
		placed, node, ok, err := r.store.PromoteWaitingBox(box.ID)
		if err != nil {
			r.logf("could not put the box %s on a machine: %v", box.Name, err)
			continue
		}
		if !ok {
			// There is still no room anywhere. The box keeps
			// waiting, and the next tick looks again.
			continue
		}

		if placed.Node != "" {
			r.hub.MarkPending(placed.Node, placed.ID)
		}

		var startBlock *nodecontrol.BlockStart
		claimed, ticket, claimErr := r.hub.ClaimBoxBlock(placed.ID)
		if claimErr != nil {
			r.logf("could not claim the root block of the box %s: %v", placed.Name, claimErr)
			if err := r.store.SetBoxState(placed.ID, api.BoxStateError,
				"the box could not be started: "+claimErr.Error()); err != nil {
				r.logf("could not record the state of the box %s: %v", placed.Name, err)
			}
			continue
		}
		if claimed.ID != "" {
			startBlock = blockStartMessage(claimed, ticket)
		}
		if err := r.hub.StartWithBlock(node.ID, placed.ID, placed.Name, startBlock); err != nil {
			// The machine did not take it after all. The box goes
			// back to waiting rather than looking like it is
			// running: the next tick may find it another machine.
			r.logf("could not start the box %s on the machine %s: %v", placed.Name, node.Host, err)
			if err := r.store.WaitForCapacity(placed.ID,
				"the machine that was to run the box is not there"); err != nil {
				r.logf("could not put the box %s back to waiting: %v", placed.Name, err)
			}
			continue
		}
		r.logf("the box %s was waiting — it is on the machine %s now", placed.Name, node.Host)
	}
}

// logf writes one log line, if logging is on.
func (r *Reconciler) logf(format string, args ...any) {
	if r.logger != nil {
		r.logger.Printf(format, args...)
	}
}
