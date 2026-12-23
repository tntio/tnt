package cli

import (
	"fmt"
	"io"
	"strings"

	"gitea.com/tnthub/tnt/internal/api"
)

// wantsHelp says whether the command line asks for help.
//
// `-h` and `--help` are accepted anywhere: `tnt box --help` and
// `tnt box create --help` are how the groups and the commands explain
// themselves, and `tnt --help` is the same as `tnt help`.
func wantsHelp(args []string) bool {
	for _, arg := range args {
		if arg == "-h" || arg == "--help" {
			return true
		}
	}
	return false
}

// helpPath is the help asked for with the word `help` instead of a flag.
//
// `tnt help box create` and `tnt box help` are both accepted: the word
// may lead, or it may follow a command. Only a group takes the trailing
// form — `tnt box create help` is a box named "help", not a question.
func helpPath(rest []string) ([]string, bool) {
	if len(rest) == 0 {
		return nil, false
	}
	if rest[0] == "help" {
		return rest[1:], true
	}
	if len(rest) == 2 && rest[1] == "help" {
		if kind, ok := helpTopics[rest[0]]; ok && kind == helpOfGroup {
			return rest[:1], true
		}
		// A command that has no subcommands still takes the word:
		// `tnt server help` reads the same as `tnt server --help`.
		if _, ok := helpTopics[rest[0]]; ok {
			return rest[:1], true
		}
	}
	return nil, false
}

// helpKind says what a help topic is: a group, whose next word is a
// subcommand, or a command that takes arguments.
type helpKind int

const (
	helpOfGroup helpKind = iota
	helpOfLeaf
)

// helpTopics is every path that has help. It is the index printHelp uses:
// a path is shortened until it names one of these, and a group may not be
// followed by a word it does not know.
var helpTopics = map[string]helpKind{
	"box":   helpOfGroup,
	"block": helpOfGroup,
	"fleet": helpOfGroup,

	"project":         helpOfGroup,
	"project create":  helpOfLeaf,
	"project list":    helpOfLeaf,
	"project use":     helpOfLeaf,
	"project current": helpOfLeaf,
	"project rotate":  helpOfLeaf,
	"project forget":  helpOfLeaf,
	"project delete":  helpOfLeaf,

	"box create":       helpOfLeaf,
	"box list":         helpOfLeaf,
	"box delete":       helpOfLeaf,
	"box start":        helpOfLeaf,
	"box stop":         helpOfLeaf,
	"box events":       helpOfLeaf,
	"box connections":  helpOfLeaf,
	"box port-forward": helpOfLeaf,
	"box publish":      helpOfLeaf,
	"box unpublish":    helpOfLeaf,
	"box ssh":          helpOfLeaf,

	"block create":  helpOfLeaf,
	"block resize":  helpOfLeaf,
	"block fork":    helpOfLeaf,
	"block list":    helpOfLeaf,
	"block show":    helpOfLeaf,
	"block inspect": helpOfLeaf,
	"block delete":  helpOfLeaf,
	"block public":  helpOfLeaf,
	"block mount":   helpOfLeaf,
	"block umount":  helpOfLeaf,
	"block recover": helpOfLeaf,
	"block export":  helpOfLeaf,
	"block import":  helpOfLeaf,
	"block compact": helpOfLeaf,
	"block cache":   helpOfLeaf,

	"fleet create":          helpOfLeaf,
	"fleet list":            helpOfLeaf,
	"fleet join":            helpOfLeaf,
	"fleet delete":          helpOfLeaf,
	"fleet connect":         helpOfLeaf,
	"fleet disconnect":      helpOfLeaf,
	"fleet node":            helpOfLeaf,
	"fleet service":         helpOfGroup,
	"fleet service install": helpOfLeaf,
	"fleet service start":   helpOfLeaf,
	"fleet service stop":    helpOfLeaf,
	"fleet service status":  helpOfLeaf,

	"server":                 helpOfLeaf,
	"server service":         helpOfGroup,
	"server service install": helpOfLeaf,
	"server service start":   helpOfLeaf,
	"server service stop":    helpOfLeaf,
	"server service status":  helpOfLeaf,

	"gateway":                 helpOfLeaf,
	"gateway service":         helpOfGroup,
	"gateway service install": helpOfLeaf,
	"gateway service start":   helpOfLeaf,
	"gateway service stop":    helpOfLeaf,
	"gateway service status":  helpOfLeaf,

	"version": helpOfLeaf,
	"help":    helpOfLeaf,
}

// printHelp writes the help for a command path.
//
// The path is what was typed before the flags: `tnt box create --help`
// gives ["box", "create"], and a trailing argument is dropped as long as
// the rest names a command — `tnt box create web --help` is help for
// create.
//
// It returns false when the path names something the caller may not see,
// or does not name anything at all. The fleet group is the system project's
// tool, and to an ordinary project it does not exist — not in the help
// either.
func printHelp(w io.Writer, path []string, system bool) bool {
	if len(path) == 0 {
		topHelp(w, system)
		return true
	}
	if path[0] == "fleet" && !system {
		return false
	}
	if len(path) > 1 && path[0] == "block" && path[1] == "public" && !system {
		return false
	}

	for n := len(path); n > 0; n-- {
		key := strings.Join(path[:n], " ")
		kind, known := helpTopics[key]
		if !known {
			continue
		}
		// A group takes a subcommand, not an argument. `tnt box
		// frobnicate --help` is not help for box: it names a
		// subcommand that is not there.
		if n < len(path) && kind == helpOfGroup {
			return false
		}
		return writeHelpTopic(w, key, system)
	}
	return false
}

// writeHelpTopic writes the help of one known topic.
func writeHelpTopic(w io.Writer, key string, system bool) bool {
	switch key {
	case "project":
		projectHelp(w)
	case "project create":
		writeHelp(w, "tnt project create", "Create a project.", `  tnt project create <name> [--endpoint <url>]

Flags:
  --endpoint <url>      The platform to create the project on. Without it,
                        the project uses the remembered platform, or the
                        default platform (`+api.DefaultEndpoint+`). The address
                        may be the host alone: the /api/v1 prefix is added.

A project is a key pair. The private key is made here and never leaves;
the platform keeps the public half. The endpoint is remembered with the
project, so later commands do not repeat it.`)
	case "project list":
		writeHelp(w, "tnt project list", "List the projects this machine knows.", `  tnt project list`)
	case "project use":
		writeHelp(w, "tnt project use", "Make a project the current one.", `  tnt project use <name>`)
	case "project current":
		writeHelp(w, "tnt project current", "Show the project in use.", `  tnt project current`)
	case "project rotate":
		writeHelp(w, "tnt project rotate", "Replace a project's key.", `  tnt project rotate <name>

The old key stops working at once. That is how a leaked key is put out of
business.`)
	case "project forget":
		writeHelp(w, "tnt project forget", "Forget a project on this machine.", `  tnt project forget <name>

Only the local half goes: the project is still on the platform. Use
"tnt project delete" to take it away for good.`)
	case "project delete":
		writeHelp(w, "tnt project delete", "Delete a project from the platform.", `  tnt project delete <name>

A project that still holds boxes is not deleted: the boxes would lose
their owner.`)
	case "box":
		boxHelp(w)
	case "box create":
		writeHelp(w, "tnt box create", "Create a sandbox.", `  tnt box create <box-name> [--block <block> | --from <block>]

The name is a label: it does not have to be unique, and it does not have to
be a domain name. The id is what tells two boxes apart.

--block names your own block that becomes the box's root filesystem
directly. --from names a block to fork: a new block named after the box is
forked from it and becomes the root filesystem; the source may be your own
block or a public one. --from defaults to rootfs, so without either flag the
CLI forks the public block named rootfs into a new block named after the box.
--block and --from cannot be used together.

The platform picks the fleet and the machine: the newest fleet the account
may use, and the least loaded machine in it that still has room. A new box
is running; when every machine is full it waits in the waiting_capacity
state until one has room.`)
	case "box list":
		writeHelp(w, "tnt box list", "List the sandboxes you own.", `  tnt box list

Flags:
  --output <text|json>   Output format (default text)
  --json                 Shorthand for --output json`)
	case "box delete":
		writeHelp(w, "tnt box delete", "Delete a sandbox.", `  tnt box delete <box>

The box's files are removed with it. The machine stops its container.`)
	case "box start":
		writeHelp(w, "tnt box start", "Start a sandbox by hand.", `  tnt box start <box>

A box wakes up when somebody connects to it. This starts it now: the
platform puts it on a machine and tells that machine to boot it. The box
stays up until it is stopped, or until it falls asleep on its own.

The box may be named by its id or by its name.`)
	case "box stop":
		writeHelp(w, "tnt box stop", "Put a sandbox to sleep by hand.", `  tnt box stop <box>

The container stops and the files are kept: the box is asleep, not gone,
and the next start brings it back.

The box may be named by its id or by its name.`)
	case "box events":
		writeHelp(w, "tnt box events", "Show what happened to a sandbox, newest first.", `  tnt box events <box-name>

The last ten events are shown: created, running, suspend, error and moved.`)
	case "box connections":
		writeHelp(w, "tnt box connections", "Show who is connected to a sandbox right now.", `  tnt box connections <box-name>`)
	case "box port-forward":
		writeHelp(w, "tnt box port-forward", "Forward a local port to a port inside the box.", `  tnt box port-forward <box> [LOCAL:]REMOTE

  tnt box port-forward mybox 8080:80   # local 8080 -> remote 80
  tnt box port-forward mybox :80       # local port picked automatically
  tnt box port-forward mybox 9000      # local 9000 -> remote 9000`)
	case "box publish":
		writeHelp(w, "tnt box publish", "Publish a port to anybody who knows the name.", `  tnt box publish <box> <port> [--name <name>]
  tnt box publish list <box>

The name is the address, not a credential. A public publish terminates TLS
at the gateway, asks for no client certificate, and forwards the bytes to
the port inside the box. Publishing does not start the box: the first public
connection wakes it.

Without --name the platform picks a random pub-… name. A name somebody else
holds is refused, and the platform's own names (www, admin, docs, …) are
reserved.

  tnt box publish mybox 8080
  tnt box publish mybox 8080 --name demo
  tnt box publish list mybox`)
	case "box unpublish":
		writeHelp(w, "tnt box unpublish", "Take a public name away.", `  tnt box unpublish <box> <name>

The box itself is untouched. The record and the registration go, so the name
stops leading into the box.`)
	case "box ssh":
		writeHelp(w, "tnt box ssh", "Run a command in a box, over SSH.", `  tnt box ssh <box> [--stdio] [-- command]

The box needs no sshd of its own: the machine that carries it speaks the
SSH protocol, and the session runs in the box.

Examples:
  tnt box ssh mybox -- ls -l           # run a command in the box
  tnt box ssh mybox                    # a shell in the box
  tnt box ssh mybox --stdio            # the bytes are piped; the system's
                                       # own ssh does the talking
  tnt box ssh --print-config           # the ssh configuration to use

The exit code is the command's own.

Flags:
  --stdio               the bytes are piped straight through
  --print-config        print the ssh configuration that puts the ordinary
                        ssh into a box
  --forward [LOCAL:]PORT   forward a local port to a port inside the box
  --remote-forward PORT:ADDRESS:PORT
                        the machine listens on PORT, and what comes to it
                        goes to ADDRESS:PORT here
  --agent               let the client's ssh agent into the box
  --user NAME           the user the session runs as inside the box
  --sftp                the session is the sftp subsystem
  --tty                 give the session a terminal, even for a command
  --env NAME=VALUE      a variable for the session; may be given more than
                        once, and may carry several, separated by commas

With --stdio the bytes go straight through, so the ordinary ssh can be
used. Put this in ~/.ssh/config:

  Host *.tnthub
  	ProxyCommand tnt box ssh --stdio %h
  	StrictHostKeyChecking=no
  	UserKnownHostsFile=/dev/null
  	LogLevel ERROR

and then ssh mybox.tnthub goes into mybox.`)
	case "block":
		blockHelp(w, system)
	case "block create":
		writeHelp(w, "tnt block create", "Create an empty block.", `  tnt block create <block-name> [--size <size>] [--fs <fs>]

Flags:
  --size <size>   Size with a K/M/G/T suffix (default 10G, at most 16T)
  --fs <fs>       ext4 (default) or xfs`)
	case "block resize":
		writeHelp(w, "tnt block resize", "Grow a detached block.", `  tnt block resize <block> --size <size>

Resize grows the block's virtual size. The block must be detached: it
cannot be mounted, used by a running box or held by another writer.
Shrinking is not supported.

Only the size changes: the published head keeps its manifest. The
filesystem inside the block is grown to fill the new size the next time
the block is mounted writable or its box starts, and that mount publishes
the manifest with the new size. Until then a writer that does not grow
the filesystem refuses to publish, so nothing claims the new size early.

Flags:
  --size <size>   New size with a K/M/G/T suffix (at most 16T)`)
	case "block fork":
		writeHelp(w, "tnt block fork", "Fork a block from a parent.", `  tnt block fork <block-name> --from <block>

The fork starts from the parent's current published version, inherits its
filesystem and size, and copies no data. The parent may be your own block
or a public one.`)
	case "block list":
		writeHelp(w, "tnt block list", "List your blocks and public blocks.", `  tnt block list

Columns: NAME ID SIZE FS STATE ACCESS.`)
	case "block show":
		writeHelp(w, "tnt block show", "Show one block.", `  tnt block show <block>`)
	case "block inspect":
		writeHelp(w, "tnt block inspect", "Show a block's published head and metadata.", `  tnt block inspect <block>

This is a read-only view: it takes no writer lease and changes nothing. It
shows the head manifest, extents, packs, writer lease and staged objects,
and checks the object store that the head manifest and every pack it refers
to are there and the right size.

Integrity is ok when the published head can be read, and incomplete with
the first missing or short object otherwise. A block with no published head
is ok: there is nothing to read yet.`)
	case "block delete":
		writeHelp(w, "tnt block delete", "Delete a block.", `  tnt block delete <block>

A block bound to a box or attached to a writer cannot be deleted.`)
	case "block public":
		writeHelp(w, "tnt block public", "Make one of the system project's blocks public.", `  tnt block public <block>

Public blocks are visible to every project, and can only be forked. This
command is for the system project only.`)
	case "block mount":
		writeHelp(w, "tnt block mount", "Mount a block on this Linux machine.", `  tnt block mount <block> <mountpoint> [--read-only]

The command starts a background daemon, waits until the filesystem is
mounted, then returns. The daemon stays as the block's writer until
tnt block umount unmounts it, publishes the final checkpoint and releases
the block.

Flags:
  --read-only   Mount the block without taking the writer lease

With --read-only the block is mounted read-only from its current published
head. It does not claim the block, so it can also be mounted while another
writer or box is using it, and unmounting leaves the block untouched.`)
	case "block umount":
		writeHelp(w, "tnt block umount", "Unmount a block mounted by tnt.", `  tnt block umount <mountpoint> [--force]

The daemon unmounts the filesystem, publishes the final checkpoint and
releases the block.

Flags:
  --force   Put this machine back the way it was before the mount when the
            daemon cannot do it

--force runs the normal unmount first and says nothing extra when it works.
Only when the daemon is gone, stuck, or the mountpoint is still mounted does
it stop the daemon, unmount the mountpoint, detach the NBD device and take
away what the mount left behind, so that the block can be mounted again.
Unpublished writes may be lost. The daemon's log and the shared block cache
stay: neither keeps a block from being mounted.`)
	case "block recover":
		writeHelp(w, "tnt block recover", "Release a stale writer lease on a block.", `  tnt block recover <block> [--force]

Recover releases the block's writer lease and drops the writer's staged
uploads while keeping the published head. Without --force it only releases
a lease that has expired. With --force it also releases a lease that has not
expired yet; the old writer is fenced out and its unpublished writes are
discarded.

Recover checks that the head manifest and its packs still exist before it
releases the lease.

Flags:
  --force   Release the lease even if it has not expired`)
	case "block export":
		writeHelp(w, "tnt block export", "Export a block's published head as a raw image.", `  tnt block export <block> <file> [--force]

Export writes the block's current published head as a sparse raw image file
of the block's virtual size. It takes a reader pin, not the writer lease, so
it also works while another writer or box is using the block. The destination
must not exist unless --force is given.

Flags:
  --force   Overwrite the destination file if it exists`)
	case "block import":
		writeHelp(w, "tnt block import", "Import a raw image exported by tnt block export.", `  tnt block import <block> <file> [--force]

Import restores a raw sparse image produced by tnt block export into a block.
The image must be exactly the block's virtual size and match its filesystem.
A newly created empty block is imported into directly; an existing block's
published filesystem is replaced completely only with --force.

Flags:
  --force   Replace a block that already has a published filesystem`)
	case "block compact":
		writeHelp(w, "tnt block compact", "Compact a detached block's packs.", `  tnt block compact <block>

Compact takes a short writer lease, rewrites sparse packs and merges packs
into a new manifest, commits it and releases the block. The block must be
detached.`)
	case "block cache":
		writeHelp(w, "tnt block cache", "Inspect or clear the shared block range cache.", `  tnt block cache status
  tnt block cache clear
  tnt block cache prewarm <block>

Blocks cache immutable 1 MiB pack ranges on disk, shared by every mount
process on this machine (TNT_BLOCK_CACHE_DIR, default /var/cache/tnt/blocks
on Linux). Prewarm reads a block's live extents into that cache.`)
	case "fleet":
		fleetHelp(w)
	case "fleet create":
		writeHelp(w, "tnt fleet create", "Create a fleet.", `  tnt fleet create <fleet-name> [flags]

Flags:
  --idle-minutes <n>            How long a box may sit idle before it sleeps
  --cpus <n>                    How many CPUs each box gets
  --memory-mib <n>              How much memory each box gets, in MiB
  --oversubscription-ratio <f>  How full a machine may get (default 1.0)`)
	case "fleet list":
		writeHelp(w, "tnt fleet list", "List the fleets you manage.", `  tnt fleet list

The ACCESS column says what you may do with the fleet: member (your
project is on its member list), public (everybody may use it), or none
(neither — you manage the fleet, but you may not put boxes on it).`)
	case "fleet join":
		writeHelp(w, "tnt fleet join", "Put a project on a fleet's member list.", `  tnt fleet join <fleet-name> [--project <project-id>]

Without --project this puts the current project on the member list. With
--project it puts the named project id on the list, which may be any
project, including one belonging to somebody else. The caller is still the
current project (or TNT_PROJECT).

That is the right to put the project's boxes on the fleet's machines.
Creating a fleet grants nothing.`)
	case "fleet delete":
		writeHelp(w, "tnt fleet delete", "Delete a fleet you manage.", `  tnt fleet delete <fleet-name>`)
	case "fleet connect":
		writeHelp(w, "tnt fleet connect", "Join this machine to a fleet as a node.", `  tnt fleet connect [--fleet <fleet>] [--fleet-dir <dir>]

Flags:
  --fleet <fleet>       The fleet this machine joins
  --fleet-dir <dir>     Where the machine keeps the rootfs and the boxes

A fleet may have more than one machine only when every machine keeps that
directory on JuiceFS.`)
	case "fleet disconnect":
		writeHelp(w, "tnt fleet disconnect", "Take this machine out of the fleet.", `  tnt fleet disconnect`)
	case "fleet node":
		writeHelp(w, "tnt fleet node", "Hold the node connection open.", `  tnt fleet node [--fleet-dir <dir>] [--sandbox <mode>]

Flags:
  --fleet-dir <dir>     Where the machine keeps the rootfs and the boxes
  --sandbox <mode>      How the boxes are run: auto, podman or stub

The machine is a Linux machine with a rootful podman for the podman mode.
Every box gets a network of its own, so the boxes on one machine cannot
reach each other.`)
	case "fleet service", "fleet service install", "fleet service start", "fleet service stop", "fleet service status":
		writeHelp(w, "tnt fleet service", "Manage the fleet node service.", `  tnt fleet service install|start|stop|status [--fleet <fleet>] [--fleet-dir <dir>]`)
	case "server":
		writeHelp(w, "tnt server", "Serve the platform API locally.", `  tnt server [--config <path>]
  tnt server service install|start|stop|status

Flags:
  --config <path>   YAML configuration file (default ~/.config/tnt/server.yaml)

The configuration file holds every server option; there are no other
server flags. Fields left out take the defaults:

  server:
    address: 127.0.0.1:8080            # listen address; port 0 picks a free one
    gateway: 127.0.0.1:8443          # gateway address told to machines and clients
  database:
    dsn: root@tcp(127.0.0.1:4000)/tnt  # MySQL/TiDB DSN, or @/path/to/file
  blocks:
    repository: ""                     # s3://bucket or http://host:port/bucket
  logging:
    requests: true                     # false turns the request log off
  quotas:
    max_projects: 0                    # 0 = no limit; system project is exempt
    max_blocks_per_project: 0          # 0 = no limit
    max_block_size: ""                 # e.g. 100G; empty = no limit`)
	case "server service", "server service install", "server service start", "server service stop", "server service status":
		writeHelp(w, "tnt server service", "Manage the platform server service.", `  tnt server service install [--config <path>]
  tnt server service start|stop|status

Without --config, install writes a default server configuration into the
service directory.`)
	case "gateway":
		writeHelp(w, "tnt gateway", "Serve the box gateway locally.", `  tnt gateway [flags]
  tnt gateway service install|start|stop|status

Flags:
  --addr <host:port>     Listen address (default `+DefaultGatewayAddr+`)
  --state <dsn>          MySQL/TiDB DSN to serve, or @file (default root@tcp(127.0.0.1:4000)/tnt)
  --quiet                Do not log the tunnels`)
	case "gateway service", "gateway service install", "gateway service start", "gateway service stop", "gateway service status":
		writeHelp(w, "tnt gateway service", "Manage the gateway service.", `  tnt gateway service install|start|stop|status [--addr <host:port>] [--state <dsn>]`)
	case "version":
		writeHelp(w, "tnt version", "Print the version.", `  tnt version`)
	case "help":
		writeHelp(w, "tnt help", "Print help for a command.", `  tnt help [command [subcommand]]`)
	default:
		return false
	}
	return true
}

// topHelp is the help for `tnt`, `tnt help` and `tnt --help`.
//
// It lists the groups, not their commands: the commands explain themselves
// when asked. The fleet group is only shown to the system project: an
// ordinary project is never shown a command the platform would refuse.
func topHelp(w io.Writer, system bool) {
	fmt.Fprint(w, `tnt — TNTHub platform CLI

Usage:
  tnt <command> [args] [flags]

Commands:
  tnt project   Projects: create, list, use, current, rotate, forget, delete
  tnt box       Sandboxes: create, list, delete, start, stop, events, connections,
                port-forward, publish, unpublish, ssh
  tnt block     Blocks: create, fork, list, show, delete, mount, umount
  tnt server    Serve the platform API locally
  tnt gateway   Serve the box gateway locally
  tnt version   Print the version
  tnt help      Print help for a command
`)
	if system {
		fmt.Fprint(w, `  tnt fleet     Fleets and the machines that serve them
`)
	}
	fmt.Fprint(w, `
Common flags:
  --output <text|json>   Output format (default text)
  --json                 Shorthand for --output json

Run "tnt <command> --help" for the commands of a group, or
    "tnt <command> <subcommand> --help" for one command.
`)
}

// projectHelp is the project group's help.
func projectHelp(w io.Writer) {
	fmt.Fprint(w, `tnt project — projects

Usage:
  tnt project <command> [args] [flags]

Commands:
  tnt project create <name>          Create a project
  tnt project list                    List the projects this machine knows
  tnt project use <name>              Make a project the current one
  tnt project current                 Show the project in use
  tnt project rotate <name>           Replace a project's key
  tnt project forget <name>           Forget a project on this machine
  tnt project delete <name>           Delete a project from the platform

A project is a key pair: the private key stays on this machine, and the
platform keeps the public half and checks every request against it.
`)
}

// boxHelp is the box group's help.
func boxHelp(w io.Writer) {
	fmt.Fprint(w, `tnt box — sandboxes

Usage:
  tnt box <command> [args] [flags]

Commands:
  tnt box create <box-name>              Create a sandbox
  tnt box list                           List the sandboxes you own
  tnt box delete <box>                   Delete a sandbox
  tnt box start <box>                    Start a sandbox by hand
  tnt box stop <box>                     Put a sandbox to sleep by hand
  tnt box events <box>                   Show what happened to a sandbox
  tnt box connections <box>              Show who is connected right now
  tnt box port-forward <box> [L:]R       Forward a local port to a port in the box
  tnt box publish <box> <port> [--name]  Publish a port to anybody who knows the name
  tnt box publish list <box>             List the public names a box publishes
  tnt box unpublish <box> <name>         Take a public name away
  tnt box ssh <box> [--stdio] [-- cmd]   Run a command in a box, over SSH

The platform picks the fleet and the machine: a box does not name either.

A box may be named by its id or by its name. An id always wins; a name
has to be the name of exactly one of your boxes.
`)
}

// blockHelp is the block group's help.
func blockHelp(w io.Writer, system bool) {
	fmt.Fprint(w, `tnt block — blocks (disks)

Usage:
  tnt block <command> [args] [flags]

Commands:
  tnt block create <name> [--size] [--fs]   Create an empty block
  tnt block resize <block> --size <size>    Grow a detached block
  tnt block fork <name> --from <block>      Fork a block from a parent
  tnt block list                            List your blocks and public blocks
  tnt block show <block>                    Show one block
  tnt block inspect <block>                 Show a block's head and metadata
  tnt block delete <block>                  Delete a block
  tnt block mount <block> <mountpoint>      Mount a block on Linux (root)
  tnt block mount ... --read-only           Mount without the writer lease
  tnt block umount <mountpoint>             Unmount a block mounted by tnt
  tnt block umount ... --force              Put the machine back when it cannot
  tnt block recover <block> [--force]       Release a stale writer lease
  tnt block export <block> <file> [--force] Export a raw image
  tnt block import <block> <file> [--force] Import a raw image into a block
  tnt block compact <block>                 Compact a detached block's packs
  tnt block cache status|clear|prewarm      Manage the shared range cache
`)
	if system {
		fmt.Fprint(w, `  tnt block public <block>                  Make one of the system project's blocks public
`)
	}
	fmt.Fprint(w, `
A block belongs to a project. Public blocks are visible to everybody and
can only be forked.
`)
}

// fleetHelp is the fleet group's help.
func fleetHelp(w io.Writer) {
	fmt.Fprint(w, `tnt fleet — fleets and the machines serving them

Usage:
  tnt fleet <command> [args] [flags]

Commands:
  tnt fleet create <fleet-name>    Create a fleet
  tnt fleet list                   List the fleets you manage
  tnt fleet join <fleet-name>      Put your project on a fleet's member list
  tnt fleet delete <fleet-name>    Delete a fleet you manage
  tnt fleet connect                Join this machine to a fleet as a node
  tnt fleet disconnect             Take this machine out of the fleet
  tnt fleet node                   Hold the node connection open
  tnt fleet service <action>       Manage the fleet node service

A fleet is a pool of machines. Being on its member list says your project
may put its own boxes on those machines — it is not a way into anybody
else's boxes. Creating a fleet grants nothing: joining one does.

The fleet commands are the system project' tools.
`)
}

// writeHelp writes one command's help: a heading, a usage block and a
// sentence or two about what it does.
func writeHelp(w io.Writer, name, summary, body string) {
	fmt.Fprintf(w, "%s — %s\n\nUsage:\n%s\n", name, summary, body)
}
