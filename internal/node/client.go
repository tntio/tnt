package node

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/sandbox"
	"gitea.com/tnthub/tnt/internal/sign"
)

// reconnectWait is how long the machine waits before dialling again.
//
// A moment, so a platform that is down does not turn into a spin.
const reconnectWait = 2 * time.Second

// ErrRefused says the platform would not have this machine.
//
// It is not a connection that dropped: the platform read the machine's
// hello and said no. Dialing again would not help — the machine has to
// change something first — so the machine stops and says why.
var ErrRefused = errors.New("the platform refused this machine")

// removeTimeout is how long a box that is being taken away may take.
//
// A box is stopped and its files are removed; that is work, and it is
// work that must not go on forever. A box that cannot be taken away in
// this time is a box the machine reports as still being there.
const removeTimeout = 30 * time.Second

// startTimeout is how long a box that is being booted may take.
//
// The first boot of a box makes its files: the rootfs is copied. That is
// work, and it must not go on forever — a box that cannot be started in
// this time is a box the machine reports as being in error.
const startTimeout = 5 * time.Minute

// registerTimeout is how long registering a published port may take.
//
// The machine only has to open one connection to the gateway, so this is
// a network timeout rather than a boot timeout.
const registerTimeout = 15 * time.Second

// stopTimeout is how long stopping the container itself may take.
const stopTimeout = 30 * time.Second

// stopCheckpointTimeout is how long the final root block checkpoint may
// take after the container is stopped. Objects can be large and the
// object store can be slow, so this is separate from the container stop.
const stopCheckpointTimeout = 2 * time.Minute

// shutdownTimeout is how long Close may spend stopping boxes whose root
// blocks are mounted in this process and finishing those blocks.
//
// The NBD server for a box root block lives in this process. If the process
// goes away without unmounting the block and releasing its writer, the kernel
// keeps the mount attached to a dead NBD device and every access returns EIO.
// That has to finish before systemd's stop timeout kills the process.
const shutdownTimeout = 20 * time.Second

// Client is a machine's side of the control channel.
//
// It holds one WebSocket to the platform, says hello, and then does what
// the platform tells it: publish this port, stop publishing that one.
type Client struct {
	// URL is the control channel's URL.
	URL string

	// Project is the id of the project the machine speaks for.
	Project string

	// Key signs the machine's handshake. The private key never leaves
	// the machine: the platform checks the signature against the public
	// key it keeps for the project.
	Key *sign.Keypair

	// Publisher opens the tunnels the platform asks for.
	Publisher *Publisher

	// Sandbox runs the boxes this machine carries. It is what makes a
	// box runnable and says where to reach it.
	Sandbox sandbox.Sandbox

	// BlockMounter mounts a box's root block on this machine. nil is the
	// stand-in: an empty block still has no /sbin/init.
	BlockMounter BlockMounter

	// FleetDir is where this machine keeps its boxes and mounted blocks.
	FleetDir string

	blockMu      sync.Mutex
	blockMountMu sync.Mutex
	blockHandles map[string]BlockHandle
	closing      bool

	// startMu guards starts, the boots that are in flight. A box is
	// mounted and booted once even when a start and a publish arrive
	// together: the second caller joins the first, or stays quiet.
	startMu sync.Mutex
	starts  map[string]*startCall

	// Fleet and Host say which fleet this machine serves.
	Fleet string
	Host  string

	// The facts about this machine, reported in the hello frame.
	Hostname      string
	OS            string
	DaemonVersion string
	CPUs          int
	MemoryMiB     int

	// SharedFS says the machine's fleet directory is on a shared
	// filesystem — JuiceFS — where another machine of the same fleet
	// sees the same files.
	//
	// It is what lets a fleet have more than one machine: a box that
	// moves from one machine to the other keeps its files only when
	// the two machines share the directory they are in.
	SharedFS bool

	// Dial opens the WebSocket. nil means the default dialer.
	Dial func(ctx context.Context, url string, header http.Header) (*websocket.Conn, *http.Response, error)

	// Logf writes a line to the log. nil means no logging.
	Logf func(format string, args ...any)

	// removing counts the boxes that are being taken away. The machine
	// waits for them before it goes: a box that is half removed is
	// worse than a machine that took a moment longer to stop.
	removing sync.WaitGroup

	// connMu guards conn and writeMu guards the writes: the state of a
	// box is reported from the machine's own goroutines, and a
	// WebSocket allows one writer at a time.
	connMu  sync.Mutex
	conn    *websocket.Conn
	writeMu sync.Mutex

	// runningMu guards the running set's report: it is asked of the
	// runtime and written to the platform from the machine's own
	// goroutines, one at a time.
	runningMu sync.Mutex

	// idle is how long a box of this fleet may sit idle before it is put
	// to sleep.
	//
	// The fleet says it, and the platform is the one that applies it: the
	// machine is told what to do, not when. The machine keeps the number
	// so it can say what the fleet's rule is.
	idle time.Duration
}

// startCall is one box boot in flight.
type startCall struct {
	done   chan struct{}
	rootfs string
	err    error
}

// runningEvery is how often the machine says what it has running.
//
// The list is sent whenever a box comes up or goes to sleep, and this is
// the rest of the story: a container that fell over on its own would
// otherwise stay in the platform's picture as a box that is running.
const runningEvery = time.Minute

// Run holds the control connection open, until the context is cancelled.
//
// A connection that drops is not the end of the story: the machine dials
// again, because a machine that is online is one that keeps trying.
func (c *Client) Run(ctx context.Context) error {
	for {
		err := c.session(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			// A refusal is not a dropped connection: the platform
			// read the machine's hello and said no. Dialing again
			// would say no again, so the machine stops and says
			// what the platform said.
			if errors.Is(err, ErrRefused) {
				return err
			}
			c.logf("the control connection ended: %v", err)
		}

		select {
		case <-ctx.Done():
			return nil
		case <-time.After(reconnectWait):
		}
	}
}

// session holds one control connection.
func (c *Client) session(ctx context.Context) error {
	header := http.Header{}

	// The handshake is signed like any other request: the machine
	// proves which project it speaks for, and the private key never
	// goes onto the wire.
	if c.Key != nil && c.Project != "" {
		path, err := controlPath(c.URL)
		if err != nil {
			return err
		}
		sig, err := sign.Sign(*c.Key, c.Project, http.MethodGet, path, nil)
		if err != nil {
			return fmt.Errorf("sign the handshake: %w", err)
		}
		header.Set("Authorization", sig.Header())
	}

	dial := c.Dial
	if dial == nil {
		dial = defaultDial
	}

	conn, _, err := dial(ctx, c.URL, header)
	if err != nil {
		return err
	}
	defer conn.Close()

	// Closing the connection is what makes the read below return, so the
	// daemon stops when the context does.
	go func() {
		<-ctx.Done()
		conn.Close()
	}()

	hello, err := Encode(Message{
		Type:          TypeHello,
		Fleet:         c.Fleet,
		Host:          c.Host,
		Hostname:      c.Hostname,
		OS:            c.OS,
		DaemonVersion: c.DaemonVersion,
		CPUs:          c.CPUs,
		MemoryMiB:     c.MemoryMiB,
		SharedFS:      c.SharedFS,
	})
	if err != nil {
		return err
	}
	if err := conn.WriteMessage(websocket.TextMessage, hello); err != nil {
		return fmt.Errorf("say hello: %w", err)
	}

	_, raw, err := conn.ReadMessage()
	if err != nil {
		return fmt.Errorf("read the welcome: %w", err)
	}
	welcome, err := Decode(raw)
	if err != nil {
		return err
	}
	if welcome.Type == TypeError {
		reason := strings.TrimSpace(welcome.Error)
		if reason == "" {
			reason = "the platform gave no reason"
		}
		return fmt.Errorf("%w: %s", ErrRefused, reason)
	}
	if welcome.Type != TypeWelcome {
		return fmt.Errorf("the platform did not welcome the machine: %q", welcome.Type)
	}
	// The platform says where the gateway is: the machine publishes its
	// ports there, and it does not have to be told the address of
	// anything but the API.
	if c.Publisher != nil {
		c.Publisher.SetGateway(welcome.Gateway)
		c.Publisher.SetNodeID(welcome.NodeID)
	}
	// The fleet says how big its boxes are: the machine tells the
	// runtime, so a box of this fleet gets this much of the machine.
	if c.Sandbox != nil {
		c.Sandbox.SetLimits(welcome.BoxCPUs, welcome.BoxMemoryMiB)
	}

	// The fleet says how long its boxes may sit idle. The machine puts
	// a box to sleep when nobody has used it for that long.
	c.idle = time.Duration(welcome.IdleSeconds) * time.Second
	if c.idle > 0 {
		c.logf("the boxes of fleet %s sleep after %d idle minutes", welcome.Fleet, int(c.idle.Minutes()))
	} else {
		c.logf("the boxes of fleet %s never sleep", welcome.Fleet)
	}

	// The connection is remembered: the machine reports what state its
	// boxes are in, and that happens from its own goroutines.
	c.connMu.Lock()
	c.conn = conn
	c.connMu.Unlock()
	c.logf("connected fleet=%s host=%s node=%s", c.Fleet, c.Host, welcome.NodeID)

	// The machine says what it has running. The platform checks its own
	// picture against that list, and the first report after a restart is
	// the one that matters most: the machine may have come back without
	// its containers, and the platform has to know.
	c.reportRunning(conn)

	stop := make(chan struct{})
	defer close(stop)
	go c.keepRunning(conn, stop)

	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		msg, err := Decode(raw)
		if err != nil {
			c.logf("the platform sent nonsense: %v", err)
			continue
		}

		switch msg.Type {
		case TypeAssign:
			c.assign(ctx, conn, msg)
		case TypeRegister:
			c.registerBox(conn, msg)
		case TypeStart:
			c.start(conn, msg)
		case TypeSleep:
			c.sleep(msg)
		case TypeUnassign:
			c.unassign(msg)
		case TypeRemove:
			c.removeBox(msg)
		case TypeRelease:
			c.releaseBox(msg)
		case TypePing:
			c.reply(conn, Message{Type: TypePong})
		default:
			c.logf("the platform sent %q, which the machine does not know", msg.Type)
		}
	}
}

// beginStart claims the right to boot a box.
//
// It returns the boot already in flight when there is one, and false:
// the caller is not the one that boots the box. A caller that gets true
// owns the boot and must finish it with finishStart.
func (c *Client) beginStart(boxID string) (*startCall, bool) {
	c.startMu.Lock()
	defer c.startMu.Unlock()
	if c.starts == nil {
		c.starts = map[string]*startCall{}
	}
	if call, ok := c.starts[boxID]; ok {
		return call, false
	}
	call := &startCall{done: make(chan struct{})}
	c.starts[boxID] = call
	return call, true
}

// finishStart publishes the outcome of a boot to every caller waiting on
// it and lets the next boot begin.
func (c *Client) finishStart(boxID string, call *startCall, rootfs string, err error) {
	c.startMu.Lock()
	call.rootfs, call.err = rootfs, err
	if c.starts[boxID] == call {
		delete(c.starts, boxID)
	}
	close(call.done)
	c.startMu.Unlock()
}

// bootBox mounts the root block of a box and starts it, once.
//
// The caller owns the boot (beginStart returned true). Other callers that
// arrive meanwhile join the same startCall instead of mounting and
// booting the box a second time.
func (c *Client) bootBox(ctx context.Context, msg Message, call *startCall) (string, error) {
	rootfs, err := c.mountBlock(ctx, msg)
	if err != nil {
		c.finishStart(msg.BoxID, call, "", err)
		return "", err
	}
	if err := c.startSandbox(ctx, msg.BoxID, rootfs); err != nil {
		if rootfs != "" {
			closeCtx, closeCancel := context.WithTimeout(context.Background(), time.Minute)
			_ = c.closeBlock(closeCtx, msg.BoxID)
			closeCancel()
			rootfs = ""
		}
		c.finishStart(msg.BoxID, call, "", err)
		return "", err
	}
	c.finishStart(msg.BoxID, call, rootfs, nil)
	return rootfs, nil
}

// waitStart waits for a boot another caller owns to finish.
func waitStart(ctx context.Context, call *startCall) (string, error) {
	select {
	case <-call.done:
		return call.rootfs, call.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// ensureRunning boots a box unless it is already being booted: when it
// is, the caller waits for that boot and then goes on with what it
// wanted (publishing a port or a shell).
func (c *Client) ensureRunning(ctx context.Context, msg Message) (string, error) {
	call, owner := c.beginStart(msg.BoxID)
	if !owner {
		return waitStart(ctx, call)
	}
	return c.bootBox(ctx, msg, call)
}

// start boots a box.
//
// The platform says a box is made: the box is not asleep, it is a
// machine that has to be running. The machine starts it and says where
// it is — the state frame is the answer, and it carries the reason when
// the box could not be started.
//
// The boot runs on its own. The first boot of a box makes its files —
// the rootfs is copied — and that takes a moment: the control channel
// must not be held still while it does.
func (c *Client) start(conn *websocket.Conn, msg Message) {
	if c.Sandbox == nil {
		c.logf("could not start the box %s: this machine has no sandbox to run boxes in", msg.Box)
		c.ReportState(msg.BoxID, api.BoxStateError, "this machine has no sandbox to run boxes in")
		return
	}

	// A box that is already being booted is not booted again. The boot
	// in flight reports the state when it is done, so a repeat start is
	// answered by staying quiet.
	call, owner := c.beginStart(msg.BoxID)
	if !owner {
		return
	}

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
		defer cancel()

		if _, err := c.bootBox(ctx, msg, call); err != nil {
			c.logf("could not start the box %s: %v", msg.Box, err)
			c.ReportState(msg.BoxID, api.BoxStateError, err.Error())
			return
		}

		c.logf("started the box %s", msg.Box)
		c.ReportState(msg.BoxID, api.BoxStateRunning, "the box came up")
		c.reportRunningNow()
	}()
}

// mountBlock mounts the root block a start frame names, if any.
func (c *Client) mountBlock(ctx context.Context, msg Message) (string, error) {
	if msg.BlockID == "" {
		return "", nil
	}
	if c.BlockMounter == nil {
		if msg.BlockEmpty {
			return "", fmt.Errorf("the rootfs has no /sbin/init — a box boots its own init as PID 1")
		}
		return "", nil
	}
	if strings.TrimSpace(c.FleetDir) == "" {
		return "", fmt.Errorf("this machine has no fleet directory for the block")
	}

	// A box can be woken by a start and by a shell assign at the same
	// time. Mount the root block once and share the handle; mounting it
	// twice would race the NBD device and the mountpoint.
	c.blockMountMu.Lock()
	defer c.blockMountMu.Unlock()

	c.blockMu.Lock()
	if c.closing {
		c.blockMu.Unlock()
		return "", fmt.Errorf("this machine is shutting down")
	}
	existing := c.blockHandles[msg.BoxID]
	c.blockMu.Unlock()
	if existing != nil {
		return existing.Rootfs(), nil
	}

	mountpoint := sandbox.BoxRootfsPath(filepath.Join(c.FleetDir, "boxes"), msg.BoxID)
	spec := BlockStart{
		ID: msg.BlockID, Name: msg.BlockName, FS: msg.BlockFS,
		Size: msg.BlockSize, Empty: msg.BlockEmpty,
		Writer: msg.BlockWriter, Ticket: msg.BlockTicket,
	}
	h, err := c.BlockMounter.MountRoot(ctx, msg.BoxID, mountpoint, spec)
	if err != nil {
		return "", err
	}
	c.blockMu.Lock()
	if c.closing {
		c.blockMu.Unlock()
		c.closeBoxBlockWhileShuttingDown(msg.BoxID, h)
		return "", fmt.Errorf("this machine is shutting down")
	}
	if c.blockHandles == nil {
		c.blockHandles = map[string]BlockHandle{}
	}
	c.blockHandles[msg.BoxID] = h
	c.blockMu.Unlock()
	return h.Rootfs(), nil
}

// startSandbox starts the box, using the mounted rootfs when it has one.
func (c *Client) startSandbox(ctx context.Context, boxID, rootfs string) error {
	if rootfs != "" {
		if starter, ok := c.Sandbox.(interface {
			StartRootfs(ctx context.Context, box, rootfs string) error
		}); ok {
			return starter.StartRootfs(ctx, boxID, rootfs)
		}
	}
	return c.Sandbox.Start(ctx, boxID)
}

// closeBlock unmounts and releases the box's root block.
func (c *Client) closeBlock(ctx context.Context, boxID string) error {
	c.blockMountMu.Lock()
	c.blockMu.Lock()
	h := c.blockHandles[boxID]
	delete(c.blockHandles, boxID)
	c.blockMu.Unlock()
	c.blockMountMu.Unlock()
	if h == nil {
		return nil
	}
	return h.Close(ctx)
}

// closeBoxBlockWhileShuttingDown stops a box whose mount was finishing as
// shutdown began, then closes the root block with the same shutdown budget.
func (c *Client) closeBoxBlockWhileShuttingDown(boxID string, h BlockHandle) {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if c.Sandbox != nil {
		if err := c.Sandbox.Stop(ctx, boxID); err != nil {
			c.logf("could not stop the box %s while shutting down: %v", boxID, err)
		}
	}
	if err := h.Close(ctx); err != nil {
		c.logf("could not finish the root block of the box %s while shutting down: %v", boxID, err)
	}
}

// sleep puts a box to sleep.
//
// The platform decides when a box has been idle for too long: it knows
// which boxes nobody is connected to and what has happened to them. The
// machine carries it out — it is the one that has the container — and says
// what happened, so the platform can write it down.
func (c *Client) sleep(msg Message) {
	if c.Sandbox == nil {
		c.logf("could not put the box %s to sleep: this machine has no sandbox to run boxes in", msg.Box)
		c.ReportState(msg.BoxID, api.BoxStateError, "this machine has no sandbox to run boxes in")
		return
	}

	// A box that is going to sleep is not running, and a name that
	// points at a box that is not running leads nowhere. The publish
	// records stay: the box is asleep, not unpublished.
	if c.Publisher != nil {
		c.Publisher.UnpublishBox(msg.BoxID)
	}

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
		if err := c.Sandbox.Stop(ctx, msg.BoxID); err != nil {
			cancel()
			c.logf("could not put the box %s to sleep: %v", msg.Box, err)
			c.ReportState(msg.BoxID, api.BoxStateError, err.Error())
			return
		}
		cancel()

		// The final checkpoint of the root block is committed before
		// the box says it is asleep. It gets its own budget: the
		// container stop is quick, while the upload may not be.
		closeCtx, closeCancel := context.WithTimeout(context.Background(), stopCheckpointTimeout)
		defer closeCancel()
		if err := c.closeBlock(closeCtx, msg.BoxID); err != nil {
			c.logf("could not finish the root block of the box %s: %v", msg.Box, err)
			c.ReportState(msg.BoxID, api.BoxStateError, err.Error())
			return
		}

		c.logf("put the box %s to sleep", msg.Box)
		c.ReportState(msg.BoxID, api.BoxStateSuspend, sleepMessage(msg.IdleSeconds))
		c.reportRunningNow()
	}()
}

// sleepMessage says why the box went to sleep.
//
// The fleet's rule is how long the box was allowed to sit idle, and it is
// the reason the box is asleep.
func sleepMessage(idleSeconds int) string {
	if idleSeconds <= 0 {
		return "the box fell asleep"
	}
	return fmt.Sprintf("the box fell asleep — nobody used it for %s",
		time.Duration(idleSeconds)*time.Second)
}

// assign publishes a port, and says whether it worked.
//
// The box is the machine's own: the platform says which box and which
// port, and the machine makes the box runnable and says where to reach
// it.
//
// The address is not a fixed string. A box that was restarted has another
// address, so the machine is asked again whenever a connection into the
// box fails.
func (c *Client) assign(ctx context.Context, conn *websocket.Conn, msg Message) {
	if c.Sandbox == nil {
		err := "this machine has no sandbox to run boxes in"
		c.logf("could not publish %s:%d: %s", msg.Box, msg.Port, err)
		c.reply(conn, Message{Type: TypePublished, ID: msg.ID, Error: err})
		return
	}

	// A publish of the box's shell is not a port: the session runs in
	// the box, and what the client talks to is this machine's SSH
	// endpoint.
	if msg.Kind == api.PublishKindShell {
		c.assignShell(ctx, conn, msg)
		return
	}

	// The box is named by its id: a name is unique per account, and two
	// accounts may each own a box called "web".
	//
	// How long the box may sit idle is the platform's business: it is the
	// one that decides when a box falls asleep. The machine is told what
	// to do, not when.
	//
	// The box is started first: a published port is a port of a box that
	// is running. A box that is already being booted is joined, not
	// booted again.
	_, err := c.ensureRunning(ctx, msg)
	if err != nil {
		c.logf("could not run the box %s: %v", msg.Box, err)
		// The box could not be started. The platform is told, so the
		// box's state says what happened and not only that it is not
		// running.
		c.ReportState(msg.BoxID, api.BoxStateError, err.Error())
		c.reply(conn, Message{Type: TypePublished, ID: msg.ID, Error: err.Error()})
		return
	}

	// The connection into the box is made by the box: the port is a port
	// of the box, and the box has a network of its own. A service that
	// listens only on the box's loopback is not reachable from out here.
	dialer := func(ctx context.Context, refresh bool) (net.Conn, error) {
		if refresh {
			c.Sandbox.Refresh(msg.BoxID)
		}
		return c.Sandbox.Dial(ctx, msg.BoxID, "127.0.0.1", msg.Port)
	}

	// The box is running: the platform is told, so it knows the box
	// is awake.
	c.ReportState(msg.BoxID, api.BoxStateRunning, "the box came up")
	c.reportRunningNow()

	if err := c.Publisher.Publish(ctx, msg.ID, msg.BoxID, msg.Port, dialer); err != nil {
		c.logf("could not publish %s:%d: %v", msg.Box, msg.Port, err)
		c.reply(conn, Message{Type: TypePublished, ID: msg.ID, Error: err.Error()})
		return
	}

	c.logf("published %s:%d as %s", msg.Box, msg.Port, msg.ID)
	c.reply(conn, Message{Type: TypePublished, ID: msg.ID})
}

// assignShell publishes the box's shell.
//
// The session runs in the box: what the client talks to is this
// machine's SSH endpoint, and the box needs no sshd of its own.
//
// The box is started first. A session needs a machine to run on, and a
// box that is asleep is a box that has to be booted before anything can
// happen in it.
func (c *Client) assignShell(ctx context.Context, conn *websocket.Conn, msg Message) {
	if c.Sandbox == nil {
		err := "this machine has no sandbox to run boxes in"
		c.logf("could not publish the shell of %s: %s", msg.Box, err)
		c.reply(conn, Message{Type: TypePublished, ID: msg.ID, Error: err})
		return
	}
	if c.Publisher == nil || c.Publisher.Shell == nil {
		err := "this machine has no ssh endpoint"
		c.logf("could not publish the shell of %s: %s", msg.Box, err)
		c.reply(conn, Message{Type: TypePublished, ID: msg.ID, Error: err})
		return
	}

	_, err := c.ensureRunning(ctx, msg)
	if err != nil {
		c.logf("could not run the box %s: %v", msg.Box, err)
		c.ReportState(msg.BoxID, api.BoxStateError, err.Error())
		c.reply(conn, Message{Type: TypePublished, ID: msg.ID, Error: err.Error()})
		return
	}

	c.ReportState(msg.BoxID, api.BoxStateRunning, "the box came up")
	c.reportRunningNow()

	if err := c.Publisher.PublishShell(ctx, msg.ID, msg.BoxID); err != nil {
		c.logf("could not publish the shell of %s: %v", msg.Box, err)
		c.reply(conn, Message{Type: TypePublished, ID: msg.ID, Error: err.Error()})
		return
	}

	c.logf("published the shell of %s as %s", msg.Box, msg.ID)
	c.reply(conn, Message{Type: TypePublished, ID: msg.ID})
}

// registerBox publishes a port of a box that is already running.
//
// It is publish's half of the data link, and it is deliberately not
// assign: a public publish does not start anything. The platform says
// "this name points at this port of this box", and the box has to be up
// already — a box that is asleep gets no registration, and the first
// public connection wakes it.
//
// The registration runs on its own: it dials the gateway, and the
// control channel must not be held still while it does.
func (c *Client) registerBox(conn *websocket.Conn, msg Message) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), registerTimeout)
		defer cancel()

		if c.Sandbox == nil || c.Publisher == nil {
			c.reply(conn, Message{Type: TypePublished, ID: msg.ID,
				Error: "this machine cannot publish ports"})
			return
		}

		boxes, err := c.Sandbox.Running(ctx)
		if err != nil {
			c.reply(conn, Message{Type: TypePublished, ID: msg.ID, Error: err.Error()})
			return
		}
		if !containsBox(boxes, msg.BoxID) {
			// The box is not running. Publishing it would be a name
			// that leads nowhere; the platform wakes the box when
			// somebody actually connects.
			c.reply(conn, Message{Type: TypePublished, ID: msg.ID,
				Error: "the box is not running"})
			return
		}

		dialer := func(ctx context.Context, refresh bool) (net.Conn, error) {
			if refresh {
				c.Sandbox.Refresh(msg.BoxID)
			}
			return c.Sandbox.Dial(ctx, msg.BoxID, "127.0.0.1", msg.Port)
		}

		if err := c.Publisher.Publish(ctx, msg.ID, msg.BoxID, msg.Port, dialer); err != nil {
			c.logf("could not register %s:%d: %v", msg.Box, msg.Port, err)
			c.reply(conn, Message{Type: TypePublished, ID: msg.ID, Error: err.Error()})
			return
		}

		c.logf("registered %s:%d as %s", msg.Box, msg.Port, msg.ID)
		c.reply(conn, Message{Type: TypePublished, ID: msg.ID})
	}()
}

// containsBox says whether a running set names a box.
func containsBox(boxes []string, id string) bool {
	for _, box := range boxes {
		if box == id {
			return true
		}
	}
	return false
}

// unassign stops publishing a port.
//
// The box keeps running: a client that goes away does not take the box
// with it.
func (c *Client) unassign(msg Message) {
	c.Publisher.Unpublish(msg.ID)
}

// removeBox takes a box away.
//
// The platform says so when a box is deleted: the machine stops the box
// and takes its files away with it.
//
// The removal runs on its own. A box takes a moment to stop, and the
// control channel must not be held still while it does: other boxes are
// still being served. It also runs on the machine's own context, not
// the connection's: a box that is being deleted is deleted even if the
// connection drops in the middle of it.
func (c *Client) removeBox(msg Message) {
	if c.Sandbox == nil {
		c.logf("could not take the box %s away: this machine has no sandbox to run boxes in", msg.Box)
		c.reportRemoved(msg.BoxID, fmt.Errorf("this machine has no sandbox to run boxes in"))
		return
	}

	if c.Publisher != nil {
		c.Publisher.UnpublishBox(msg.BoxID)
	}

	name := msg.Box
	box := msg.BoxID

	c.removing.Add(1)
	go func() {
		defer c.removing.Done()

		ctx, cancel := context.WithTimeout(context.Background(), removeTimeout)
		defer cancel()

		// Stop the container first; then finish the root block's final
		// checkpoint and unmount it before taking the box's files away.
		// The block is mounted at boxes/<box>/rootfs, so removing the
		// box directory while it is still mounted would delete the
		// filesystem inside the block.
		if err := c.Sandbox.Stop(ctx, box); err != nil {
			c.logf("could not take the box %s away: %v", name, err)
			c.reportRemoved(box, fmt.Errorf("the box could not be taken away: %w", err))
			return
		}
		closeCtx, closeCancel := context.WithTimeout(context.Background(), time.Minute)
		closeErr := c.closeBlock(closeCtx, box)
		closeCancel()
		if closeErr != nil {
			c.logf("could not finish the root block of the box %s: %v", name, closeErr)
			c.reportRemoved(box, fmt.Errorf("the root block could not be finished: %w", closeErr))
			return
		}
		if err := c.Sandbox.Remove(ctx, box); err != nil {
			c.logf("could not take the box %s away: %v", name, err)
			c.reportRemoved(box, fmt.Errorf("the box could not be taken away: %w", err))
			return
		}
		c.logf("removed the box %s", name)
		c.reportRemoved(box, nil)
		c.reportRunningNow()
	}()
}

// reportRemoved tells the platform that the box has been taken away, or
// why it could not be. The platform waits for this before it deletes the
// box's record and releases its root block's binding.
func (c *Client) reportRemoved(boxID string, err error) {
	if strings.TrimSpace(boxID) == "" {
		return
	}
	c.connMu.Lock()
	conn := c.conn
	c.connMu.Unlock()
	if conn == nil {
		return
	}
	msg := Message{Type: TypeRemoved, BoxID: boxID}
	if err != nil {
		msg.Error = err.Error()
	}
	raw, encErr := Encode(msg)
	if encErr != nil {
		return
	}
	c.writeMu.Lock()
	conn.WriteMessage(websocket.TextMessage, raw)
	c.writeMu.Unlock()
}

// releaseBox lets a box go.
//
// The box has moved to another machine of the fleet. The files are the
// same files — the fleet directory is on a shared filesystem — so this
// machine's container has to stop: two containers writing to one box's
// files would ruin the box.
//
// The files stay where they are. The box is asleep here, and the
// machine that carries it now has them.
func (c *Client) releaseBox(msg Message) {
	if c.Sandbox == nil {
		return
	}

	if c.Publisher != nil {
		c.Publisher.UnpublishBox(msg.BoxID)
	}

	name := msg.Box
	box := msg.BoxID

	c.removing.Add(1)
	go func() {
		defer c.removing.Done()

		ctx, cancel := context.WithTimeout(context.Background(), removeTimeout)
		defer cancel()

		if err := c.Sandbox.Stop(ctx, box); err != nil {
			c.logf("could not let the box %s go: %v", name, err)
			return
		}
		closeCtx, closeCancel := context.WithTimeout(context.Background(), time.Minute)
		_ = c.closeBlock(closeCtx, box)
		closeCancel()
		// The box is asleep here. It runs on another machine now.
		c.ReportState(box, api.BoxStateSuspend, "the box runs on another machine now")
		c.logf("let the box %s go — it runs on another machine now", name)
		c.reportRunningNow()
	}()
}

// ReportState tells the platform what state a box is in.
//
// The states a box is in live in the api package: they are what the
// platform says out loud — running, suspend or error. The machine says
// them, and the platform keeps them: a box that nobody is using is
// asleep, and a sleeping box has to be woken before it can be reached.
//
// The message says why, when there is a why: what went wrong, or what
// the box did. The platform writes it down with the event.
func (c *Client) ReportState(box, state, message string) {
	if strings.TrimSpace(box) == "" || strings.TrimSpace(state) == "" {
		return
	}

	c.connMu.Lock()
	conn := c.conn
	c.connMu.Unlock()
	if conn == nil {
		return
	}

	raw, err := Encode(Message{Type: TypeState, BoxID: box, State: state, Message: message})
	if err != nil {
		return
	}

	c.writeMu.Lock()
	conn.WriteMessage(websocket.TextMessage, raw)
	c.writeMu.Unlock()

}

// runningTimeout is how long the runtime may take to say what it has
// running.
//
// It is a question for the machine's own runtime, so it should be quick;
// a runtime that hangs must not hold the machine still.
const runningTimeout = 10 * time.Second

// reportRunning tells the platform which boxes the machine has running.
//
// The runtime is asked every time: the machine's own memory is not good
// enough, because what matters is what is up now, not what the machine
// meant to start.
func (c *Client) reportRunning(conn *websocket.Conn) {
	if conn == nil || c.Sandbox == nil {
		return
	}

	c.runningMu.Lock()
	defer c.runningMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), runningTimeout)
	defer cancel()
	boxes, err := c.Sandbox.Running(ctx)
	if err != nil {
		c.logf("could not say what this machine is running: %v", err)
		return
	}

	raw, err := Encode(Message{Type: TypeRunning, Boxes: boxes})
	if err != nil {
		return
	}
	c.writeMu.Lock()
	conn.WriteMessage(websocket.TextMessage, raw)
	c.writeMu.Unlock()
}

// reportRunningNow reports the running set on the current connection.
func (c *Client) reportRunningNow() {
	c.connMu.Lock()
	conn := c.conn
	c.connMu.Unlock()

	c.reportRunning(conn)
}

// keepRunning reports the running set from time to time.
//
// A container can fall over on its own, and nothing tells the machine
// when it does. So the machine says what it has every so often, and the
// platform finds out.
func (c *Client) keepRunning(conn *websocket.Conn, stop <-chan struct{}) {
	ticker := time.NewTicker(runningEvery)
	defer ticker.Stop()

	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			c.reportRunning(conn)
		}
	}
}

// reply sends one frame back to the platform.
func (c *Client) reply(conn *websocket.Conn, msg Message) {
	raw, err := Encode(msg)
	if err != nil {
		return
	}
	// A WebSocket allows one writer at a time, and the state and
	// running frames are written from the machine's own goroutines.
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	conn.WriteMessage(websocket.TextMessage, raw)
}

// Close closes everything the machine holds open.
//
// Boxes without a root block keep running: they are containers, and a machine
// that loses its control connection has not lost its work. A box whose root
// block is mounted here cannot keep running: the NBD server for that block is
// this process, so Close stops the box and closes the block cleanly (unmount,
// disconnect NBD and final checkpoint) before returning.
func (c *Client) Close() {
	if c.Publisher != nil {
		c.Publisher.Close()
	}

	// The boxes that are being taken away are waited for: the machine
	// does not go while a container is half stopped.
	c.removing.Wait()

	// No new root block may be mounted once shutdown starts. A mount that
	// was already in flight sees closing and closes its own handle before
	// releasing blockMountMu, so waiting for that lock makes sure no NBD
	// device is left behind when Close returns.
	c.blockMu.Lock()
	c.closing = true
	c.blockMu.Unlock()
	c.blockMountMu.Lock()
	c.blockMountMu.Unlock()

	// The handles are taken out of the map under the lock so a concurrent
	// closeBlock cannot close one of them twice.
	c.blockMu.Lock()
	handles := c.blockHandles
	c.blockHandles = nil
	c.blockMu.Unlock()

	if len(handles) > 0 {
		var wg sync.WaitGroup
		for boxID, h := range handles {
			wg.Add(1)
			go func(boxID string, h BlockHandle) {
				defer wg.Done()
				c.closeBoxBlockWhileShuttingDown(boxID, h)
			}(boxID, h)
		}
		wg.Wait()
	}

	// A stand-in sandbox holds its listeners in this process, and they
	// go with it. A podman sandbox has nothing to close: its containers
	// without root blocks are the boxes, and they stay up.
	if closer, ok := c.Sandbox.(io.Closer); ok {
		closer.Close()
	}
}

// logf writes one log line, if logging is on.
func (c *Client) logf(format string, args ...any) {
	if c.Logf != nil {
		c.Logf(format, args...)
	}
}

// defaultDial opens the control channel.
func defaultDial(ctx context.Context, url string, header http.Header) (*websocket.Conn, *http.Response, error) {
	dialer := websocket.Dialer{
		HandshakeTimeout: 10 * time.Second,
		Proxy:            nil,
	}
	conn, resp, err := dialer.DialContext(ctx, url, header)
	if err != nil {
		return nil, resp, fmt.Errorf("connect to the control channel %s: %w", url, err)
	}
	return conn, resp, nil
}

// controlPath is the path of the control connection.
//
// It is what the handshake is signed over: the path as it goes on the
// wire, exactly as the platform reads it off the request line.
func controlPath(rawURL string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("the control URL %q is not a URL: %w", rawURL, err)
	}
	path := u.EscapedPath()
	if u.RawQuery != "" {
		path += "?" + u.RawQuery
	}
	return path, nil
}
