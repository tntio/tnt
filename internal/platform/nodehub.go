package platform

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/blockstore"
	"gitea.com/tnthub/tnt/internal/node"
	"gitea.com/tnthub/tnt/internal/store"
)

// publishTimeout is how long the platform waits for a machine to say it
// is publishing a port of a box that is already running.
const publishTimeout = 15 * time.Second

// assignTimeout is how long the platform waits for a machine to wake a
// sleeping box, mount its root block, boot it and open the tunnel.
//
// It is longer than publishTimeout because an assign may have to do all
// of that, and the box's block metadata lives in the same remote database
// as the platform's state.
const assignTimeout = 20 * time.Second

// removeWaitTimeout is how long the platform waits for a machine to
// finish stopping a box, finishing its root block's final checkpoint and
// releasing its writer before giving up and telling the caller.
//
// A machine that is there and healthy answers well inside it, and a
// broken one must not hang the delete forever. It is below the API
// client's default timeout so the caller gets the platform's answer.
const removeWaitTimeout = 25 * time.Second

// upgrader turns an HTTP request into a WebSocket.
//
// The origin check is wide open on purpose: the client is a daemon on a
// machine, not a browser, and there is no cookie or session to protect.
var upgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool { return true },
}

// NodeHub keeps the node control connections.
//
// A node holds one WebSocket to the platform and keeps it open: while it
// is there the machine is online, and when it drops the platform marks
// the node lost. There is no heartbeat timer to tune and no check-in to
// miss — the connection *is* the heartbeat.
//
// The hub is also how the platform tells a machine what to publish: the
// client asks for a way into a box, and the machine that carries the box
// is told to publish that port to the gateway.
type NodeHub struct {
	store  *store.Store
	blocks blockstore.Metadata
	logger *log.Logger

	mu sync.Mutex
	// nodes maps a node id to the connection that holds it open.
	nodes map[string]*nodeConn
	// waiting holds the callers waiting for a publish to be ready,
	// keyed by the publish id. More than one caller may wait for the
	// same publish: a public publish is shared, and a wake may race
	// another wake or the box coming up.
	waiting map[string][]chan error
	// removing holds the callers waiting for a box removal to finish,
	// keyed by the box id.
	removing map[string][]chan error
	// gatewayAddr is where the machines should publish their ports.
	gatewayAddr string
}

// nodeConn is one machine's control connection.
type nodeConn struct {
	// id is the node's id in the store.
	id string
	// host is the machine's name.
	host string
	// account is the account the machine belongs to.
	account string
	// conn is the WebSocket.
	conn *websocket.Conn
	// writeMu serialises the writes: a WebSocket allows one writer at
	// a time.
	writeMu sync.Mutex

	// pendingMu guards pending.
	pendingMu sync.Mutex
	// pending holds the boxes the platform has told the machine about
	// and has not heard back on yet.
	//
	// A machine that is starting a box does not have it yet, and one
	// that is stopping a box still has it. The machine's running set is
	// the truth about the boxes that are up — but not about the ones on
	// their way.
	pending map[string]bool
}

// markPending records that the platform told the machine about a box and
// has not heard back.
func (c *nodeConn) markPending(boxID string) {
	if boxID == "" {
		return
	}
	c.pendingMu.Lock()
	defer c.pendingMu.Unlock()

	if c.pending == nil {
		c.pending = map[string]bool{}
	}
	c.pending[boxID] = true
}

// clearPending drops what the platform was waiting to hear about a box.
func (c *nodeConn) clearPending(boxID string) {
	c.pendingMu.Lock()
	defer c.pendingMu.Unlock()

	delete(c.pending, boxID)
}

// isPending says whether the machine is in the middle of doing something
// to a box.
func (c *nodeConn) isPending(boxID string) bool {
	c.pendingMu.Lock()
	defer c.pendingMu.Unlock()

	return c.pending[boxID]
}

// NewNodeHub returns a hub over the store at hand.
//
// The nonce set is the platform's: the machine's handshake is signed like
// any other request, and a nonce may only be spent once.
func NewNodeHub(st *store.Store) *NodeHub {
	return &NodeHub{
		store:    st,
		nodes:    map[string]*nodeConn{},
		waiting:  map[string][]chan error{},
		removing: map[string][]chan error{},
	}
}

// SetLogger sends the hub's log to w. Passing nil turns it off.
func (h *NodeHub) SetLogger(w io.Writer) {
	if w == nil {
		h.logger = nil
		return
	}
	h.logger = log.New(w, "", log.LstdFlags|log.Lmicroseconds)
}

// SetGatewayAddr records where the gateway listens.
//
// The machines are told: the platform knows where its data plane is, and
// a machine does not have to be told the address of the API it is already
// talking to.
func (h *NodeHub) SetGatewayAddr(addr string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.gatewayAddr = strings.TrimSpace(addr)
}

// gateway returns where the machines should publish.
func (h *NodeHub) gateway() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.gatewayAddr
}

// Online says whether a machine is holding its connection open.
func (h *NodeHub) Online(nodeID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.nodes[nodeID]
	return ok
}

// HostOnline says whether a machine of that name is holding its
// connection open.
//
// The name is what a machine is known by; the id is what the platform
// calls it. A machine that is gone is not online any more, and its
// state has been written: the two happen in that order.
func (h *NodeHub) HostOnline(host string) bool {
	host = strings.TrimSpace(host)
	if host == "" {
		return false
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	for _, nc := range h.nodes {
		if nc.host == host {
			return true
		}
	}
	return false
}

// waitForPublish registers one caller waiting for a publish to be ready.
func (h *NodeHub) waitForPublish(publishID string) chan error {
	ch := make(chan error, 1)
	h.mu.Lock()
	h.waiting[publishID] = append(h.waiting[publishID], ch)
	h.mu.Unlock()
	return ch
}

// stopWaitingForPublish removes one caller's wait when it gives up.
func (h *NodeHub) stopWaitingForPublish(publishID string, ch chan error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	list := h.waiting[publishID]
	for i, waiter := range list {
		if waiter == ch {
			list = append(list[:i], list[i+1:]...)
			break
		}
	}
	if len(list) == 0 {
		delete(h.waiting, publishID)
	} else {
		h.waiting[publishID] = list
	}
}

// answerPublish wakes every caller waiting for a publish's answer.
//
// The machine may answer the same publish more than once: a public
// publish is assigned by a wake and registered again when the box comes
// up, for example. The first answer ends the wait and the rest are
// ignored. The send never blocks: this runs in the machine connection's
// read loop, which must not stop reading because one waiter already
// gave up.
func (h *NodeHub) answerPublish(publishID string, err error) {
	h.mu.Lock()
	waiters := h.waiting[publishID]
	delete(h.waiting, publishID)
	h.mu.Unlock()
	for _, ch := range waiters {
		select {
		case ch <- err:
		default:
		}
	}
}

// Assign asks a machine to publish a port, and waits for it to say it has.
//
// The publish is not ready until the machine has opened its tunnel to the
// gateway, so the caller waits: a client that connected before the tunnel
// was up would get nothing.
//
// A machine that is not connected does not make the caller wait. The box
// waits instead — it is left for a machine with room — and the client is
// told at once, rather than sitting on a connection that may never come
// back.
func (h *NodeHub) Assign(nodeID, publishID, boxID, box string, port int, kind string) error {
	conn, ok := h.connection(nodeID)
	if !ok {
		return api.NewFault(409, api.CodeWaitingCapacity,
			"the machine carrying this box is not connected — the box waits for a machine")
	}

	// More than one caller may wait for the same publish: a public
	// publish is shared, and a wake may race another wake or the box
	// coming up. They all get the machine's first answer.
	ch := h.waitForPublish(publishID)

	// The machine is about to make the box runnable, and that takes a
	// moment: the box may be asleep, and waking it is a boot. Until it
	// says the box is up, what the machine reports as running does not
	// include it — and that is not the box being lost.
	conn.markPending(boxID)

	defer h.stopWaitingForPublish(publishID, ch)

	msg := node.Message{
		Type:  node.TypeAssign,
		ID:    publishID,
		BoxID: boxID,
		Box:   box,
		Port:  port,
		Kind:  kind,
	}
	// A shell assign may wake a sleeping box just as a port assign does,
	// so it carries the root block too: without it a node woken through
	// `tnt box ssh` would boot the old template instead of the box's
	// disk.
	if blk, ticket, berr := h.ensureBoxBlockClaim(boxID); berr != nil {
		return berr
	} else if blk.ID != "" {
		msg.BlockID = blk.ID
		msg.BlockName = blk.Name
		msg.BlockFS = blk.FS
		msg.BlockSize = blk.SizeBytes
		msg.BlockEmpty = blk.HeadManifestKey == ""
		msg.BlockWriter = "box:" + boxID
		msg.BlockTicket = ticket
	}
	raw, err := node.Encode(msg)
	if err != nil {
		return err
	}
	if err := conn.write(raw); err != nil {
		return fmt.Errorf("tell the machine to publish: %w", err)
	}

	select {
	case err := <-ch:
		return err
	case <-time.After(assignTimeout):
		return api.NewFault(504, "publish_timeout",
			"the machine did not answer in time — it may be busy or gone")
	}
}

// Register asks a machine to publish a port of a box that is already
// running.
//
// It is assign without the start: publishing a port does not boot a box.
// The box is asleep, and it stays asleep until somebody connects.
//
// The caller waits for the machine to say it has, so a name that is
// handed out is a name that works.
func (h *NodeHub) Register(nodeID, publishID, boxID, box string, port int, kind string) error {
	conn, ok := h.connection(nodeID)
	if !ok {
		return fmt.Errorf("the machine carrying this box is not connected")
	}

	ch := h.waitForPublish(publishID)
	defer h.stopWaitingForPublish(publishID, ch)

	raw, err := node.Encode(node.Message{
		Type:  node.TypeRegister,
		ID:    publishID,
		BoxID: boxID,
		Box:   box,
		Port:  port,
		Kind:  kind,
	})
	if err != nil {
		return err
	}
	if err := conn.write(raw); err != nil {
		return fmt.Errorf("tell the machine to publish: %w", err)
	}

	select {
	case err := <-ch:
		return err
	case <-time.After(publishTimeout):
		return api.NewFault(504, "publish_timeout",
			"the machine did not answer in time — it may be busy or gone")
	}
}

// register tells a machine to register a public publish, and does not
// wait for the answer.
//
// It is the version for the places that must not block — the node's own
// read loop — and the machine reports what happened on the same
// connection.
func (h *NodeHub) register(nodeID, publishID, boxID, box string, port int) {
	conn, ok := h.connection(nodeID)
	if !ok {
		return
	}

	raw, err := node.Encode(node.Message{
		Type:  node.TypeRegister,
		ID:    publishID,
		BoxID: boxID,
		Box:   box,
		Port:  port,
		Kind:  api.PublishKindPort,
	})
	if err != nil {
		return
	}
	if err := conn.write(raw); err != nil {
		h.logf("could not tell the machine %s to register %s: %v", nodeID, publishID, err)
	}
}

// registerPublicPublishes tells a machine about every public publish of
// a box it runs.
//
// The names follow the box: publish writes the record, and the machine
// registers it whenever the box is up — when it is published, when it
// starts, and when the machine comes back after a restart.
func (h *NodeHub) registerPublicPublishes(nodeID, boxID string) {
	box, ok := h.store.BoxByID(boxID)
	if !ok || box.Node != nodeID {
		return
	}
	for _, publish := range h.store.PublicPublishes(boxID) {
		h.register(nodeID, publish.ID, box.ID, box.Name, publish.Port)
	}
}

// Start asks a machine to boot a box.
//
// It is what the platform does when a box is made: a new box is not
// asleep, it is a machine that has to be running. The machine starts it
// and says so — the state frame is the answer, and it carries the reason
// when the box could not be started.
//
// Nothing is waited for: the client that asked for the box does not
// have to wait for it to boot, and the machine says what happened when
// it is done.
func (h *NodeHub) Start(nodeID, boxID, box string) error {
	return h.StartWithBlock(nodeID, boxID, box, nil)
}

// MarkPending says the platform is about to start a box on this machine.
//
// It is called as soon as the box has a machine, before the root block is
// claimed: a machine's periodic running list must not reclaim a box whose
// start message has not been sent yet.
func (h *NodeHub) MarkPending(nodeID, boxID string) {
	if conn, ok := h.connection(nodeID); ok {
		conn.markPending(boxID)
	}
}

// StartWithBlock asks a machine to boot a box with its root block.
func (h *NodeHub) StartWithBlock(nodeID, boxID, box string, block *node.BlockStart) error {
	conn, ok := h.connection(nodeID)
	if !ok {
		return fmt.Errorf("the machine carrying this box is not connected")
	}

	conn.markPending(boxID)

	msg := node.Message{
		Type:  node.TypeStart,
		BoxID: boxID,
		Box:   box,
	}
	if block != nil {
		msg.BlockID = block.ID
		msg.BlockName = block.Name
		msg.BlockFS = block.FS
		msg.BlockSize = block.Size
		msg.BlockEmpty = block.Empty
		msg.BlockWriter = block.Writer
		msg.BlockTicket = block.Ticket
	}
	raw, err := node.Encode(msg)
	if err != nil {
		return err
	}
	if err := conn.write(raw); err != nil {
		return fmt.Errorf("tell the machine to start the box: %w", err)
	}
	return nil
}

// releaseBoxBlock releases the writer lease a box holds on its root block.
func (h *NodeHub) releaseBoxBlock(boxID string) {
	if h.blocks == nil {
		return
	}
	_ = h.blocks.ReleaseBox(context.Background(), boxID)
}

// ClaimBoxBlock claims the root block bound to a box for a machine start.
func (h *NodeHub) ClaimBoxBlock(boxID string) (blockstore.Block, string, error) {
	if h.blocks == nil {
		return blockstore.Block{}, "", nil
	}
	return h.blocks.ClaimForBox(context.Background(), boxID, "box:"+boxID)
}

// ensureBoxBlockClaim makes sure a box's root block is claimed by this
// box's writer: if it is already held by the box, the lease is reused;
// otherwise it is claimed. A block attached elsewhere is an error.
func (h *NodeHub) ensureBoxBlockClaim(boxID string) (blockstore.Block, string, error) {
	if h.blocks == nil {
		return blockstore.Block{}, "", nil
	}
	b, found, err := h.blocks.BlockForBox(context.Background(), boxID)
	if err != nil || !found {
		return blockstore.Block{}, "", err
	}
	writer := "box:" + boxID
	if b.WriterID == writer && b.Ticket != "" {
		return b, b.Ticket, nil
	}
	claimed, ticket, err := h.blocks.ClaimForBox(context.Background(), boxID, writer)
	if err != nil {
		return blockstore.Block{}, "", err
	}
	return claimed, ticket, nil
}

// Sleep tells a machine to put a box to sleep.
//
// The platform has decided: it knows that nobody is connected to the box
// and that nothing has happened to it for as long as the fleet allows.
// The machine carries it out — it is the one that has the container — and
// says what happened, so the platform can write it down.
//
// The idle seconds are the fleet's rule, and the machine puts them in the
// message: they are the reason the box is asleep.
func (h *NodeHub) Sleep(nodeID, boxID, box string, idleSeconds int) error {
	conn, ok := h.connection(nodeID)
	if !ok {
		return fmt.Errorf("the machine carrying this box is not connected")
	}

	conn.markPending(boxID)

	raw, err := node.Encode(node.Message{
		Type:        node.TypeSleep,
		BoxID:       boxID,
		Box:         box,
		IdleSeconds: idleSeconds,
	})
	if err != nil {
		return err
	}
	if err := conn.write(raw); err != nil {
		return fmt.Errorf("tell the machine to put the box to sleep: %w", err)
	}
	return nil
}

// connection returns the machine's connection, if the machine is holding
// one.
func (h *NodeHub) connection(nodeID string) (*nodeConn, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	conn, ok := h.nodes[nodeID]
	return conn, ok
}

// Unassign tells a machine to stop publishing.
func (h *NodeHub) Unassign(nodeID, publishID string) {
	h.mu.Lock()
	conn, ok := h.nodes[nodeID]
	h.mu.Unlock()
	if !ok {
		return
	}

	raw, err := node.Encode(node.Message{Type: node.TypeUnassign, ID: publishID})
	if err != nil {
		return
	}
	conn.write(raw)
}

// RemoveAndWait tells a machine to take a box away and waits until the
// machine says it has finished.
//
// A deleted box leaves nothing behind on the machine that carried it: the
// container stops, the box's root block commits its final checkpoint and
// releases its writer, and the box's files go with it. The platform must
// not unbind or forget the box before that last step: the block's writer
// lease is what lets the final checkpoint publish.
//
// A machine that is not connected cannot be waited for: the platform
// proceeds without it. The box is named by its id: a name is unique per
// account, and two accounts may each own a box called "web".
func (h *NodeHub) RemoveAndWait(ctx context.Context, nodeID, boxID, box string) error {
	conn, ok := h.connection(nodeID)
	if !ok {
		return nil
	}

	ch := make(chan error, 1)
	h.mu.Lock()
	h.removing[boxID] = append(h.removing[boxID], ch)
	h.mu.Unlock()

	conn.markPending(boxID)
	defer func() {
		h.mu.Lock()
		list := h.removing[boxID]
		for i, waiter := range list {
			if waiter == ch {
				list = append(list[:i], list[i+1:]...)
				break
			}
		}
		if len(list) == 0 {
			delete(h.removing, boxID)
		} else {
			h.removing[boxID] = list
		}
		h.mu.Unlock()
		conn.clearPending(boxID)
	}()

	raw, err := node.Encode(node.Message{Type: node.TypeRemove, BoxID: boxID, Box: box})
	if err != nil {
		return err
	}
	if err := conn.write(raw); err != nil {
		return fmt.Errorf("tell the machine to take the box away: %w", err)
	}

	select {
	case err := <-ch:
		if err != nil {
			return api.NewFault(http.StatusBadGateway, "machine_error",
				"the machine could not take the box away: %v", err)
		}
		return nil
	case <-ctx.Done():
		if ctx.Err() == context.DeadlineExceeded {
			return api.NewFault(http.StatusGatewayTimeout, api.CodeRemoveTimeout,
				"the machine did not finish taking the box away in time")
		}
		return ctx.Err()
	}
}

// signalRemoved wakes the callers waiting for a box removal.
func (h *NodeHub) signalRemoved(boxID string, err error) {
	h.mu.Lock()
	waiters := h.removing[boxID]
	delete(h.removing, boxID)
	h.mu.Unlock()
	for _, ch := range waiters {
		select {
		case ch <- err:
		default:
		}
	}
}

// Release tells a machine to let a box go.
//
// The box has moved to another machine of the fleet, and the files are
// the same files — the fleet directory is on a shared filesystem. The
// container on this machine has to stop, or two machines would write
// to one box's files.
//
// It says whether the machine was there to hear it: a machine that was
// away is told when it comes back.
func (h *NodeHub) Release(nodeID, boxID, box string) bool {
	h.mu.Lock()
	conn, ok := h.nodes[nodeID]
	h.mu.Unlock()
	if !ok {
		return false
	}

	conn.markPending(boxID)

	raw, err := node.Encode(node.Message{Type: node.TypeRelease, BoxID: boxID, Box: box})
	if err != nil {
		return false
	}
	if err := conn.write(raw); err != nil {
		h.logf("could not tell the machine %s to let the box %s go: %v", nodeID, boxID, err)
		return false
	}
	return true
}

// ServeHTTP serves one machine's control connection.
//
// The connection is upgraded to a WebSocket, the machine says hello, and
// from then on the platform pushes work down it.
func (h *NodeHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// The machine proves which project it speaks for, the same way any
	// other request does: with a signature over the handshake.
	project, fault := verify(h.store, r)
	if fault != nil {
		writeError(r, w, fault.Status, fault.Code, fault.Message)
		return
	}
	noteProject(r, project)

	// The fleet is the system project's business, and a machine belongs to
	// one — so only the system project may hold a control connection.
	if !project.System {
		writeError(r, w, http.StatusForbidden, api.CodeSystemRequired,
			"the fleet commands are for the system project")
		return
	}

	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		// The upgrader has already answered.
		return
	}
	defer conn.Close()

	// The machine says who it is.
	_, raw, err := conn.ReadMessage()
	if err != nil {
		h.logf("the machine said nothing: %v", err)
		return
	}
	hello, err := node.Decode(raw)
	if err != nil || hello.Type != node.TypeHello {
		h.logf("the machine did not say hello: %q", strings.TrimSpace(string(raw)))
		return
	}

	registered, err := h.store.RegisterNodeFor(project.ID, hello.Fleet, hello.Host, hello.CPUs, hello.MemoryMiB, hello.SharedFS)
	if err != nil {
		// The machine is told why: the reason is the only thing the
		// operator can act on. It is the last frame — there is
		// nothing to say to a machine the platform does not want.
		h.logf("refused project=%s fleet=%s host=%s: %v", project.Name, hello.Fleet, hello.Host, err)
		reason, merr := node.Encode(node.Message{Type: node.TypeError, Error: err.Error()})
		if merr != nil {
			reason = []byte(`{"type":"error","error":"refused"}`)
		}
		conn.WriteMessage(websocket.TextMessage, reason)
		return
	}

	nc := &nodeConn{id: registered.ID, host: registered.Host, account: project.ID, conn: conn}

	h.mu.Lock()
	h.nodes[registered.ID] = nc
	h.mu.Unlock()

	defer func() {
		// A connection that was replaced by a newer one does not take
		// the machine offline: the machine is still there, on the
		// newer connection.
		h.mu.Lock()
		current, ok := h.nodes[registered.ID]
		mine := ok && current == nc
		h.mu.Unlock()

		if mine {
			// The machine is marked lost before it is forgotten:
			// the database is written first, so whoever waits for
			// the machine to be gone knows the writing is done.
			if err := h.store.MarkNodeLost(hello.Fleet, hello.Host); err != nil {
				h.logf("could not mark the node lost: %v", err)
			}
		}

		h.mu.Lock()
		if current, ok := h.nodes[registered.ID]; ok && current == nc {
			delete(h.nodes, registered.ID)
		}
		h.mu.Unlock()

		h.logf("disconnected project=%s fleet=%s host=%s", project.Name, hello.Fleet, hello.Host)
	}()

	// The welcome frame says who the platform thinks this machine is,
	// where the gateway is, and how big the fleet's boxes are: the
	// machine tells the runtime, so a box of this fleet gets this much
	// of the machine.
	fleet, _ := h.store.FleetByID(registered.Fleet)
	welcome, err := node.Encode(node.Message{
		Type:         node.TypeWelcome,
		NodeID:       registered.ID,
		Fleet:        hello.Fleet,
		Gateway:      h.gateway(),
		BoxCPUs:      fleet.CPUs,
		BoxMemoryMiB: fleet.MemoryMiB,
		IdleSeconds:  fleet.IdleMinutes * 60,
	})
	if err != nil {
		return
	}
	if err := nc.write(welcome); err != nil {
		return
	}
	h.logf("connected project=%s fleet=%s host=%s node=%s", project.Name, hello.Fleet, hello.Host, registered.ID)

	h.serve(conn, nc)
}

// serve reads the machine's messages until it goes away.
func (h *NodeHub) serve(conn *websocket.Conn, nc *nodeConn) {
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			return
		}

		msg, err := node.Decode(raw)
		if err != nil {
			h.logf("the machine sent nonsense: %v", err)
			continue
		}

		switch msg.Type {
		case node.TypePublished:
			var err error
			if msg.Error != "" {
				err = fmt.Errorf("the machine could not publish: %s", msg.Error)
			}
			h.answerPublish(msg.ID, err)
		case node.TypeState:
			// The machine says what state a box is in: a box that
			// nobody is using is asleep, and the platform has to
			// know, because a sleeping box has to be woken.
			//
			// The answer also ends whatever the platform was waiting
			// to hear about the box: it started it, or put it to
			// sleep, and the machine has done it.
			nc.clearPending(msg.BoxID)
			if msg.BoxID == "" {
				continue
			}
			// The machine that carries the box is the one that may
			// say what state it is in. A box that has moved to
			// another machine is not this machine's business any
			// more.
			if err := h.store.ReportState(nc.id, msg.BoxID, msg.State, msg.Message); err != nil {
				h.logf("could not record the state of the box %s: %v", msg.BoxID, err)
			}
			if msg.State == api.BoxStateSuspend || msg.State == api.BoxStateError {
				h.releaseBoxBlock(msg.BoxID)
			}
			// A box that just came up has names to register. It is
			// done on its own: this is the read loop, and the
			// machine's answer comes back on the same connection.
			if msg.State == api.BoxStateRunning {
				go h.registerPublicPublishes(nc.id, msg.BoxID)
			}
		case node.TypeRunning:
			// The machine says what it has running, and that is the
			// truth: the platform brings its own picture into line.
			h.reconcileRunning(nc, msg.Boxes)
		case node.TypeRemoved:
			// The machine has finished taking a box away — or could
			// not. Its root block has already been finished and its
			// writer released, so the platform may now unbind it.
			nc.clearPending(msg.BoxID)
			var err error
			if msg.Error != "" {
				err = fmt.Errorf("%s", msg.Error)
			}
			h.signalRemoved(msg.BoxID, err)
		case node.TypePong:
			// The machine is alive. Nothing to do.
		default:
			h.logf("the machine sent %q, which the platform does not know", msg.Type)
		}
	}
}

// reconcileRunning takes the machine's word for what is running on it.
//
// The machine is the only one that knows: the platform's picture is kept
// up to date by the state frames, and it goes stale the moment a machine
// restarts and comes back without its containers.
//
// So the machine's list is the truth, in both directions:
//
//   - A box the platform believes is running on this machine and that
//     the machine does not have is a box that was lost. The platform
//     takes it back and puts it to sleep: its files are still there, and
//     the next connection puts it on a machine again.
//   - A box the machine has and the platform does not have it there is
//     an orphan — the box moved, or the machine lost track of it. The
//     machine is told to let it go, so no two machines write to one
//     box's files.
//
// A box the platform is in the middle of starting or stopping is left
// alone: the machine has not made its mind up about it yet.
func (h *NodeHub) reconcileRunning(nc *nodeConn, reported []string) {
	have := make(map[string]bool, len(reported))
	for _, id := range reported {
		if id != "" {
			have[id] = true
		}
	}

	boxes := h.store.BoxesOnNode(nc.id)
	known := make(map[string]bool, len(boxes))
	for _, box := range boxes {
		known[box.ID] = true
	}

	for _, box := range boxes {
		if have[box.ID] {
			continue
		}
		if box.State != api.BoxStateRunning || nc.isPending(box.ID) {
			continue
		}
		if err := h.store.ReclaimBox(box.ID,
			"the machine does not have the box any more — it is put to sleep"); err != nil {
			h.logf("could not take the box %s back from the machine %s: %v", box.Name, nc.host, err)
			continue
		}
		h.releaseBoxBlock(box.ID)
		h.logf("the box %s is not on the machine %s any more — it is put to sleep", box.Name, nc.host)
	}

	for _, id := range reported {
		if id == "" || known[id] || nc.isPending(id) {
			continue
		}
		h.letGo(nc, id)
	}

	// The machine's list is also the moment to put its names back.
	//
	// A machine that restarted lost its control connections, and a
	// gateway that restarted forgot them. The records are still there,
	// and the boxes are running: the machine registers them again.
	for _, id := range reported {
		if id == "" {
			continue
		}
		go h.registerPublicPublishes(nc.id, id)
	}
}

// letGo tells a machine to stop a box it has that the platform does not
// have it on.
//
// The box moved to another machine, or the platform took it back: the
// container here has to stop, or two machines would write to one box's
// files. The files stay: the box is asleep here.
func (h *NodeHub) letGo(nc *nodeConn, boxID string) {
	nc.markPending(boxID)

	// The name is for the machine's log. A box the platform does not
	// know at all has none.
	name := ""
	if box, ok := h.store.BoxByID(boxID); ok {
		name = box.Name
	}

	raw, err := node.Encode(node.Message{Type: node.TypeSleep, BoxID: boxID, Box: name})
	if err != nil {
		return
	}
	if err := nc.write(raw); err != nil {
		h.logf("could not tell the machine %s to let the box %s go: %v", nc.host, boxID, err)
		return
	}
	h.logf("the machine %s has the box %s, which is not its own — it is let go", nc.host, boxID)
}

// write sends one frame.
func (c *nodeConn) write(raw []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.conn.WriteMessage(websocket.TextMessage, raw)
}

// logf writes one log line, if logging is on.
func (h *NodeHub) logf(format string, args ...any) {
	if h.logger != nil {
		h.logger.Printf(format, args...)
	}
}
