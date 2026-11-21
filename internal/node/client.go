package node

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"tnthub.com/tnt/internal/sandbox"
)

// reconnectWait is how long the machine waits before dialling again.
//
// A moment, so a platform that is down does not turn into a spin.
const reconnectWait = 2 * time.Second

// removeTimeout is how long a box that is being taken away may take.
//
// A box is stopped and its files are removed; that is work, and it is
// work that must not go on forever. A box that cannot be taken away in
// this time is a box the machine reports as still being there.
const removeTimeout = 30 * time.Second

// Client is a machine's side of the control channel.
//
// It holds one WebSocket to the platform, says hello, and then does what
// the platform tells it: publish this port, stop publishing that one.
type Client struct {
	// URL is the control channel's URL.
	URL string

	// Token authenticates the machine.
	Token string

	// Publisher opens the tunnels the platform asks for.
	Publisher *Publisher

	// Sandbox runs the boxes this machine carries. It is what makes a
	// box runnable and says where to reach it.
	Sandbox sandbox.Sandbox

	// Fleet and Host say which fleet this machine serves.
	Fleet string
	Host  string

	// The facts about this machine, reported in the hello frame.
	Hostname      string
	OS            string
	DaemonVersion string
	CPUs          int
	MemoryMiB     int

	// Dial opens the WebSocket. nil means the default dialer.
	Dial func(ctx context.Context, url string, header http.Header) (*websocket.Conn, *http.Response, error)

	// Logf writes a line to the log. nil means no logging.
	Logf func(format string, args ...any)

	// removing counts the boxes that are being taken away. The machine
	// waits for them before it goes: a box that is half removed is
	// worse than a machine that took a moment longer to stop.
	removing sync.WaitGroup
}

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
	header.Set("Authorization", "Bearer "+c.Token)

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
	c.logf("connected fleet=%s host=%s node=%s", c.Fleet, c.Host, welcome.NodeID)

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
		case TypeUnassign:
			c.unassign(msg)
		case TypeRemove:
			c.removeBox(msg)
		case TypePing:
			c.reply(conn, Message{Type: TypePong})
		default:
			c.logf("the platform sent %q, which the machine does not know", msg.Type)
		}
	}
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

	// The box is named by its id: a name is unique per account, and two
	// accounts may each own a box called "web".
	resolver := func(ctx context.Context, refresh bool) (string, error) {
		if refresh {
			c.Sandbox.Refresh(msg.BoxID)
		}
		return c.Sandbox.Ensure(ctx, msg.BoxID, msg.Port)
	}

	if _, err := resolver(ctx, false); err != nil {
		c.logf("could not run the box %s: %v", msg.Box, err)
		c.reply(conn, Message{Type: TypePublished, ID: msg.ID, Error: err.Error()})
		return
	}

	if err := c.Publisher.Publish(ctx, msg.ID, msg.Port, resolver); err != nil {
		c.logf("could not publish %s:%d: %v", msg.Box, msg.Port, err)
		c.reply(conn, Message{Type: TypePublished, ID: msg.ID, Error: err.Error()})
		return
	}

	c.logf("published %s:%d as %s", msg.Box, msg.Port, msg.ID)
	c.reply(conn, Message{Type: TypePublished, ID: msg.ID})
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
		return
	}

	name := msg.Box
	box := msg.BoxID

	c.removing.Add(1)
	go func() {
		defer c.removing.Done()

		ctx, cancel := context.WithTimeout(context.Background(), removeTimeout)
		defer cancel()

		if err := c.Sandbox.Remove(ctx, box); err != nil {
			c.logf("could not take the box %s away: %v", name, err)
			return
		}
		c.logf("removed the box %s", name)
	}()
}

// reply sends one frame back to the platform.
func (c *Client) reply(conn *websocket.Conn, msg Message) {
	raw, err := Encode(msg)
	if err != nil {
		return
	}
	conn.WriteMessage(websocket.TextMessage, raw)
}

// Close closes everything the machine holds open.
//
// The boxes keep running: they are containers, and a machine that loses
// its control connection has not lost its work.
func (c *Client) Close() {
	if c.Publisher != nil {
		c.Publisher.Close()
	}

	// The boxes that are being taken away are waited for: the machine
	// does not go while a container is half stopped.
	c.removing.Wait()

	// A stand-in sandbox holds its listeners in this process, and they
	// go with it. A podman sandbox has nothing to close: its containers
	// are the boxes, and they stay up.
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
