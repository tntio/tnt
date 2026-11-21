package platform

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"tnthub.com/tnt/internal/api"
	"tnthub.com/tnt/internal/node"
	"tnthub.com/tnt/internal/store"
)

// publishTimeout is how long the platform waits for a machine to say it
// is publishing a port.
//
// The machine is a separate process on another machine, so the answer has
// to cross a network. Five seconds is long enough for a machine that is
// awake and short enough that a broken one does not hang the client.
const publishTimeout = 5 * time.Second

// nodeWaitTimeout is how long the platform waits for a machine to
// connect.
//
// A machine that is on its way back — restarting, or coming up after a
// reboot — takes a moment. A client that wants to reach a box waits for
// it, because the alternative is a box that is nowhere.
const nodeWaitTimeout = 30 * time.Second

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
	logger *log.Logger

	mu sync.Mutex
	// nodes maps a node id to the connection that holds it open.
	nodes map[string]*nodeConn
	// arriving holds the callers waiting for a machine to connect, one
	// channel per node id. The channel is closed when the machine
	// arrives.
	arriving map[string]chan struct{}
	// waiting holds the callers waiting for a publish to be ready,
	// keyed by the publish id.
	waiting map[string]chan error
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
}

// NewNodeHub returns a hub over the store at hand.
func NewNodeHub(st *store.Store) *NodeHub {
	return &NodeHub{
		store:    st,
		nodes:    map[string]*nodeConn{},
		arriving: map[string]chan struct{}{},
		waiting:  map[string]chan error{},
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

// Assign asks a machine to publish a port, and waits for it to say it has.
//
// The publish is not ready until the machine has opened its tunnel to the
// gateway, so the caller waits: a client that connected before the tunnel
// was up would get nothing.
//
// The machine may not be there yet: it may be restarting, or coming up
// after a reboot. The platform waits for it, because a box that is
// coming back is a box that is coming back.
func (h *NodeHub) Assign(nodeID, publishID, boxID, box string, port int) error {
	conn, err := h.waitForNode(nodeID)
	if err != nil {
		// The machine never came. The box is still asleep — it was
		// never even tried — but the attempt is written down, so the
		// box's history says why the client got nothing.
		h.recordEvent(boxID, "the box could not be woken: "+err.Error())
		return err
	}

	// One waiter per publish: the second caller for the same publish
	// gets the same answer.
	ch := make(chan error, 1)
	h.mu.Lock()
	h.waiting[publishID] = ch
	h.mu.Unlock()

	defer func() {
		h.mu.Lock()
		delete(h.waiting, publishID)
		h.mu.Unlock()
	}()

	raw, err := node.Encode(node.Message{
		Type:        node.TypeAssign,
		ID:          publishID,
		BoxID:       boxID,
		Box:         box,
		Port:        port,
		IdleSeconds: h.idleSeconds(boxID),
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
	conn, ok := h.connection(nodeID)
	if !ok {
		return fmt.Errorf("the machine carrying this box is not connected")
	}

	raw, err := node.Encode(node.Message{
		Type:        node.TypeStart,
		BoxID:       boxID,
		Box:         box,
		IdleSeconds: h.idleSeconds(boxID),
	})
	if err != nil {
		return err
	}
	if err := conn.write(raw); err != nil {
		return fmt.Errorf("tell the machine to start the box: %w", err)
	}
	return nil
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

// waitForNode returns the machine's connection, waiting for it if the
// machine is on its way.
//
// A machine that is not connected yet may be restarting: the platform
// waits for it, because the caller wants to reach a box and the box is
// on that machine.
func (h *NodeHub) waitForNode(nodeID string) (*nodeConn, error) {
	h.mu.Lock()
	conn, ok := h.nodes[nodeID]
	if ok {
		h.mu.Unlock()
		return conn, nil
	}
	arriving, ok := h.arriving[nodeID]
	if !ok {
		arriving = make(chan struct{})
		h.arriving[nodeID] = arriving
	}
	h.mu.Unlock()

	select {
	case <-arriving:
	case <-time.After(nodeWaitTimeout):
		return nil, api.NewFault(504, "node_timeout",
			"the machine carrying this box did not connect in time — it may be busy or gone")
	}

	h.mu.Lock()
	conn, ok = h.nodes[nodeID]
	h.mu.Unlock()
	if !ok {
		return nil, api.NewFault(409, api.CodeNoNode,
			"the machine carrying this box is not connected")
	}
	return conn, nil
}

// recordEvent writes one thing that happened to a box.
//
// The box's history is written by the machine, which is the one that
// knows. The platform writes one line of its own when a client could not
// be served at all — the machine was not there — because a client that
// got nothing should find out why.
func (h *NodeHub) recordEvent(boxID, message string) {
	if boxID == "" {
		return
	}
	if err := h.store.RecordEvent(boxID, api.BoxStateError, message); err != nil {
		h.logf("could not write the event of the box %s: %v", boxID, err)
	}
}

// idleSeconds is how long the box may sit idle before the machine puts
// it to sleep.
//
// It is the fleet's answer: the fleet says how long its boxes may sleep,
// and the machine is told.
func (h *NodeHub) idleSeconds(boxID string) int {
	box, ok := h.store.BoxByID(boxID)
	if !ok {
		return 0
	}
	fleet, ok := h.store.FleetByID(box.Fleet)
	if !ok {
		return 0
	}
	return fleet.IdleMinutes * 60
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

// Remove tells a machine to take a box away.
//
// A deleted box leaves nothing behind on the machine that carried it: the
// container stops and the box's files go with it.
//
// The box is named by its id: a name is unique per account, and two
// accounts may each own a box called "web".
func (h *NodeHub) Remove(nodeID, boxID, box string) {
	h.mu.Lock()
	conn, ok := h.nodes[nodeID]
	h.mu.Unlock()
	if !ok {
		return
	}

	raw, err := node.Encode(node.Message{Type: node.TypeRemove, BoxID: boxID, Box: box})
	if err != nil {
		return
	}
	conn.write(raw)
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

// releasePending tells a machine about the boxes it still has to let go.
//
// A box that moved while the machine was away left its container
// behind. The machine is told as soon as it is back.
func (h *NodeHub) releasePending(nc *nodeConn, nodeID string) {
	for _, box := range h.store.BoxesToRelease(nodeID) {
		raw, err := node.Encode(node.Message{Type: node.TypeRelease, BoxID: box.ID, Box: box.Name})
		if err != nil {
			continue
		}
		if err := nc.write(raw); err != nil {
			return
		}
		h.logf("the box %s moved away — the machine is letting it go", box.Name)
		if err := h.store.ClearRelease(box.ID); err != nil {
			h.logf("could not record that the machine let the box %s go: %v", box.ID, err)
		}
	}
}

// ServeHTTP serves one machine's control connection.
//
// The connection is upgraded to a WebSocket, the machine says hello, and
// from then on the platform pushes work down it.
func (h *NodeHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token, ok := bearerToken(r)
	if !ok {
		writeError(r, w, http.StatusUnauthorized, "unauthenticated", "a bearer token is required")
		return
	}

	user, found := h.store.UserByToken(token)
	if !found {
		writeError(r, w, http.StatusUnauthorized, "invalid_token", "the token was rejected by the platform")
		return
	}
	noteUser(r, user.Login)

	// The fleet is an administrator's business, and a machine belongs to
	// one — so only an administrator may hold a control connection.
	if !user.Admin {
		writeError(r, w, http.StatusForbidden, api.CodeAdminRequired,
			"the fleet commands are for administrators")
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

	registered, err := h.store.RegisterNodeFor(user.ID, hello.Fleet, hello.Host, hello.CPUs, hello.MemoryMiB, hello.SharedFS)
	if err != nil {
		// The machine is told why: the reason is the only thing the
		// operator can act on. It is the last frame — there is
		// nothing to say to a machine the platform does not want.
		h.logf("refused account=%s fleet=%s host=%s: %v", user.Login, hello.Fleet, hello.Host, err)
		reason, merr := node.Encode(node.Message{Type: node.TypeError, Error: err.Error()})
		if merr != nil {
			reason = []byte(`{"type":"error","error":"refused"}`)
		}
		conn.WriteMessage(websocket.TextMessage, reason)
		return
	}

	nc := &nodeConn{id: registered.ID, host: registered.Host, account: user.ID, conn: conn}

	h.mu.Lock()
	h.nodes[registered.ID] = nc
	// Somebody may be waiting for this machine: the box they want is
	// on it.
	if arriving, ok := h.arriving[registered.ID]; ok {
		delete(h.arriving, registered.ID)
		close(arriving)
	}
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
			// the state file is written first, so whoever waits for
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

		h.logf("disconnected account=%s fleet=%s host=%s", user.Login, hello.Fleet, hello.Host)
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
	h.logf("connected account=%s fleet=%s host=%s node=%s", user.Login, hello.Fleet, hello.Host, registered.ID)

	// The boxes this machine still has to let go: they moved to
	// another machine while it was away, and its containers are still
	// running on their files.
	h.releasePending(nc, registered.ID)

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
			h.mu.Lock()
			ch, ok := h.waiting[msg.ID]
			h.mu.Unlock()
			if !ok {
				continue
			}
			if msg.Error != "" {
				ch <- fmt.Errorf("the machine could not publish: %s", msg.Error)
			} else {
				ch <- nil
			}
		case node.TypeState:
			// The machine says what state a box is in: a box that
			// nobody is using is asleep, and the platform has to
			// know, because a sleeping box has to be woken.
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
		case node.TypePong:
			// The machine is alive. Nothing to do.
		default:
			h.logf("the machine sent %q, which the platform does not know", msg.Type)
		}
	}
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

// bearerToken pulls the token out of the Authorization header.
func bearerToken(r *http.Request) (string, bool) {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	const prefix = "Bearer "
	if !strings.HasPrefix(auth, prefix) {
		return "", false
	}
	token := strings.TrimSpace(strings.TrimPrefix(auth, prefix))
	if token == "" {
		return "", false
	}
	return token, true
}
