package node

import (
	"context"
	"fmt"
	"net"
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

	mu        sync.Mutex
	listeners map[string]net.Listener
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
		case TypePing:
			c.reply(conn, Message{Type: TypePong})
		default:
			c.logf("the platform sent %q, which the machine does not know", msg.Type)
		}
	}
}

// assign publishes a port, and says whether it worked.
//
// The machine's own side of the port is a stand-in for the box that runs
// here: in a real deployment it would be the container's port.
func (c *Client) assign(ctx context.Context, conn *websocket.Conn, msg Message) {
	ln, err := sandbox.Listen(msg.Box, msg.Port)
	if err != nil {
		c.logf("could not open the local side of %s:%d: %v", msg.Box, msg.Port, err)
		c.reply(conn, Message{Type: TypePublished, ID: msg.ID, Error: err.Error()})
		return
	}

	c.mu.Lock()
	if c.listeners == nil {
		c.listeners = map[string]net.Listener{}
	}
	if old, ok := c.listeners[msg.ID]; ok {
		old.Close()
	}
	c.listeners[msg.ID] = ln
	c.mu.Unlock()

	if err := c.Publisher.Publish(ctx, msg.ID, msg.Port, ln.Addr().String()); err != nil {
		c.logf("could not publish %s:%d: %v", msg.Box, msg.Port, err)
		ln.Close()
		c.reply(conn, Message{Type: TypePublished, ID: msg.ID, Error: err.Error()})
		return
	}

	c.logf("published %s:%d as %s", msg.Box, msg.Port, msg.ID)
	c.reply(conn, Message{Type: TypePublished, ID: msg.ID})
}

// unassign stops publishing a port.
func (c *Client) unassign(msg Message) {
	c.Publisher.Unpublish(msg.ID)

	c.mu.Lock()
	ln, ok := c.listeners[msg.ID]
	delete(c.listeners, msg.ID)
	c.mu.Unlock()
	if ok {
		ln.Close()
	}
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
func (c *Client) Close() {
	if c.Publisher != nil {
		c.Publisher.Close()
	}

	c.mu.Lock()
	listeners := c.listeners
	c.listeners = map[string]net.Listener{}
	c.mu.Unlock()
	for _, ln := range listeners {
		ln.Close()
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
