// Package node speaks the platform's node control channel.
//
// A node is a machine that serves a fleet. It holds **one** connection to
// the platform and keeps it open: while the connection is there the node
// is online, and when it drops the platform marks the node lost. There is
// no heartbeat timer to tune and no check-in to miss — the connection *is*
// the heartbeat.
//
// The connection is a WebSocket to the same server the API is on — there
// is no second listener, no second port and no address to look up. The
// node dials the platform, upgrades, and stays there.
//
// The shapes:
//
//	node -> platform:  {"type":"hello","fleet":"team","host":"web-01",…}
//	platform -> node:  {"type":"assign","id":"pub-x","box_id":"box_y","box":"web","port":80}
//	platform -> node:  {"type":"assign","id":"pub-x","box_id":"box_y","box":"web","kind":"shell"}
//	platform -> node:  {"type":"welcome","node_id":"nod_x","fleet":"team","gateway":"host:port"}
//	platform -> node:  {"type":"start","box_id":"box_y","box":"web"}
//	platform -> node:  {"type":"assign","id":"pub-x","box_id":"box_y","box":"web","port":80}
//	node -> platform:  {"type":"published","id":"pub-x"}
//	platform -> node:  {"type":"unassign","id":"pub-x"}
//	platform -> node:  {"type":"remove","box_id":"box_y","box":"web"}
//	node -> platform:  {"type":"removed","box_id":"box_y"}
//	node -> platform:  {"type":"state","box_id":"box_y","state":"suspend"}
//	node -> platform:  {"type":"running","boxes":["box_y","box_z"]}
//	platform -> node:  {"type":"release","box_id":"box_y","box":"web"}
//	platform -> node:  {"type":"sleep","box_id":"box_y","box":"web","idle_seconds":300}
//	platform -> node:  {"type":"ping"}
//	node -> platform:  {"type":"pong"}
//	platform -> node:  {"type":"error","error":"…"}
//
// **What the machine says is running.** The machine reports the boxes it
// has running, and that list is the truth: the platform's own picture is
// kept up to date by the state frames, and it goes stale the moment a
// machine restarts and comes back without its containers. A box the
// machine does not have is a box that is not running, and the platform
// takes it back.
//
// **Who is asking.** The node signs its handshake with its project's key,
// the same way every other request does. The project buys a
// client certificate at the platform, and that certificate — not the key
// — is what the gateway sees when the node publishes a port to it.
//
// The two links a node holds:
//
//   - this one, to the platform: control. Who am I, what should I publish.
//   - one to the gateway, per published port: data. See publish.go.
package node

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

// The frame types on the control channel.
const (
	// TypeHello is what the node says first.
	TypeHello = "hello"
	// TypeWelcome is what the platform answers with.
	TypeWelcome = "welcome"
	// TypeAssign asks the node to publish a port.
	TypeAssign = "assign"
	// TypeRegister asks the node to publish a port it is already
	// running.
	//
	// It is the difference between "make this reachable" and "make the
	// box run": publish does not start a box. A box that is not running
	// is left asleep, and the first public connection wakes it.
	TypeRegister = "register"
	// TypeStart asks the node to start a box.
	//
	// It is what the platform sends when a box is made: a new box is
	// not asleep, it is a machine that has to be booted. No port is
	// named — nothing is being published yet.
	TypeStart = "start"
	// TypePublished says the node published it.
	TypePublished = "published"
	// TypeUnassign tells the node to stop publishing.
	TypeUnassign = "unassign"
	// TypeRemove tells the node to take a box away.
	TypeRemove = "remove"
	// TypeRemoved says the node has taken a box away.
	//
	// It is sent after the container is gone and the box's root block,
	// when it has one, has finished its final checkpoint and released its
	// writer. The platform waits for this frame before it unbinds and
	// deletes the box: a block's last writes must be on their way before
	// the platform forgets who its writer was.
	TypeRemoved = "removed"
	// TypeSleep tells the node to put a box to sleep.
	//
	// The platform decides: it knows which boxes nobody is connected to
	// and what has happened to them. The machine carries it out — it is
	// the one that has the container.
	TypeSleep = "sleep"
	// TypeState says what state a box is in.
	//
	// A box that nobody is using is put to sleep, and the platform is
	// told: a box that is asleep is a box that has to be woken before
	// it can be reached.
	TypeState = "state"
	// TypeRunning says which boxes the machine has running.
	//
	// It is the machine's own list, and it is the truth: a box that is
	// not on it is not running, whatever the platform thinks. The
	// machine says it when it connects, when a box comes up or goes to
	// sleep, and from time to time.
	TypeRunning = "running"
	// TypeRelease tells the node to let a box go.
	//
	// The box has moved to another machine of the fleet, and the
	// files are the same files — the fleet directory is shared. The
	// container on this machine has to stop, or two machines would
	// write to one box's files.
	TypeRelease = "release"
	// TypeError is what the platform says when it will not have the
	// machine.
	//
	// It is the last frame on the connection: there is nothing to say
	// to a machine the platform does not want.
	TypeError = "error"
	// TypePing and TypePong keep the connection honest.
	TypePing = "ping"
	TypePong = "pong"
)

// ControlPath is where the control channel lives.
//
// It is on the same server as the API, so the /api/v1 prefix works the
// same way: the platform server accepts it with and without.
const ControlPath = "/nodes/connect"

// BlockStart says how a box's root block is mounted.
type BlockStart struct {
	ID     string
	Name   string
	FS     string
	Size   int64
	Empty  bool
	Writer string
	Ticket string
}

// BlockHandle is a mounted root block on a node.
type BlockHandle interface {
	Rootfs() string
	Close(ctx context.Context) error
}

// BlockMounter mounts a box's root block on a node.
type BlockMounter interface {
	MountRoot(ctx context.Context, boxID, mountpoint string, spec BlockStart) (BlockHandle, error)
}

// Message is any frame on the control channel.
//
// The frames are few and the channel is JSON, so one struct carries them
// all: the type says which fields mean something.
type Message struct {
	// Type says what the frame is.
	Type string `json:"type"`

	// hello: which fleet this machine serves.
	Fleet string `json:"fleet,omitempty"`
	Host  string `json:"host,omitempty"`

	// hello: what the machine is.
	Hostname      string `json:"hostname,omitempty"`
	OS            string `json:"os,omitempty"`
	DaemonVersion string `json:"daemon_version,omitempty"`
	CPUs          int    `json:"cpus,omitempty"`
	MemoryMiB     int    `json:"memory_mib,omitempty"`

	// hello: where the machine keeps its boxes.
	//
	// SharedFS says the machine's fleet directory is on a shared
	// filesystem — JuiceFS — where another machine of the same fleet
	// sees the same files. A box that moves between machines keeps
	// its files only when that is true, so the platform asks before
	// it lets a second machine join a fleet.
	SharedFS bool `json:"shared_fs,omitempty"`

	// welcome: who the platform thinks this node is, and where the
	// gateway is.
	NodeID  string `json:"node_id,omitempty"`
	Gateway string `json:"gateway,omitempty"`

	// welcome: how big the fleet's boxes are. The machine tells the
	// runtime, so a box of this fleet gets this much of the machine.
	BoxCPUs      int `json:"box_cpus,omitempty"`
	BoxMemoryMiB int `json:"box_memory_mib,omitempty"`

	// welcome: how long a box of this fleet may sit idle before it is
	// put to sleep. Zero means it never sleeps.
	//
	// The welcome says what the fleet's rule is; the sleep says how
	// long the box sat idle before the platform put it to sleep. The
	// rule itself is the platform's business — it is the one that
	// decides — so it is not repeated on every box.
	IdleSeconds int `json:"idle_seconds,omitempty"`

	// assign: what kind of publish this is.
	//
	// A port publish opens a port of the box; a shell publish opens the
	// box itself, and the session it carries runs in the box.
	Kind string `json:"kind,omitempty"`

	// assign, unassign, published and remove: which publish this is
	// about.
	ID string `json:"id,omitempty"`
	// BoxID is the box's identity. A box's name is unique per account,
	// not across the platform — two accounts may each own a box called
	// "web" — and the machine has to tell them apart, so it is told the
	// id.
	BoxID string `json:"box_id,omitempty"`
	// Box is the box's name, for display.
	Box  string `json:"box,omitempty"`
	Port int    `json:"port,omitempty"`

	// start/assign: the box's root block, when it has one.
	BlockID     string `json:"block_id,omitempty"`
	BlockName   string `json:"block_name,omitempty"`
	BlockFS     string `json:"block_fs,omitempty"`
	BlockSize   int64  `json:"block_size,omitempty"`
	BlockEmpty  bool   `json:"block_empty,omitempty"`
	BlockWriter string `json:"block_writer,omitempty"`
	BlockTicket string `json:"block_ticket,omitempty"`

	// state: what state the box is in.
	State string `json:"state,omitempty"`
	// state: why, when there is a why. What went wrong, or what the
	// box did. The platform writes it down with the event.
	Message string `json:"message,omitempty"`

	// running: the boxes the machine has running.
	//
	// The machine's own list. It is what the platform checks its own
	// picture against, so it has to name the boxes the way the platform
	// knows them — by their ids.
	Boxes []string `json:"boxes,omitempty"`

	// published: what went wrong, if anything.
	Error string `json:"error,omitempty"`
}

// Encode writes a message as JSON.
func Encode(msg Message) ([]byte, error) {
	raw, err := json.Marshal(msg)
	if err != nil {
		return nil, fmt.Errorf("encode the control message: %w", err)
	}
	return raw, nil
}

// Decode reads a message from JSON.
func Decode(raw []byte) (Message, error) {
	var msg Message
	if err := json.Unmarshal(raw, &msg); err != nil {
		return Message{}, fmt.Errorf("decode the control message: %w", err)
	}
	if msg.Type == "" {
		return Message{}, fmt.Errorf("the control message has no type")
	}
	return msg, nil
}

// ControlURL turns a platform endpoint into the control channel's URL.
//
// The endpoint is the one the client uses for the API, so the node needs
// no address of its own: it asks the platform where the gateway is, in the
// welcome frame.
func ControlURL(endpoint string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if trimmed == "" {
		return "", fmt.Errorf("the platform endpoint is empty")
	}

	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("the platform endpoint %q is not a URL: %w", endpoint, err)
	}
	switch u.Scheme {
	case "https", "wss":
		u.Scheme = "wss"
	case "http", "ws":
		u.Scheme = "ws"
	default:
		return "", fmt.Errorf("the platform endpoint %q is not an HTTP endpoint", endpoint)
	}

	u.Path = strings.TrimRight(u.Path, "/") + ControlPath
	return u.String(), nil
}
