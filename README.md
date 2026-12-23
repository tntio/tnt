# tnt

TNTHub platform CLI. Go module, and a repository of its own.

This repository is the command line tool, and only that. The TNTHub
website is a separate project — <https://tnthub.com> is the way to it.

Module path: `gitea.com/tnthub/tnt` (the repository is at
`git@gitea.com:tnthub/tnt.git`; there is no `github.com/gamesence/tnt`).

## Install

A tag is a release. Pushing any `v*` tag builds six binaries — Linux, macOS
and Windows, on x86-64 and arm64 — and attaches them to the release at
<https://gitea.com/tnthub/tnt/releases>. The version the binary reports comes
from the tag, not from a constant in the source:

```bash
go install gitea.com/tnthub/tnt@v0.2.0     # from source, any platform
```

The archives are named `tnt_<version>_<os>_<arch>.tar.gz` and hold the
binary and this README; on Windows the binary is `tnt.exe`. `SHA256SUMS`
lists all six. The job runs on a self-hosted runner with the `ubuntu-latest`
label — `gitea.com` does not provide one — so a tag only builds where such a
runner is registered.

Building by hand is the same thing without a tag:

```bash
git clone git@gitea.com:tnthub/tnt.git
cd tnt && go build .
```

## It talks to a platform server

The platform API lives at `https://api.tnthub.com/api/v1/` by default. `tnt`
never starts a platform inside itself: every command goes to a platform
endpoint — the one named with `tnt project create <name> --endpoint <url>`,
the one in `$TNT_BASE_URL`, or the one remembered with the current project.
When none names one, the client uses `https://api.tnthub.com/api/v1`; if that
server cannot be reached, the command fails.

For development, run the platform and gateway locally and point the project
at the server:

```bash
tnt server --config tnt-server.yaml   # see `tnt server` below for the file
tnt gateway --addr 127.0.0.1:8443
tnt fleet connect --fleet pool && tnt fleet node   # the machine

tnt project create web --endpoint http://127.0.0.1:8080
tnt box create demo
tnt box port-forward demo 8080:80                  # in another terminal
```

**The client never opens the platform's database.** The MySQL/TiDB state
database belongs to the server.

```
internal/cli ──HTTP────▶ internal/platform ──▶ internal/store ──▶ MySQL/TiDB
              ──mTLS──▶ internal/platform (gateway)   (routes by publish name)
internal/node ──WS─────▶ internal/platform (control channel)
              ──mTLS──▶ internal/platform (gateway)   (publishes, one per client)
internal/cli  ────────▶ internal/service (long-running daemons)
```

The platform's rules are the same whether the server is local or remote:

- A project is a key pair. The private key stays on the machine; the
  platform keeps the public half and checks every request against it.
- The same key always names the same project: the id is derived from it.
- A box belongs to the project that created it.
- A box lives in exactly one fleet, and the fleet decides who may use it:
  its members, and everybody when it is public. Creating a fleet grants
  nothing.
- A request that is not signed — or whose signature does not match — is
  rejected.
- The fleet commands are for the system project, and the platform says so.

A machine with no project gets one the first time it needs one. It is
called `default`, and it becomes the current one:

```
$ tnt box list
No boxes found.

$ tnt project current
Project default (id=prj_FKKKCPSH7MBM4)
```

A project can be made by hand as well, and a machine may know several of
them — the current one is the default, the way a profile is in other tools:

```
$ tnt project create web
Project web created (id=prj_42N2UBNA52E7W)

$ tnt project list
NAME   ID                PLATFORM
* web  prj_42N2UBNA52E7W  http://127.0.0.1:8080
```

**The default SSH login name** (`internal/cli/ssh.go`): `--user` wins;
otherwise the session runs as the current OS user, and as `tnt` if the OS
cannot name one. It is the name of a user *inside the box*, not a tnt
account: a project is still a key pair, and there is no login or password.

### Talking to another server

```bash
tnt project create web --endpoint https://tnthub.com
```

`--endpoint` picks the platform, and it is the **project's** flag: the
address is remembered with the project, and later commands talk to the same
platform without naming it again. Without it, the command uses the platform
remembered with the current project, then the default endpoint
(`https://api.tnthub.com`); if that server cannot be reached, the command fails.

The address is the host: the `/api/v1` prefix is part of the protocol, and
the client adds it. `https://api.tnthub.com/api/v1` works too.

What the project remembers is the host, without the prefix — the prefix is
the product's business, and the user's own files do not carry it:

```
$ tnt project list
NAME   ID                PLATFORM
* web  prj_42N2UBNA52E7W  http://127.0.0.1:8080
```

`$TNT_BASE_URL` names a platform for a command that has no project files —
it is the unattended escape hatch, for CI and containers.

A command may also speak for another project: `--project <name>` picks one
of the local projects, and `$TNT_PROJECT` does the same from the
environment. An unattended run that has no files at all can carry the key
itself:

```bash
export TNT_PROJECT_KEY=…    # the private key, base64url
export TNT_PROJECT_ID=prj_… # the project's id
```

## How a request proves who it is

A project is a key pair. The private key never leaves the machine that made
it; the platform keeps the public half and checks every request against
it. There is no bearer token to lose and no password to remember.

Every request but `POST /projects` and `GET /healthz` carries a signature
in the `Authorization` header. The platform's internal `POST /internal/wake`
endpoint is outside that API: the gateway authenticates it with the shared
key the platform keeps in the database's `internal_keys` table.

```
Authorization: Tnt-Sig-V1 Credential=prj_42N2UBNA52E7W, Date=1795341333, Nonce=K4HW8gUC_9hWCMW_, Signature=0__dPQb6Buek_vSK2m6n…
```

The signature is made over the bytes that go on the wire:

```
TNT-SIG-V1
<date>
<nonce>
<POST>
</api/v1/boxes>
<sha256 of the body>
```

There is no canonicalisation step: what is signed is exactly what is sent,
so there is nothing to get wrong. The platform builds the same string and
checks it against the project's public key.

**The date and the nonce make it single use.** A request whose date is more
than five minutes away from the platform's clock is refused, and a nonce
the platform has seen before is refused — so a captured request cannot be
replayed. The nonces are remembered only as long as the signature they
belong to could still be accepted.

**The id is derived from the key.** `prj_…` is the first eight bytes of the
key's hash, in base32, so the same key always names the same project and
nobody may claim an id that belongs to another key. A project that replaces
its key keeps its id: the id is its name in the records, and the sandboxes
it owns still belong to it.

**The key is on the machine, not in the environment — usually.** It lives
in `~/.config/tnt/keys/<name>.json`, written 0600. An unattended run that
has no files at all can carry it in the environment instead:

```bash
export TNT_PROJECT_KEY=…    # the private key, base64url
export TNT_PROJECT_ID=prj_… # the project's id
```

**The machine's control channel is signed the same way.** The handshake
carries the signature, the platform checks it against the project's public
key, and the frames that follow carry only names and ports.

## `tnt server` — the platform API, locally

The platform does not exist yet, so there is no production platform to talk
to. `tnt server` serves that API locally, so the CLI can be exercised over
real HTTP instead of against a hand-written fake:

Every server option lives in a YAML configuration file, and `--config` is
the only flag `tnt server` takes. Without `--config`, the server reads
`~/.config/tnt/server.yaml` (moved by `$TNT_CONFIG_DIR` or
`$XDG_CONFIG_HOME`, like the client config):

```yaml
# ~/.config/tnt/server.yaml — every field is optional; the value shown is
# the default.
server:
  address: 127.0.0.1:8080
  gateway: 127.0.0.1:8443
database:
  dsn: root@tcp(127.0.0.1:4000)/tnt
blocks:
  repository: ""
logging:
  requests: true
quotas:
  max_projects: 0
  max_blocks_per_project: 0
  max_block_size: ""
```

```bash
$ tnt server --config tnt-server.yaml
tnt server listening on 127.0.0.1:8080
platform API base URL: http://127.0.0.1:8080/api/v1
gateway: 127.0.0.1:8443
state database: root@tcp(127.0.0.1:4000)/tnt
```

In another terminal:

```bash
$ tnt project create web --endpoint http://127.0.0.1:8080
Project web created (id=prj_42N2UBNA52E7W)

$ tnt box create web
Box web created (id=box_04bf35178985, state=running)

$ tnt box list
NAME  ID                STATE
web   box_04bf35178985  running
```

The endpoints it serves:

| Method | Path | What it does |
|---|---|---|
| `POST` | `/api/v1/projects` | Register a project (a public key) |
| `GET` | `/api/v1/projects/current` | The project behind the signature |
| `POST` | `/api/v1/projects/{id}/key` | Replace a project's key |
| `DELETE` | `/api/v1/projects/{id}` | Delete a project |
| `POST` | `/api/v1/projects/{id}/certificates` | Trade the project for a client certificate |
| `DELETE` | `/api/v1/projects/{id}/certificates` | Revoke every certificate the project holds |
| `GET` | `/api/v1/boxes` | The boxes the project owns |
| `POST` | `/api/v1/boxes` | Create a box |
| `DELETE` | `/api/v1/boxes/<id>` | Delete a box |
| `POST` | `/api/v1/boxes/<id>/start` | Start a box by hand |
| `POST` | `/api/v1/boxes/<id>/stop` | Put a box to sleep by hand |
| `GET` | `/api/v1/boxes/<id>/events` | What happened to a box, newest first |
| `GET` | `/api/v1/boxes/<id>/connections` | Who is connected to a box right now |
| `GET` | `/api/v1/boxes/<id>/publishes` | The open publishes on a box |
| `POST` | `/api/v1/boxes/<id>/publishes` | Open a private way in, or publish a port publicly with `public: true` |
| `DELETE` | `/api/v1/boxes/<id>/publishes/<id>` | Close a publish |
| `GET` | `/api/v1/fleets` | The fleets the account can see |
| `POST` | `/api/v1/fleets` | Create a fleet |
| `GET` | `/api/v1/fleets/<id>` | One fleet |
| `PATCH` | `/api/v1/fleets/<id>` | Change its properties (today: `public`) |
| `DELETE` | `/api/v1/fleets/<id>` | Delete a fleet |
| `GET` | `/api/v1/fleets/<id>/members` | The accounts on its member list |
| `POST` | `/api/v1/fleets/<id>/members` | Put a project on the list (empty = you) |
| `DELETE` | `/api/v1/fleets/<id>/members/<id>` | Take an account off the list |
| `GET` | `/api/v1/fleets/<id>/nodes` | The machines serving the fleet |
| `POST` | `/api/v1/fleets/<id>/nodes` | Register this machine as a node |
| `DELETE` | `/api/v1/fleets/<id>/nodes/<id>` | Take a machine out of the fleet |
| `GET` | `/api/v1/nodes/connect` | The machine's control channel (WebSocket) |
| `GET` | `/healthz` | Liveness check |

The API takes **ids**, never names: an id is the one thing that cannot be
ambiguous. A person may type a name — the client works out which box they
meant and sends the id (see
[Naming a thing](#naming-a-thing-id-or-name)).

The whole contract — request bodies, answers, error codes — is written
down in [`api/openapi.yaml`](api/openapi.yaml), and a test keeps that file
and the server in step.

The `/api/v1` prefix is optional on the client's endpoint:
`--endpoint http://127.0.0.1:8080` and
`--endpoint http://127.0.0.1:8080/api/v1` are the same platform. The
client adds the prefix when it is missing.

**Configuration file:**

| Flag | Meaning |
|---|---|
| `--config <path>` | YAML file holding every server option (default `~/.config/tnt/server.yaml`) |

| Field | Meaning |
|---|---|
| `server.address` | Listen address (default `127.0.0.1:8080`; port 0 picks a free one) |
| `server.gateway` | Gateway address told to machines and clients (default `127.0.0.1:8443`) |
| `database.dsn` | MySQL/TiDB DSN to serve, or `@/path/to/file` to read it from a file, e.g. `root@tcp(127.0.0.1:4000)/tnt` (default `root@tcp(127.0.0.1:4000)/tnt`) |
| `blocks.repository` | Object store for block packs and manifests (`s3://bucket` or `http://host:port/bucket`; empty = not configured) |
| `logging.requests` | `false` turns the request log off (default `true`) |
| `quotas.max_projects` | Most ordinary projects the server may hold (`0` = no limit; the system project is not counted and is never limited) |
| `quotas.max_blocks_per_project` | Most blocks one ordinary project may own, including forks (`0` = no limit) |
| `quotas.max_block_size` | Largest size a block may be created or resized to, e.g. `100G` or `1T` (empty or `0` = only the built-in 16T maximum) |

Quotas apply to ordinary projects only: the system project is exempt from
all three limits. A project at its block limit or a block above the size
limit is refused with `403` and the codes `project_quota_exceeded`,
`block_quota_exceeded` or `block_size_exceeded`.

Unknown fields are rejected, so a typo fails at startup. A field left out
takes its default. `tnt server` reads only this file: it ignores
`TNT_STATE_DSN`, `TNT_GATEWAY`, `TNT_BLOCK_REPOSITORY` and the systemd
credential directory. The old server flags (`--addr`, `--gateway`,
`--state`, `--block-repository`, `--quiet`) are refused with a hint naming
the field to set in the file.

The address is printed when the server is up, so a script can read the port
back when it asked for port 0.

### The request log

Every request gets a line on stderr:

```
2026/11/20 22:39:43.509706 POST /api/v1/projects 201 3.035ms user=joshua req=req_3e7c65b70d946138 from=127.0.0.1:52991
2026/11/20 22:39:43.536521 GET  /api/v1/boxes  401 0.144ms user=- err=invalid_signature req=req_db442f39f701c5fc from=127.0.0.1:52994
```

| Field | What it is |
|---|---|
| method + path | What was asked for |
| status | The HTTP status |
| duration | How long it took |
| user | Who was asking — the project the signature names, `-` if unknown |
| err | The platform error code, if the request failed |
| req | The request id |
| from | The client's address |

**The request id ties the two sides together.** The client prints it when
something goes wrong:

```
tnt box list: the platform rejected the signature (401): invalid_signature
tnt: request_id=req_db442f39f701c5fc
```

and the same id is in the server's log line, so you can go straight from
the failure to the request that caused it:

```bash
tnt box list                              # the client prints request_id
grep req_db442f39f701c5fc /tmp/tnt-server.log   # the same line on the server
```

The log goes to stderr so stdout stays clean for the banner — and for
piping. `logging.requests: false` in the configuration file turns it off.

**The client talks to the server over HTTP.** A box created through a
running `tnt server` shows up in `tnt box list` when the project points at
that server (`--endpoint http://127.0.0.1:8080` or `$TNT_BASE_URL`); the
client has no embedded platform and does not open the database itself. The
database is re-read on every request, so the server and gateway stay in step.

**It binds to the loopback address on purpose.** The server hands out
projects to anyone who asks, so it should not be reachable from the outside
until there is a real signup flow. `server.address: 0.0.0.0:8080` in the
configuration file overrides that — don't, unless you know what you are
doing.

## Commands

`tnt --help` lists the groups, not every command. Each group explains
itself — `tnt box --help` — and each command explains its own flags —
`tnt box create --help`.

```
tnt project create <name> [--endpoint <url>]
                                    Create a project: a key pair whose
                                    private half stays on this machine.
                                    The endpoint is remembered with it.
tnt project list                   List the projects this machine knows.
tnt project use <name>             Make a project the current one.
tnt project current                Show the project in use.
tnt project rotate <name>          Replace a project's key. The old key
                                    stops working at once.
tnt project forget <name>          Forget a project on this machine.
tnt project delete <name>          Delete a project from the platform.
tnt box create <box> [--block <b> | --from <b>]
                                    Create a sandbox (the platform picks the fleet).
                                    --block binds your block; --from forks
                                    the named block (default: rootfs) and
                                    binds the fork.
tnt box list                       List the sandboxes you own.
tnt box delete <box>               Delete a sandbox.
tnt box start <box>                Start a sandbox by hand.
tnt box stop <box>                 Put a sandbox to sleep by hand.
tnt box events <box>               Show what happened to a sandbox, newest first.
tnt box connections <box>         Show who is connected to a sandbox right now.
tnt box port-forward <box> [L:]R   Forward a local port to a port inside the box.
tnt box publish <box> <port> [--name <n>]
                                   Publish a port to anybody who knows the
                                   name. The name is the address, not a
                                   credential; without --name one is picked.
tnt box publish list <box>         List the public names a box publishes.
tnt box unpublish <box> <name>     Take a public name away.
tnt box ssh <box> [--stdio] [-- c] Run a command in a box, over SSH. The box
                                    needs no sshd of its own. --forward,
                                    --remote-forward, --agent, --user
                                    and --sftp are there too.
tnt block create <name> [--size <s>] [--fs ext4|xfs]
                                    Create a block: a logical disk. Size
                                    defaults to 10G, filesystem to ext4.
tnt block resize <block> --size <s> Grow a detached block. The filesystem
                                    grows to fill it on the next mount/start.
tnt block fork <name> --from <parent>
                                    Fork a block from a parent, inheriting
                                    its filesystem, size and published head.
tnt block list                     List your blocks and public blocks.
tnt block show <block>             Show one block.
tnt block delete <block>           Delete a block (not while bound or attached).
tnt block public <block>           Make one of the system project's blocks
                                    public (forkable by every project).
tnt block mount <block> <dir>      Mount a block at <dir> on Linux as root.
                                    Starts a background daemon and returns
                                    once the filesystem is mounted.
tnt block umount <dir> [--force]  Stop the mount daemon, unmount, and finish
                                    its final checkpoint.
tnt block export <block> <file> [--force]
                                    Export a block's published head as a raw
                                    sparse image.
tnt block import <block> <file> [--force]
                                    Import a raw image produced by
                                    tnt block export into a block. New empty
                                    blocks are imported directly; --force
                                    replaces an existing published filesystem.
tnt fleet create <name>            Create a fleet. --idle-minutes <n> says
                                    how long its boxes may sit idle;
                                    --cpus and --memory-mib say how big
                                    they are; --oversubscription-ratio <f>
                                    says how full a machine may get.
tnt fleet list                     List the fleets you manage.
tnt fleet join <name>              Put yourself on a fleet's member list.
tnt fleet delete <name>            Delete a fleet you manage.
tnt fleet connect [--fleet <f>]     Join this machine to a fleet as a node.
                                    --fleet-dir <dir> says where the
                                    boxes live; the fleet may have more
                                    than one machine only when every
                                    machine keeps that directory on
                                    JuiceFS.
tnt fleet disconnect                Take this machine out of the fleet.
tnt fleet node [--fleet-dir <dir>]  Hold the node connection open.
                                    --sandbox auto|podman|stub says how the
                                    boxes are run (auto: containers).
tnt fleet service install|start|stop|status
                                    Manage the fleet node service.
tnt server --config <path>         Serve the platform API locally.
tnt server service install|start|stop|status
                                    Manage the platform server service.
tnt gateway [--addr <host:port>]   Serve the box gateway locally.
tnt gateway service install|start|stop|status
                                    Manage the gateway service.
tnt version                        Print the version.
tnt help                           Print the help.
```

The `tnt fleet …` commands are for **the system project** — see
[Fleets](#fleets). For an ordinary project they are not in the help and not
in the dispatch: `tnt fleet` answers `unknown command`, like a command this
build does not have. The platform refuses the underlying requests with
`system_required` regardless of who is asking.

### Naming a thing: id or name

Every command that names a thing takes an **identity**: the thing's id or
its name, whichever the person has in front of them. `tnt box events web`
and `tnt box events box_8850a22948ac` mean the same thing.

The client works out which it is, and it works it out the same way every
time:

1. **An id wins.** It is unique by construction, and an id that was
   pasted in always means the thing it was copied from.
2. **Then a name — but only when exactly one thing carries it.** A name
   is a label, and it may be used twice: two boxes of the same project
   may both be called `web`, and a name that two things carry is not a
   name of anything.
3. **A name that two things carry is an error.** The client says which
   things, and the person says which one they meant:

   ```
   $ tnt box delete web
   tnt box delete: "web" names 2 boxes (box_8850a22948ac, box_36f92eda78aa) — use the id
   ```

The identity is resolved **on the client**: the platform's API takes ids,
because an id is the one thing that cannot be ambiguous. The client asks
the platform for its own things, picks the one the identity names, and
sends its id.

The things it looks at are the caller's own. **A project is the unit of
isolation**: what another project owns is not there to be named, let
alone to be acted on — not even when it sits on the machines of a fleet
the caller may use.

`tnt box list` prints a table, the way kubectl does:

```
$ tnt box list
NAME  ID                STATE  FLEET
api   box_6dedfb39da73  running  pool
db    box_f21fda175cb3  running  pool
web   box_8850a22948ac  error  pool
```

Only the boxes the current project owns are listed — a box belongs to the
project that created it. `--json` gives the same list as JSON, for scripts:

```
$ tnt box list --json
[
  {
    "id": "box_8850a22948ac",
    "name": "web",
    "state": "error",
    "fleet": "pool"
  }
]
```

The state says where the box is, and there are six answers:

| State | What it means |
|---|---|
| `starting` | A start was requested and the machine has been told to boot the box; the machine has not reported yet. |
| `running` | The box is running. |
| `stopping` | A stop was requested and the machine has been told to stop the box and commit its final checkpoint; the machine has not reported yet. |
| `suspend` | The box is asleep: its container is gone, its files are kept, and the next connection wakes it. |
| `error` | The box could not be started. It is asleep like a suspended box, and the reason is in its events. |
| `waiting_capacity` | The box has no machine yet: every machine of its fleet is full, or none is there. It is waiting, not broken. |

A new box is `running`: a box is a machine, and a machine that was just
built has to be booted. The platform puts it on a machine of its fleet and
tells that machine to start it — nobody has to come along to wake it up.
The first connection finds it awake. When there is no machine to put it
on — the fleet has none connected, or every machine of it is full — the box
is made `waiting_capacity` instead, and the platform puts it on a machine
as soon as one has room.

`tnt box events` says how the box got there, newest first:

```
$ tnt box events web
WHEN                 KIND     MESSAGE
2026-11-21T20:04:12Z running  the box came up
2026-11-21T20:03:41Z suspend  the box fell asleep — nobody used it for 5m0s
2026-11-21T19:58:02Z created  the box was created
```

Ten events are kept, and ten are shown. The reason a box is in error is
in there too:

```
$ tnt box events web
WHEN                 KIND     MESSAGE
2026-11-21T20:04:12Z error    the box "tnt-box_…" did not come up: it exited with code 1 and said: the box cannot boot: this init gives up
```

Port forwarding follows the `kubectl port-forward` syntax:

```
tnt box port-forward mybox 8080:80   # local 8080 -> remote 80
tnt box port-forward mybox :80       # local port picked automatically
tnt box port-forward mybox 9000      # local 9000 -> remote 9000
```

Before it forwards anything, the command asks the platform for a
**publish** — a name for that port — and the machine that carries the box
registers it with the gateway. The banner says which local address the
port ended up on:

```
$ tnt box port-forward mybox 8080:80
Forwarding from 127.0.0.1:8080 -> mybox:80
```

The port is a port of the box, and the box is the one that connects to it:
the machine goes into the box's network and connects from there. A service
that listens only on `127.0.0.1` inside the box is reached this way.

## Blocks

A **block** is a logical disk: an ext4 or xfs filesystem whose bytes live in
an object store (S3, MinIO, versitygw). Blocks belong to projects; a block
created by the system project can be made **public** with
`tnt block public` so other projects can fork it. A public block can only be
forked, never mounted or bound directly by another project.

A block is either **detached** (nobody is using it) or **attached** (a running
box has it as its root filesystem, or a Linux machine has it mounted). One
block has one writer at a time.

**Bindings and mounts are separate.** `tnt box create web --block root` binds
`root` to the box directly; `tnt box create web --from root` forks `root`
into a new block named `web` and binds the fork (the source may be your own
block or a public one). `--from` defaults to `rootfs`, so `tnt box create
web` forks the public `rootfs` block under the box's name and binds that.
`--block` and `--from` are mutually exclusive. The block is
mounted when the box starts, so a block already mounted locally can still be
bound — the box then fails to start with `is attached` until the local mount
is gone. When a box sleeps its writer lease is released and the block returns
to `detached`, while the box keeps its binding. A bound block cannot be
deleted. Deleting a running box first asks its machine to stop the box and
finish the root block's final checkpoint and release its writer; only then
does the platform unbind the block and delete the box record.

**Data path.** The platform holds the block metadata (in the platform
database, behind `internal/blockstore`) and the object-store endpoint and
credentials. Clients and nodes never open the database or hold long-lived S3
keys: the platform signs short-lived upload/download URLs, and the writer on
the machine with the disk reads and writes packs straight to the object store.
Checkpoints publish immutable pack and manifest objects every 10 seconds when
64 MiB is dirty or after a minute. When a mount is closing, the flushes from
unmounting sync only the local write layer; `tnt block umount` and a box stop
publish one final checkpoint before releasing the writer.

`tnt block resize <block> --size <size>` grows a **detached** block. Mounted
blocks, running boxes' root blocks and blocks held by a writer are refused, and
shrinking is not supported. Only the size changes: the published head keeps its
manifest and packs, so nothing is read from or written to the object store. The
filesystem inside is grown to fill the new size the next time the block is
mounted writable or its box starts, and that mount publishes the manifest with
the new size. Until then the head manifest still describes the old size, and a
writer that does not grow the filesystem (a read-only mount, an import, a
compaction) refuses to publish, so no manifest claims the new size early. A
mount that has nothing to grow never runs `resize2fs` / `xfs_growfs` at all.

Start the server with a block repository:

```bash
export AWS_ACCESS_KEY_ID=tntkey
export AWS_SECRET_ACCESS_KEY=tntsecret
export AWS_REGION=us-east-1
tnt server --config tnt-server.yaml
```

with `blocks.repository: http://127.0.0.1:7070/tnt-blocks` in the file.

The repository can be `s3://bucket` (endpoint from `AWS_ENDPOINT_URL_S3` or
`AWS_ENDPOINT_URL`), or a path-style `http(s)://host:port/bucket` endpoint.

```bash
$ tnt block create data --size 20G --fs ext4
Block data created (id=blk_…, size=20G, fs=ext4)

$ tnt block resize data --size 40G
Block data resized (size=40G)

$ tnt block fork webroot --from ubuntu
Block webroot forked (id=blk_…, parent=blk_…)

$ tnt box create web --block webroot
Box web created (id=box_…, state=running)

$ sudo tnt block mount data /mnt/data
Mounted data at /mnt/data
# from another terminal:
$ sudo tnt block umount /mnt/data
Unmounted
```

Local mounting needs Linux as root with the kernel NBD module and the
filesystem tools (`mkfs.ext4` / `mkfs.xfs` / `resize2fs` / `xfs_growfs`).
`tnt block mount` starts a background daemon and returns once the filesystem
is mounted, like
`juicefs mount`; `tnt block umount` stops the daemon, unmounts, publishes the
final checkpoint and releases the writer.

`tnt block umount --force` runs that same path first and says nothing extra
when it works. Only when the daemon is gone, stuck, or the mountpoint is
still mounted does it do the daemon's work by hand, until the block can be
mounted again: stop the daemon, unmount the mountpoint, detach the NBD
device, take away the files the mount left behind (its control socket, its
state file, the writer's local write layers) and give the block back to the
platform. Unpublished writes may be lost. What a plain `umount` leaves, a
forced one leaves too: the directory `mount` created, the daemon's log, the
shared block cache — and anything that is not this mount's, whether that is a
mount, an NBD device or a writer lease. On a directory where nothing of
tnt's is mounted it does nothing and says so.

## Fleets

A **fleet** is a pool of **machines**. The machines are its **nodes**:
they join it with `tnt fleet connect`, and they leave it with `tnt fleet
disconnect`. A sandbox is a workload, and it runs on one of the machines in
the pool — so a box is placed on a **node**, and the node belongs to a
fleet.

The fleet is also the unit of access: it decides who may place work on
those machines. The right to use it is a **membership** — or the fleet
being **public** — and nothing else. Creating a fleet grants nothing, not
even to the system project: it manages the fleets, and it uses one the way
anybody else does.

The platform refuses to create a box when the account may use no fleet at
all — but a fleet with no machine in it is not a refusal: the box waits
for one.

The fleet is a **system-project concept**. An ordinary project never
sees it, never picks it, and is never told which fleet or which machine
its box landed on; the platform decides both, and the account only learns
that it may — or may not — create boxes.

```
$ tnt fleet create pool
Fleet pool created (id=flt_25671f528c0a)

$ tnt fleet connect --fleet pool
Connected to fleet pool as node nod_b2b2cc831d3d (host=web-01)

$ tnt fleet join pool
Joined fleet pool (id=flt_25671f528c0a)

$ tnt fleet list
NAME  ID                ACCESS         MEMBERS  NODES  BOXES
pool  flt_25671f528c0a  member        1        1      1
```

The `ACCESS` column says what the account may do with the fleet: `member`
(it is on the member list), `public` (the fleet is open to everybody), or
`none` (it may not put boxes there). A fleet that was just created says
`none` — the creator is not a member of it until it joins.

The shape is the one Loop uses: a managed fleet is a pool of nodes, and
the things that run are placed on a node of that pool.

### One machine per fleet, unless JuiceFS

A fleet's boxes live in the machine's **fleet directory**:

```
<fleet dir>/rootfs            the template every box is made from
<fleet dir>/boxes/<id>-<hash>  the boxes' own copies, one each
```

A box that moves from one machine to another keeps its files only when
both machines see the same files. Two machines with their own disks do
not: the box would come back on the other machine as a fresh copy of the
template, and whatever it had would be gone.

So **a fleet has one machine** — unless every machine of the fleet keeps
its fleet directory on **JuiceFS**, the shared filesystem, where the
files are the same wherever the box goes. The machine says whether its
directory is shared when it joins, and the platform refuses a second
machine that would break the rule:

```
$ tnt fleet connect --fleet pool --fleet-dir /mnt/jfs/fleet
tnt fleet connect: the fleet "pool" has a machine whose fleet directory is not on JuiceFS — a box cannot be handed over between machines, so every machine of a fleet has to keep its fleet directory on JuiceFS
```

All the machines of a fleet must mount the **same JuiceFS volume** and
keep the fleet directory at the **same path inside it**. The path on the
machine itself may differ: `/mnt/jfs/fleet` on one machine and
`/data/fleet` on another are the same files, as long as both are
`fleet` inside the same volume.

The machine knows whether its directory is shared by asking the kernel:
it reads `/proc/self/mountinfo` and looks for a JuiceFS mount above the
directory. A machine that cannot answer — not Linux, or a directory it
cannot see — is taken to keep its boxes on its own disk, which is the
answer that cannot lose a box's files.

A shared directory cannot hold **SELinux labels**, so the machine says
so instead of refusing to make the box:

```
the filesystem of /mnt/jfs/fleet/boxes/box_1e0d89508cfb-3f21c0aa/rootfs cannot hold SELinux labels — the box's files are left as they are
```

On a machine with SELinux enforcing, the container runtime may still
refuse to run the box — the labels are what it wants — so a fleet on
JuiceFS wants a machine whose SELinux is permissive, or whose runtime
is told to run the boxes without labels.

`tnt fleet connect` and `tnt fleet node` have to point at the **same**
directory: the flag wins, and the node file remembers what
`tnt fleet connect` used.

A box never leaves its fleet either. The machine it runs on is a machine
of the fleet it was placed in, and of no other.

**A machine that is replaced takes its boxes with it.** The old machine's
disk died with the machine, so the new machine starts those boxes again
from the template: they are new boxes with the old names. Put the fleet
directory on JuiceFS and the files are there for the new machine to pick
up.

### The fleet commands are for the system project

Fleets are the platform's layer — pools of machines that decide who may
put work on them — so `tnt fleet …` is for **the system project** only:
the one project that is tnt itself. Everybody else gets *usage rights*,
which the system project hands out — and the system project needs them
for itself too.

A project is a key pair, not a user: there is no login, no password and
no account. The public key is the whole credential, the id is derived from
it, and the name is only a label. The `system` column says which project
is the platform's own:

```sql
UPDATE projects SET system = 1 WHERE name = 'tnt';
```

The **first project on an empty platform is the system project** — somebody
has to be able to create the fleets, and an empty database appoints
nobody. Every project after that is ordinary until an operator sets the
flag.

Two things follow from the rule:

- **The commands do not exist for an ordinary project.** Not "forbidden",
  not "hidden in the help" — absent, exactly like a command this build does
  not have:

  ```
  $ tnt fleet create theirs
  tnt: unknown command "fleet"
  tnt

  Usage:
  …
  ```

  The exit code is the one every unknown command gets, 2, and the help that
  follows has no fleet commands in it. The project is never told that fleets
  are a thing it is being kept out of.

- The platform refuses the request anyway, with `system_required` — the
  authority is the server, not the command line. A client that speaks HTTP
  directly gets the refusal the CLI never sends:

  ```json
  {"error": {"code": "system_required",
             "message": "this command is for the system project only",
             "request_id": "req_…"}}
  ```

### Who may do what

| Right | Who has it |
|---|---|
| Put **their own** boxes on the fleet's machines | The members, and everybody when it is public — **nobody else, the system project included** |
| See or delete a box of another project | **Nobody** — a project is the unit of isolation |
| Manage the fleet (members, machines, delete) | **The system project** — a fleet has no owner |
| Run `tnt fleet …` at all | **Only the system project** |
| See which fleet and which machine a box landed on | **Only the system project** |
| Choose the fleet or the machine for a new box | **Nobody** — the platform picks |

A fleet belongs to the platform, not to whoever created it. The system
project may change its member list, take its machines out, or delete it.
Creating one is not a right to use it: the system project puts itself on
the member list like anybody else, and until it does, it may manage the
fleet but not put a box on it.

### Two ways into a fleet

```
a project     →  it is on the fleet's member list
everybody     →  the fleet is public
```

That is the whole list. There is no third way: not having created the
fleet, not being the platform's own project. A membership is the right to
put **your own** boxes on those machines. It is not a way into the boxes
other projects put there: those stay theirs, and nobody else may see or
delete them.

`tnt fleet join <name>` is the self-service half of the member list: it
POSTs to `/fleets/{id}/members` with the caller's own project. With a
project id in the body it adds somebody else — `--project <project-id>` on
the command line does the same, and may name any project. The list is a
collection — there is no `/join` verb — and it is managed by the system
project, which is what may run the fleet commands at all.

`public` is a property of the fleet itself, not a membership: it is
changed with `PATCH /fleets/{id}` and the fleet keeps its member list
either way.

The `ACCESS` column of `tnt fleet list` says what the account may do
with the fleet: `member` (on the list), `public` (everybody), or `none`
(neither — it may manage the fleet, but not use it).

### Placing a box: the platform picks the fleet and the machine

**Nobody chooses.** The fleet is not the client's to pick, so `tnt box
create` has no `--fleet` at all — not for an ordinary project, not for the
system project. The platform does both steps:

1. the **fleet** — a non-public fleet the project may use before any
   public one, and the newest created of those; when every fleet it may
   use is public, the newest public one;
2. the **machine** inside it — a connected node that still has room, and
   the least busy of those.

The fleet is chosen **before** capacity is looked at. If the chosen fleet
has no room, the box waits there: it does not fall back to another fleet.

| Situation | What happens |
|---|---|
| The project may use no fleet | `no_permission` — `you do not have permission to create boxes — ask the system project for access` |
| Several fleets | A non-public one first, the newest of those; public only when there is no non-public fleet |
| There is no fleet at all | `no_fleet` — `no fleet is available — create one with tnt fleet create` |
| The system project is on no member list | `no_permission` — `you are not on the member list of any fleet, and no fleet is public — put your project on a member list to use one` |
| The chosen fleet has no machine | The box is created in **`waiting_capacity`**, and the platform puts it on a machine as soon as one comes up |
| Every machine of the chosen fleet is full | The box is created in **`waiting_capacity`**, and the platform puts it on a machine as soon as one has room |

**A machine has a line.** A machine is full when the boxes on it ask for
as much as it has — or as much as the fleet allows, when the fleet is
oversubscribed. The platform does not stack a box on a machine that is
full: the box waits instead. That is what `waiting_capacity` means: the
box exists, it has no machine, and it is not an error.

The line is a factor, set when the fleet is made:

```
$ tnt fleet create pool --oversubscription-ratio 2
Fleet pool created (id=flt_9f0c1d2a3b4e)
a machine is full at 2.00 times its size
```

The whole thing is decided by the platform, not by the command line: a
client that names a fleet anyway gets the flag refused before it ever
reaches the server, and a client that puts one in the request body has it
ignored — the server picks.

```
$ tnt box create web --fleet two
tnt box create: --fleet belongs to `tnt fleet connect` and `tnt fleet service install`

$ tnt box create web
Box web created (id=box_5d1597e67b3b, state=running, fleet=pool, node=web-01)
```

The system project sees where the box landed; an ordinary project is told
neither the fleet nor the machine:

```
$ tnt box list
NAME  ID                STATE  FLEET  NODE
web   box_5d1597e67b3b  running  pool   web-01
```

```
$ tnt box create web                      # ordinary project
Box web created (id=box_f2a2e4b464dc, state=running)

$ tnt box list
NAME  ID                STATE
web   box_f2a2e4b464dc  running
```

### The database, by hand

The platform's data lives in a MySQL-compatible database: TiDB in the
test environment, addressed by the server's `state` DSN in its config file (for example
`root@tcp(127.0.0.1:4000)/tnt`). On a fresh DSN the server creates the
database and applies the schema in `internal/store/migrations/` — one
numbered file per change. The platform re-reads the database before every
operation: a SQL edit takes effect immediately and nothing has to be
restarted.

**The projects.**

```sql
CREATE TABLE projects (
  id         TEXT NOT NULL PRIMARY KEY,
  name       TEXT NOT NULL,
  public_key TEXT NOT NULL,
  system     INTEGER NOT NULL DEFAULT 0 CHECK (system IN (0, 1)),
  created_at TEXT NOT NULL
);
```

- `system: 1` — the platform's own project: it may run the fleet commands.
- `system: 0` — an ordinary project: it gets usage rights, nothing more.

`system` says what the project may **manage**, not what it may **use**:
the usage rights are in the fleet's member list.

Only the `id` is identity, and the id is derived from the public key: the
same key always names the same project. `name` is what the project is
called — a label, and **not unique**. A box name is a label too, and it
is **not unique either**: two boxes of the same project may both be called
`web`, and the id is what tells them apart.

**The private key is not here.** It never reaches the platform: only the
public half is in the database, and only the machine that made the project
has the other half.

**The fleets.** A fleet has no owner: it belongs to the platform, and the
system project manages it.

```sql
CREATE TABLE fleets (
  id                    TEXT NOT NULL PRIMARY KEY,
  name                  TEXT NOT NULL,
  public                INTEGER NOT NULL DEFAULT 0 CHECK (public IN (0, 1)),
  created_at            TEXT NOT NULL,
  idle_minutes          INTEGER NOT NULL DEFAULT 0 CHECK (idle_minutes >= 0),
  cpus                  INTEGER NOT NULL DEFAULT 0 CHECK (cpus >= 0),
  memory_mib            INTEGER NOT NULL DEFAULT 0 CHECK (memory_mib >= 0),
  oversubscription_ratio REAL NOT NULL DEFAULT 1.0
    CHECK (oversubscription_ratio >= 0)
);

CREATE TABLE fleet_members (
  fleet_id   TEXT NOT NULL REFERENCES fleets (id) ON DELETE CASCADE,
  project_id TEXT NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
  PRIMARY KEY (fleet_id, project_id)
);
```

- `public: 1` — everybody may use the fleet.
- `fleet_members` — the projects that may use it. A project **id** goes
  here: an id is the project's identity, and a name is not unique.
- `created_at` — the creation order. A new box goes into a non-public
  fleet before a public one, and the newest created of those. There is no
  `seq`: the time is the order.
- `idle_minutes` — how long a box of the fleet may sit with nobody
  connected to it before the machine puts it to sleep. Zero means the
  boxes never sleep.
- `cpus` and `memory_mib` — how much of the machine each box of the fleet
  gets. Zero means the container runtime's own default.

The list is the whole of it: a project that is not on it may not use the
fleet — the system project included. Being the platform's own project
says what it may manage, not what it may use.

**The machines.**

```sql
CREATE TABLE nodes (
  id              TEXT NOT NULL PRIMARY KEY,
  fleet_id        TEXT NOT NULL REFERENCES fleets (id) ON DELETE RESTRICT,
  host            TEXT NOT NULL,
  state           TEXT NOT NULL CHECK (state IN ('ready', 'lost')),
  last_seen       TEXT NOT NULL,
  disconnected_at TEXT,
  cpus            INTEGER NOT NULL DEFAULT 0 CHECK (cpus >= 0),
  memory_mib      INTEGER NOT NULL DEFAULT 0 CHECK (memory_mib >= 0),
  shared_fs       INTEGER NOT NULL DEFAULT 0 CHECK (shared_fs IN (0, 1)),
  UNIQUE (fleet_id, host)
);
```

- `state` — `ready` while the machine holds its connection, `lost` once
  that connection is gone. The node itself stays: the next connection is
  the same node again.
- `cpus` and `memory_mib` — what the machine said it has. Zero means the
  platform measures it as if it were 4 CPUs and 8 GiB.
- `shared_fs` — the machine's fleet directory is on JuiceFS, where
  another machine of the fleet sees the same files. A fleet may have more
  than one machine only when this is true of all of them.

**The boxes, and what happened to them.**

```sql
CREATE TABLE boxes (
  id         TEXT NOT NULL PRIMARY KEY,
  name       TEXT NOT NULL,
  state      TEXT NOT NULL
    CHECK (state IN ('starting', 'running', 'stopping', 'suspend', 'error', 'waiting_capacity')),
  project_id TEXT NOT NULL REFERENCES projects (id) ON DELETE RESTRICT,
  fleet_id   TEXT NOT NULL REFERENCES fleets (id) ON DELETE RESTRICT,
  node_id    TEXT REFERENCES nodes (id) ON DELETE RESTRICT
);

CREATE TABLE box_events (
  box_id     TEXT NOT NULL REFERENCES boxes (id) ON DELETE CASCADE,
  created_at TEXT NOT NULL,
  kind       TEXT NOT NULL,
  message    TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (box_id, created_at)
);
```

- `state` — `starting`, `running`, `stopping`, `suspend`, `error` or `waiting_capacity`. The
  machine says which, and the platform keeps the answer. A box that was
  just made is `running` — it is a machine, and the platform tells a
  machine to boot it — unless the fleet has no room for it, and then it
  waits in `waiting_capacity` until one has.
- `project_id` — the project that owns the box. It is the only project
  that may see it or delete it.
- `name` — the label the project gave it. It is not unique: two boxes of
  the same project may carry the same name, and the id tells them apart.
- `node_id` — the machine that carries it, or empty while it waits.
- `box_events` — the last ten things that happened to the box, oldest
  first. `created_at` is the key, so one box's events never share a
  moment. The platform writes one line whenever the state changes, one
  line when a client asks for the box, and one of its own when a client
  could not be served at all.

**The publishes** are a way into a box: a port of it, or the box itself.
They can be private or public.

```sql
CREATE TABLE publishes (
  id         TEXT NOT NULL PRIMARY KEY,
  box_id     TEXT NOT NULL REFERENCES boxes (id) ON DELETE CASCADE,
  port       INTEGER,
  kind       TEXT NOT NULL DEFAULT 'port' CHECK (kind IN ('port', 'shell')),
  project_id TEXT NOT NULL REFERENCES projects (id) ON DELETE RESTRICT,
  created_at TEXT NOT NULL,
  public     INTEGER NOT NULL DEFAULT 0 CHECK (public IN (0, 1)),
  CHECK (
    (kind = 'port' AND port BETWEEN 1 AND 65535) OR
    (kind = 'shell' AND port IS NULL)
  )
);

CREATE TABLE internal_keys (
  name  TEXT NOT NULL PRIMARY KEY,
  value TEXT NOT NULL
);
```

- `kind` — `port` opens a port of the box; `shell` opens the box itself, and
  has no port (`port` is empty). The shell publish carries an SSH session.
- `public: 1` — anybody who knows the name may connect: the gateway terminates
  TLS, asks for no client certificate, and forwards the bytes. A publish with
  `public: 0` is private and needs a client certificate.
- the name is the `id`: the gateway reads it from SNI. A public name is one
  DNS label; two publishes may not carry the same one.
- `internal_keys` — the platform's own shared keys. The `wake` key is how the
  gateway proves to `/internal/wake` that it is the gateway; both processes
  read it from the database they already share.

A publish does not record a machine: the machine is `boxes.node_id`, so a
publish follows the box when it moves.

**The connections** are the client connections that are open right now.
They are not events — an event is history, and a connection is now.

```sql
CREATE TABLE connections (
  id         TEXT NOT NULL PRIMARY KEY,
  box_id     TEXT NOT NULL REFERENCES boxes (id) ON DELETE CASCADE,
  publish_id TEXT REFERENCES publishes (id) ON DELETE CASCADE,
  project_id TEXT REFERENCES projects (id) ON DELETE SET NULL,
  client     TEXT NOT NULL DEFAULT '',
  since      TEXT NOT NULL,
  last_seen  TEXT NOT NULL,
  gateway    TEXT NOT NULL DEFAULT ''
);
```

The gateway writes them, because it is the one that sees the clients
arrive and go. `last_seen` is the gateway's heartbeat: a connection whose
gateway has gone quiet is a connection nobody is using any more, and the
platform stops counting it. The box's name is read from `boxes`: it is not
copied here, so renaming a box does not leave a stale name behind.

### Joining

`tnt fleet join <name>` puts **your** project on the fleet's member list:
`POST /fleets/{id}/members` with an empty `project`. The system project may
join any fleet — there is no ownership to get in the way — and it has to
join one to put its own boxes there. Joining a fleet you already joined
succeeds and changes nothing.

To add somebody else, name their project id in the body — or pass
`--project <project-id>` on the command line, which may name any project,
including one belonging to somebody else:

```
POST /api/v1/fleets/flt_25671f528c0a/members   {"project": "prj_6f54e07c"}
DELETE /api/v1/fleets/flt_25671f528c0a/members/prj_6f54e07c
```

### Joining a fleet: the machine as a node

A fleet is served by machines. A machine joins one as a **node**, in two
steps.

**`tnt fleet connect` — the one-off.** It registers this machine with the
platform and writes down what it joined:

```
$ tnt fleet connect --fleet pool --fleet-dir /srv/tnt/fleet
Connected to fleet pool as node nod_b2b2cc831d3d (host=web-01)
The boxes live in /srv/tnt/fleet
Run `tnt fleet node` to hold the connection open.
```

There is no separate join credential. The project is the one this machine
already speaks for, and the platform holds the machine to the same rules as
everything else that project does — only the system project may join a
machine to a fleet.

The record lives next to the project config:

```
~/.config/tnt/node.json
{
  "node_id": "nod_b2b2cc831d3d",
  "fleet": "pool",
  "fleet_id": "flt_25671f528c0a",
  "host": "web-01",
  "endpoint": "http://127.0.0.1:8080/api/v1",
  "fleet_dir": "/srv/tnt/fleet"
}
```

**`tnt fleet node` — the long-running half.** It holds one connection to
the platform and keeps it open. While the connection is there the node is
**online**; when it drops the platform marks the node lost. There is no
heartbeat to send and no timer to tune: the connection *is* the heartbeat.

A machine that is gone for good does not hold its boxes forever. The
platform waits **90 seconds** after the connection drops — a machine that
is restarting comes back, and its boxes should not have moved — and then
takes the boxes it was running back: they are put to sleep, and they have
no machine. When the machine comes back, it says what it has running, and
the platform takes its word for it: a box the machine lost is a box that
is not running, and a box the machine still has that the platform does not
have on it is let go.

```
$ tnt fleet node
node web-01 serving fleet pool, control ws://127.0.0.1:8080/api/v1/nodes/connect
```

The control channel is a **WebSocket on the same server as the API**.

```
$ tnt server --config tnt-server.yaml
tnt server listening on 127.0.0.1:8080
platform API base URL: http://127.0.0.1:8080/api/v1
gateway: 127.0.0.1:8443
```

There is no second listener and no address to look up: the machine dials
the API it is already talking to and upgrades. The signature goes in the
handshake; the platform answers with a welcome that says who the machine
is and **where the gateway is**.

A machine holds two links, and they do different jobs:

| Link | To | What it carries |
|---|---|---|
| control | the platform, over WebSocket | who I am, what to publish |
| data | the gateway, over mTLS | the clients' bytes |

### The boxes are containers

A box is a container on the machine that carries it. The machine makes
one out of the fleet's rootfs, boots it, and dials it directly.

**The box's first process is the rootfs's own init.** `/sbin/init` runs as
PID 1, always. A rootfs without one is refused:

```
$ tnt fleet node --sandbox podman --fleet-dir /srv/tnt/fleet
tnt fleet node: the rootfs /srv/tnt/fleet/rootfs has no /sbin/init — a box boots its own init as PID 1
```

There is no fallback. A container whose PID 1 is a sleep is a process
pretending to be a machine, and a box is a machine.

**Nothing is published on the host.** The container sits on a network of its
own and has an address of its own there. No host port is spent, and a port
becomes reachable the moment a client asks for it: the box does not change
when another port of it is wanted.

**The box is the one that connects.** A port of the box is reached from
inside the box — the machine goes into the box's network and connects from
there. That is what reaches a service that listens only on `127.0.0.1`
inside the box: the box's loopback is the box's own, and the machine cannot
reach it from out here.

It is Coder's shape and Kubernetes' shape: the far side is the one that
dials.

**Every box has a network of its own.** The machine makes one network per
box and puts the box on it. Two boxes on this machine are then never
neighbours: one of them cannot reach the other, and it cannot take the
other's address either — the two networks are not bridged to each other.
The network carries the box's id in a label, the way the container does:

```
$ podman network ls --filter label=tnt.box --format '{{.Name}}'
tnt-net-box_86becf1fbe40-1a2b3c4d
tnt-net-box_f74ddb85504c-5e6f7a8b
```

The network goes with the box: a box that is put to sleep or deleted
takes its network with it, and the machine keeps nothing of a box that is
not running. A box that wakes up gets a network of the same name — and,
in practice, the same address of its own.

**A fleet node is a Linux machine.** The podman sandbox needs Linux and a
**rootful** podman — a rootless runtime keeps its network in a namespace
of its own, and the machine cannot route into it. Both are checked before
the node starts, and both say what is wrong.

**On a machine with SELinux.** A rootfs that an operator untarred carries
the labels of the machine it was untarred on, and the container runtime
cannot use those: SELinux denies the box's own first process, and all
the operator is told is `Permission denied`. So the machine labels each
box's files for the runtime when it copies them. Nothing has to be done
by hand; a machine without SELinux is left alone.

**Stopping a box.** A box is asked to stop before it is killed, and the
request is the one its init understands: a systemd box gets systemd's
poweroff (`SIGRTMIN+4`), any other init gets `SIGTERM`. `SIGTERM` is not
a shutdown to systemd — it reexecs itself and never powers off — so a
systemd box asked that way waits out the grace and is killed. A box that
is deleted leaves no container and no files behind.

**A stop that worked is not an error.** The container is run with `--rm`,
and its conmon takes the container away as the box's init exits. podman
can lose that race and report `conmon exited prematurely, exit code could
not be retrieved` with exit 125 — for a box that did stop. The exit code
is the runtime's bookkeeping; what matters is whether the box is still up,
and the container is what says so. A stop whose container is down is a
box asleep, and the machine takes the container — and the box's network —
away either way.

**The machine keeps no containers.** The container is run with `--rm`, so
the runtime takes it away when it exits: a box that sleeps — or that
dies — leaves nothing behind on the machine, and there is no corpse to
look at later. What is left is the box's files, which are the box.

**What the machine has running is the truth.** The container carries the
box's id in a label, so the machine can ask the runtime — not its own
memory — what it has up:

```
$ podman ps --filter label=tnt.box --format '{{.Label "tnt.box"}}'
box_86becf1fbe40
box_f74ddb85504c
```

That list is what the machine reports to the platform. It is what makes a
machine that restarted and came back without its containers say so, and a
machine that kept them through a restart keep them.

When a box does not come up, the machine says why: the container is run
once more without `--rm`, so the runtime's own words — the exit code and
what the box wrote before it fell over — are still there to be read, and
they are in the error the operator gets.

The fleet directory holds the rootfs every box is made from:

```
/srv/tnt/fleet/
├── rootfs/            the template — the fleet's rootfs
└── boxes/
    └── box_1e0d89508cfb-3f21c0aa/   one box: its own copy of the rootfs
        └── rootfs/
```

The rootfs is copied once, when the box is first made. After that the
box's files are its own: a template that changes does not reach into a
box that is already running. A deleted box takes its files with it.

The rootfs has to be built for the machine's architecture. One made for
another one runs under emulation — it works, and it is slow enough to be
useless — so the machine says so instead of letting it be found out
through a tunnel that takes seconds to open:

```
tnt fleet node: the rootfs /srv/tnt/fleet/rootfs is built for amd64, and this machine is arm64 — make a rootfs for this architecture
```

**The stand-in.** `--sandbox stub` runs a stand-in instead of containers:
port 22 echoes, and any other port answers with a small HTTP response
that says it is a simulation. It is what the tests use, and it is a
development tool — not a box.

### A box that nobody is using falls asleep

A fleet says how long its boxes may sit idle. After that, the **platform**
puts the box to sleep: the machine that carries it stops the container,
and the box's files stay where they are.

```
$ tnt fleet create pool --idle-minutes 5
Fleet pool created (id=flt_b314ea189aa6)
boxes sleep after 5 idle minutes
```

The platform decides, because the platform is the one that holds the two
things that make a box idle:

- **the connections** — who is in the box right now. They are not events:
  they are now. The gateway is the one that sees the clients arrive and
  go, so it is the one that writes them down.
- **the box's events** — what happened to it, and when.

So a box sleeps when **nobody is connected to it and nothing has happened
to it for as long as the fleet allows**:

```
sleep = no connections && (no events || the last event is older than the fleet's rule)
```

The clock runs from the **last event**, not from the moment the last
client left: a box that came up a minute ago has not been idle for five
minutes, whatever the clients did in between. A box the platform has
never heard of is asleep too — there is nothing running behind it.

A client asking for a way into a box is written down as an event: a box
somebody just asked for is a box that is about to be used, and it must
not be put to sleep while the client is on its way.

```
$ tnt box events web
WHEN                 KIND     MESSAGE
2026-11-21T20:04:12Z asked    a client asked for the box
2026-11-21T20:03:41Z running  the box came up
2026-11-21T19:58:02Z created  the box was created
```

The machine carries the decision out — it is the one that has the
container — and says what happened, so the platform can write it down
with the rest of the box's history:

```
$ tnt box events web
WHEN                 KIND     MESSAGE
2026-11-21T20:04:12Z suspend  the box fell asleep — nobody used it for 5m0s
2026-11-21T19:58:02Z running  the box came up
2026-11-21T19:57:40Z created  the box was created
```

A sleeping box is asleep, not gone. The next connection starts it
again: the box boots again from its own rootfs — the files are where
they are, and the container is made anew, because the runtime takes
containers away when they exit. Waking a machine is a boot, not a
resume: stopping the box kills its init and everything under it, so
there is nothing to pick up where it left off. The platform is told, so
`tnt box list` says `suspend` rather than pretending the box is
running.

```
$ tnt box list
NAME  ID                STATE    FLEET  NODE
web   box_1e0d89508cfb  suspend  pool   192.168.127.2
```

**Who is in the box.** The connections are the gateway's picture of who
is in the box right now:

```
$ tnt box connections web
SINCE                 CLIENT          PROJECT
2026-11-21T20:04:12Z  127.0.0.1:5555  prj_6f54e07c
```

A connection is forgotten when the client goes. A connection whose
gateway has gone quiet is forgotten too: a gateway that died takes its
connections with it, and the platform must stop counting them.

A fleet that says nothing about idleness has boxes that never sleep:
they run until they are deleted.

**The fleet also says how big its boxes are.**

```
$ tnt fleet create pool --cpus 2 --memory-mib 1024
each box gets 2 CPUs and 1024 MiB
```

The machine tells the runtime, so a box of that fleet really is limited
to that much of the machine. Zero means the runtime's own default.

### Starting and stopping a box by hand

A box wakes up when somebody connects to it, and it falls asleep when
nobody has been in it for a while. Both of those can be done by hand too:

```
$ tnt box stop web
Box web stopped (id=box_1e0d89508cfb, state=stopping)

$ tnt box start web
Box web started (id=box_1e0d89508cfb, state=starting)
```

Both commands are asynchronous: they answer as soon as the platform has
recorded the transition and told the machine. The box is `stopping` until
the machine has stopped the container and committed the final checkpoint,
then it is `suspend`; the box is `starting` until the machine reports that
it came up (`running`) or failed (`error`). The box's history says what
happened:

**Stopping** puts the box to sleep: the machine stops the container and
keeps the files. The box is asleep, not gone — the next start brings it
back, exactly as a connection would.

**Starting** puts the box on a machine — the fleet it belongs to, and the
least loaded machine in it that has room — and tells that machine to boot
it. The machine says what happened when it is done, and the box's history
says it too:

```
$ tnt box events web
WHEN                 KIND      MESSAGE
2026-11-21T20:11:02Z running   the box came up
2026-11-21T20:10:58Z starting  the box was started by hand
2026-11-21T20:09:41Z suspend   the box fell asleep
2026-11-21T20:09:39Z stopping  the box was put to sleep by hand
```

When no machine has room, the box waits in `waiting_capacity` and the
platform puts it on a machine as soon as one has room — the same as when
a client asks for it.

Asking for a box that is already up — or already asleep — is not a
mistake, it just says so:

```
$ tnt box start web
Box web is already running (id=box_1e0d89508cfb, state=running)
```

### A box that is not running comes back

When a client asks for a way into a box, the platform makes sure the box
is somewhere it can run:

- **The machine that carries it is there.** The box is started if it is
  asleep, and the client waits for the tunnel to open.
- **The machine that carries it is gone.** The box goes to the fleet's
  **least loaded machine that still has room**.
- **Nowhere has room.** The box waits. It is put in the
  **`waiting_capacity`** state, the client is told at once, and the
  platform puts the box on a machine as soon as one has room. The client
  does not sit on a connection for a machine that may never come back.

A box that moves is not asleep: it is being started on the machine it
moved to, and that machine says whether it came up (`running`) or not
(`error`). It is never `suspend` because it moved — a move happens
because somebody asked for the box.

**The machine's word is the truth about what it is running.** The machine
says which boxes it has — when it connects, whenever a box comes up or
goes to sleep, and from time to time — and the platform brings its own
picture into line:

- A box the platform believes is running on a machine and that the
  machine does not have was **lost** — the machine restarted, or its
  container went with it. The platform takes it back: the box is put to
  sleep, and it has no machine.
- A box the machine is running and the platform does not have on it is
  an **orphan** — the box moved, or the machine lost track of it. The
  machine is told to let it go, because two machines must not write to
  one box's files.

The platform's own picture goes stale the moment a machine restarts
without its containers, and this is what makes it true again.

**A machine that is gone is waited for, and then given up on.** When a
machine's connection drops, the platform waits **90 seconds** before it
takes the machine's boxes away: a machine that is restarting comes back,
and its boxes should not have moved. Past the grace, the boxes it was
running are put to sleep — they are not running, and their files are
still there — and they have no machine. A box that was already asleep
keeps its machine.

The load of a machine is the bigger of its two shares: the CPUs the
boxes ask for against the CPUs the machine has, and the memory against
the memory.

```
load = max(boxes × box CPUs ÷ machine CPUs, boxes × box memory ÷ machine memory)
```

Every box of a fleet is the same size, so the boxes on the machine are
counted and multiplied by that size. A box is counted whether it is
running or asleep: a sleeping box keeps its place on the machine, because
waking it is a boot, and the room has to be there when it does. A machine
that has not said how big it is is measured as if it were 4 CPUs and
8 GiB. A fleet that has not said how big its boxes are has boxes of **1
CPU and 1 GiB** — the platform's guess at what a box is worth, not a
limit the runtime enforces. It is a guess that lets one machine hold four
boxes: a guess that said one box was the whole machine would mean a
machine could never hold two, and the pool would be no pool at all.

The machine tells the platform how big it is when it connects, and the
platform keeps that: it is what makes one machine's load comparable with
another's.

**A machine is full at the fleet's oversubscription ratio.** The load
above is the fraction of the machine the boxes ask for; a machine stops
taking boxes when the load reaches the ratio. The default is `1.0` — no
oversubscription, the machine is full when the boxes ask for all of it.
A fleet that wants its machines asked for more says so:

```
tnt fleet create pool --oversubscription-ratio 2
```

A machine is then full only when the boxes on it ask for twice what it
has. The ratio is the line between "there is room" and "this machine is
full", and a box is only ever put on a machine that is still under it.

### Publishing a port: the machine's half of the gateway

The gateway does not simulate a box, and it does not dial the machine:
both links go **out** from the machine, which is what makes a machine
behind NAT work.

When a client wants into a port, the platform tells the machine, and the
machine registers that port with the gateway over a control connection it
holds open. Every client that arrives then gets its own connection — a
*work connection* — which the gateway asks for over the control
connection:

```
client -> gateway:   (nothing — SNI = <publish-id>.tnthub.app)
gateway -> machine:  TNT/2 work work=7f3a
machine -> gateway:  TNT/2 work id=pub-x work=7f3a
then the bytes of that one client, in both directions
```

This is frp's shape, and it is the shape that works: one registration, one
connection per client, no multiplexing to get wrong, and a client that
goes away does not take the others with it.

```
$ tnt fleet node
node web-01 serving fleet pool, control ws://127.0.0.1:8080/api/v1/nodes/connect
connected fleet=pool host=web-01 node=nod_b2b2cc831d3d
published web:22 as pub-1a2b3c4d5e6f
```

The machine's side of the port is the box itself: on a real node it is the
podman container, and with `--sandbox stub` the stand-in answers port 22 and
a small HTTP response on any other port. The stand-in is a development tool,
not a box.

**As a service.** The fleet service runs the node daemon:

```
$ tnt fleet service install
Service tnt-fleet installed (unit: /root/.config/tnt/services/tnt-fleet.service)

$ tnt fleet service start
Service tnt-fleet started (pid=88169, log: /root/.config/tnt/services/tnt-fleet.log)
```

The service takes the platform endpoint from the current project (the
endpoint is remembered with it) or from `$TNT_BASE_URL`; with neither it
uses the default endpoint.

### Publishing a port to the public

`tnt box port-forward` is a private way in: it needs a live tnt client and a
client certificate, and the name goes away when the command does. `tnt box
publish` is for the public: the name is written down, the CLI exits, and
anybody who knows the name may connect — no tnt client and no certificate.

```
$ tnt box publish web 8080
Published https://pub-9f0c1d2a3b4e.tnthub.app -> web:8080

$ tnt box publish web 9090 --name metrics
Published https://metrics.tnthub.app -> web:9090

$ tnt box publish list web
NAME                   PORT  URL
pub-9f0c1d2a3b4e       8080  https://pub-9f0c1d2a3b4e.tnthub.app
metrics                9090  https://metrics.tnthub.app

$ tnt box unpublish web metrics
Unpublished https://metrics.tnthub.app
```

**The name is the address, not a credential.** Publishing a port is the
moment somebody says "anybody may reach this". A client that knows the name
gets in; the name does not authenticate anybody, and no certificate is asked
for.

- A name is one DNS label: lowercase letters, digits and hyphens, not
  starting or ending with a hyphen. It is global — there is one DNS — so a
  name another publish holds is refused, and the platform's own names (`www`,
  `admin`, `docs`, …) are reserved. Without `--name`, the platform picks a
  random `pub-…`.
- Publishing does **not** start a box. If a machine is already running it,
  the platform tells that machine to register the name; if the box is asleep,
  only the record is written.
- The first public connection wakes a sleeping box: the gateway asks the
  platform's internal `/internal/wake`, the platform places the box and tells
  the machine to register the public names, and the gateway waits for the
  control connection. The wait is 60 seconds by default.
- A public connection that arrives while the box is `stopping` waits: the
  gateway keeps the connection open and asks again until the box has finished
  its final checkpoint and released its root block, then wakes it. The waiting
  for the stop does not use up the normal public wait timeout; that timeout
  starts once the box has stopped.
- The machine dials the box's port before opening a work connection for a
  client. If the port is not listening, no work connection opens, so "the port
  is not listening" is not the same failure as "the machine is not here". The
  gateway asks again once a second until the timeout, then closes the client.
- `tnt box stop` keeps the publish record. Starting the box, waking it, or a
  machine reconnecting registers it again. `tnt box unpublish` removes one
  name; deleting the box removes its publishes.
- TLS terminates at the gateway. A public connection presents no client
  certificate, and the box receives plaintext TCP. v1 only forwards bytes
  after TLS: it does not parse HTTP or WebSocket, and it does not negotiate
  ALPN.
- The platform and the gateway share one certificate authority next to the
  database, and the gateway uses the same wildcard certificate for public and
  private names. The difference is in the TLS configuration chosen from SNI:
  a public name gets `NoClientCert`; every other name is the private side and
  requires a certificate the platform signed.
- The gateway must know the platform to wake a sleeping box — the platform
  address from `$TNT_BASE_URL` or the current project's remembered endpoint.
  A gateway with no platform can still serve a box that is already running,
  but it cannot wake one.

The public connection is written into the `connections` table against the
project that published the port, so a public box is a box that stays awake
while somebody is using it.

## Services

`tnt server`, `tnt gateway` and `tnt fleet node` are long-running daemons,
and each can be installed as one.

```
$ tnt server service install
Service tnt-server installed (unit: /root/.config/tnt/services/tnt-server.service)

$ tnt server service start
Service tnt-server started (pid=88149, log: /root/.config/tnt/services/tnt-server.log)

$ tnt server service status
Service tnt-server is running (pid=88149)

$ tnt server service stop
Service tnt-server stopped
```

Installing writes a **real systemd unit** — so it can be handed to systemd
where there is one:

```ini
[Unit]
Description=TNT platform API server
After=network-online.target

[Service]
Type=simple
ExecStart=/usr/local/bin/tnt server --config /etc/tnt/tnt-server.yaml
Restart=on-failure
RestartSec=5

[Install]
WantedBy=default.target
```

The mock runs the daemon itself: `start` launches it detached, writes the
pid to `tnt-server.pid` and the output to `tnt-server.log`, and `stop`
asks it to go away. Installing never needs root, and the same commands work
on a laptop and on a server.

`tnt server service install --config <path>` puts that file (made absolute)
into the unit. Without `--config`, install writes a default
`tnt-server.yaml` next to the unit and points the service at it.

The fleet node's service takes the fleet directory with it — a service has
no home directory to guess from:

```
$ tnt fleet service install --fleet-dir /srv/tnt/fleet
Service tnt-fleet installed (unit: /root/.config/tnt/services/tnt-fleet.service)
```

The files live next to the project config, so `$TNT_CONFIG_DIR` moves
them:

```
~/.config/tnt/services/
├── tnt-server.service   the unit file
├── tnt-server.json      what was installed
├── tnt-server.yaml      the server configuration
├── tnt-server.pid       the running process
└── tnt-server.log       its output
```

## How a private publish is reached: TLS and a client certificate

The way in is a **publish**. A **private** publish is one client's way into
one port of one box, with a client certificate; `tnt box port-forward` and
`tnt box ssh` use it. A **public** publish is a name anybody can use, with
no certificate — see [Publishing a port to the public](#publishing-a-port-to-the-public).
This section follows a private publish. The client asks the platform for it,
and the platform answers with a name.

**First, the name.** `tnt box port-forward` asks the platform before it
does anything else:

```
POST /api/v1/boxes/box_1e0d89508cfb/publishes  Authorization: Tnt-Sig-V1 Credential=<project id>, …
{"port": 80}
→ {"id": "pub-1a2b3c4d5e6f",
   "host": "pub-1a2b3c4d5e6f.tnthub.app",
   "gateway": "127.0.0.1:8443", …}
```

A publish is a way into a box's port, so it lives under the box. The
platform picks the machine carrying the box, tells it to publish the port
to the gateway, and waits for it to say it has. The name is per publish,
not per box: two clients asking for the same port get two names, and
closing one does not close the other. For a private publish the name goes
away when the command does
(`DELETE /api/v1/boxes/box_1e0d89508cfb/publishes/<id>`).

**Then, the ticket.** The client asks the platform for a **client
certificate** and gets one back:

```
POST /api/v1/projects/<id>/certificates  Authorization: Tnt-Sig-V1 Credential=<project id>, …
→ {"certificate": "…", "private_key": "…", "ca": "…",
   "serial": "6f3a2c8b1d4e5f07", "expires_at": "…"}
```

The certificate says which project it is — its common name is the project id
— and the platform signs it with the authority in `~/.config/tnt/pki/`. The
private key of the project never goes near the gateway; the certificate is
the only thing that does.

**It lasts fifteen minutes, and it is on the record.** A certificate is a
bearer credential — whoever holds it is the account — so a long life is a
long exposure. Fifteen minutes is short enough that a leaked one is not
worth much, and long enough that a tunnel is not cut off by it: TLS checks
the certificate once, in the handshake, so a connection that is already up
keeps running. What does refresh is every *new* connection — the machine
and the client both fetch again once less than a third of the life is
left, which is invisible to a `port-forward` that runs all afternoon.

Every certificate the platform signs is recorded, keyed by its serial
number (the `certificates` table). That is what makes revocation mean
anything: the gateway looks the serial up on every handshake and refuses
one the platform no longer vouches for. A certificate from the right
authority that is not in the record is refused too — the platform cannot
account for it, so it does not vouch for it.

`tnt project forget` removes the project from this machine; the
certificates it bought keep working until they expire, which is at most
fifteen minutes. `tnt project rotate` puts the old key out of business at
once: the platform keeps the new public half and the old one signs nothing
any more.

Revocation reaches the gateway at the next handshake — a connection that
is already up is not cut. And forgetting a project does not revoke the
**key**: a process that is still running with the key in memory can buy
itself a new certificate. The key is the project; the certificate is one
use of it.

**Then, the tunnel.** For a private publish, the client connects to the
gateway:

```
SNI = <publish name>.tnthub.app     ← routing
client certificate                  ← identity
```

The gateway verifies the certificate against the same authority and reads
the account out of it. On the private side, a connection without a
certificate the platform signed is not a connection at all; one whose serial
has been revoked — or was never recorded — is refused at the handshake, with
a line in the log saying which. A valid certificate for somebody who does not
own the publish gets `404 no such publish`. Then the gateway asks the machine
for a work connection and pipes the two together. A public publish has no
certificate to check: the name in the handshake is the whole routing decision
(see above).

Because the publish name goes straight into a server name, it is a plain DNS
label — lowercase letters, digits and hyphens. That is true of a random
`pub-…` name and of a public name somebody chose.

The gateway's address comes from the platform (in the publish answer, and
in the machine's welcome frame), so `--gateway` is only needed when a
deployment puts an edge in front.

### Running the gateway

The gateway is its own process, and `tnt gateway` starts it:

```
$ tnt gateway --addr 127.0.0.1:8443
tnt gateway listening on 127.0.0.1:8443
publishes: <name>.tnthub.app
state database: root@tcp(127.0.0.1:4000)/tnt
```

```
$ tnt gateway service install
Service tnt-gateway installed (unit: …/services/tnt-gateway.service)
$ tnt gateway service start
Service tnt-gateway started (pid=95020, log: …/services/tnt-gateway.log)
```

Both the platform and the gateway read the authority from the PKI directory
next to the database, which is what lets them agree on who is who. The
gateway also needs the database: it resolves a publish name back to the
box and the port, checks that the machine publishing it is the one
carrying the box, and **writes down the connections** — the clients that
are in a box right now. The platform reads them to know which boxes are
in use: a box somebody is connected to is a box that stays awake.

The gateway owns that table. A gateway that starts up has no connections:
the ones its last life held died with it, and their rows are dropped. A
connection whose gateway has gone quiet is forgotten too — the gateway
says so every half minute, and five minutes of silence means the gateway
is gone.

The authority is created **once**: the first process that needs it writes
`ca.crt` and `ca.key`, and the others read them. The directory is claimed
with a lock file while that happens, so the platform and the gateway can
start at the same moment without ending up with two authorities that do not
trust each other.

Every private tunnel gets a line in the gateway's log, and the account in it
came from the certificate. A public connection has no account: the gateway
logs it as a public publish, and the connection belongs to the project that
published the port.

```
2026/11/21 00:07:27 published id=pub-1a2b3c4d5e6f node=nod_b2b2cc831d3d port=80 from=127.0.0.1:51804
2026/11/21 00:07:28 work 7f3a for pub-1a2b3c4d5e6f from=127.0.0.1:51806
2026/11/21 00:07:28 tunnel project=prj_6f54e07c publish=pub-1a2b3c4d5e6f port=80 from=127.0.0.1:51805
```

## ssh into a box

A box needs no sshd of its own. The machine that carries it speaks the SSH
protocol, and the session runs **in the box**: the box's own filesystem, the
box's own processes, the box's own network. The command is run with
`podman exec`, in the box's container.

```
$ tnt box ssh web -- ls -l
$ tnt box ssh web                     # a shell in the box
$ tnt box ssh --print-config          # the ssh configuration to use
```

The exit code is the command's own, so a script that runs something in a box
can see how it ended.

**The runtime's exit code is the command's exit code.** The command runs in
the box's container, and the runtime is what runs it — so the runtime says
how the command ended, and the machine says it back to the client. There is
nothing for the command to write down.

**The runtime is given an input of its own.** The session's input does not end
when the command does — the person at the keyboard is still there — so the
machine holds the pipe and the runtime reads from that. The command's own
input still comes from the session; only the runtime's copy of it is the
machine's.

**A box carries many sessions at once.** The machine keeps a lock for the
box's own state — waking the box up, asking it about its users — and the
command runs outside it. Two people can work in the same box at the same time,
and neither of them waits for the other.

**A session with a terminal ends when its input ends.** A session with a
terminal is a person at a keyboard, and when that keyboard is gone — the
terminal closed, or Ctrl-D — the session ends: the machine says the end of
the input to the program inside the box the way a terminal says it, and the
program ends. A command without a terminal is not told: it runs the way it
was asked to run.

### The session runs as the box's own user

The name on the SSH login says which **user** the session runs as — never
which box. The box is the tunnel's, and the tunnel is what the platform
checked; the user is looked up in the box's own `/etc/passwd`, and the
session gets that user's numbers, that user's shell and that user's home.

```
$ tnt box ssh web --user alice -- id -un
alice
```

Without `--user` the name of the person at the keyboard is used. A box that
has no such user runs the session as its own default, which is `root` — the
machine says so in its log rather than running it as somebody else.

**A forwarded port goes into the box.** `--forward` opens a local port and
sends what comes to it into the box:

```
$ tnt box ssh web --forward 8080:80
$ curl http://127.0.0.1:8080/
```

The port is a port *of the box*: the box is the one that connects to it, and
the address the client wrote is the box's own — the client's `127.0.0.1` is
the box's `127.0.0.1`, not the machine's. A service that listens only on
`127.0.0.1` inside the box is reached this way; the machine cannot reach it
any other way, because the box has a network of its own and its loopback is
its own.

It is Coder's shape and Kubernetes' shape: the far side is the one that
dials. A name is the box's to resolve, too — the machine's own resolver is
not reachable from inside the box, and the box's own names are the box's
business.

```
$ ssh -L 8080:127.0.0.1:3000 web.tnthub     # the same, with the ordinary ssh
```

**The client's ssh agent can go in.** With `--agent` the box is given a
socket that leads to the client's own agent:

```
$ tnt box ssh web --agent
$ git push          # inside the box, and the agent signs it
```

The agent is the client's: the client serves it and the machine only carries
the bytes — the key never reaches the machine or the box.

**sftp is the box's own.** The `sftp` subsystem runs the box's own
`sftp-server`, inside the box, so the files are the box's files and the
permissions are the box's permissions. The box needs no `sshd` for it:
`sftp-server` is a program that is run per session, not a daemon that waits.

```
$ sftp -o ProxyCommand="tnt box ssh --stdio %h" web.tnthub
$ scp -o ProxyCommand="tnt box ssh --stdio %h" tnt web.tnthub:/tmp/
```

`scp` speaks the same subsystem, so it works wherever `sftp` does — modern
`scp` is sftp underneath.

The program is the box's, and it is looked for on the box's own PATH and
then in the places distributions keep programs that are not meant to be
called by name: `/usr/lib/openssh/sftp-server` on Ubuntu, `/usr/libexec/openssh`
on Fedora, and so on. OpenSSH itself names the program by that full path,
never by PATH. A rootfs that has no `sftp-server` at all is told so — the
client is told too, so `scp` says why instead of only "Connection closed".

**The way out is the other way round.** `--remote-forward` asks the machine
to listen, and everything that comes to that listener travels back over the
SSH connection to your own machine:

```
$ tnt box ssh web --remote-forward 8080:127.0.0.1:3000
```

The machine's log says where it is listening, and a program inside the box
that connects to that address reaches the service on your own machine. The
port is on the machine that carries the box — the box is a container with a
network of its own, and the machine's loopback is not the box's — so the
machine's address is the one to use, not `localhost` inside the box. That
address is the **gateway of the box's own network**: every box has a
network of its own, and the machine is at that network's gateway, where the
box can reach it. Two boxes on one machine therefore do not even have the
same address to fight over — and the port is the machine's, too: two boxes
on one machine cannot take the same one.

Only the box's own connections are served: the machine carries many boxes,
and a box that could reach another box's way out would be reaching into
another project.

The same thing with a socket: `--remote-forward /run/app.sock:/tmp/app.sock`
makes a socket in the **box's own filesystem**, so a program inside the box
reaches it at `/run/app.sock`.

**A command can ask for a terminal, and for variables.**

```
$ tnt box ssh web --tty -- less        # a command that wants a terminal
$ tnt box ssh web --env FOO=bar -- env # a variable for the command
```

A command runs without a terminal by default — its output is what it says,
not what a terminal would make of it — and `--tty` asks for one anyway. The
variables are the session's: they are set before the command starts.

**The way in is a publish, like any other.** It is a publish of kind
`shell` rather than `port`: the session runs in the box, and there is no
port of it to name.

```
POST /api/v1/boxes/box_1e0d89508cfb/publishes  Authorization: Tnt-Sig-V1 Credential=<project id>, …
{"kind": "shell"}
→ {"id": "pub-1a2b3c4d5e6f",
   "host": "pub-1a2b3c4d5e6f.tnthub.app",
   "kind": "shell", "port": 0, …}
```

The machine publishes it like any other port, and when the client arrives
the gateway asks it for a work connection as usual. What the machine does
with that connection is different: instead of dialing a port of the box, it
hands it to its own SSH endpoint — and the box it belongs to goes with it.

**Which box is not up to the SSH login name.** A machine carries many boxes,
and the name on the login is something the client chose; the box is named by
the tunnel, because the publish is the box's and the platform checked it. A
client that asks for another project's box gets nothing: the publish is not
its, and the gateway refuses the connection before a byte of the session is
exchanged.

**The ordinary `ssh` works too.** With `--stdio` the client line is a byte
pipe: the bytes go straight through, and the system's own `ssh` does the
talking.

```
$ tnt box ssh --print-config
# ------------START-TNT---------------
# This section is managed by tnt. DO NOT EDIT.
#
# The host is the box's name: ssh mybox.tnthub goes into mybox.
Host *.tnthub
	ProxyCommand tnt box ssh --stdio %h
	StrictHostKeyChecking=no
	UserKnownHostsFile=/dev/null
	LogLevel ERROR
# ------------END-TNT---------------
```

```
$ ssh mybox.tnthub
```

The host key is the machine's, and it is not checked: the tunnel is already
the client's proof of who it is, and the key says nothing about the box. The
key belongs to the machine — the same key for every box it carries — so a
box that moves to another machine has another one, and remembering it would
mean remembering something that says nothing about the box. Nothing is kept
instead, and `LogLevel ERROR` keeps ssh from announcing a first sighting at
every connection. The key itself lives next to the node file, in
`ssh_host_ed25519`.

**What the SSH protocol does not do.** A signal the client sends ends the
session — it cannot be handed to the process inside the box, so the machine says
so in its log rather than pretending it was delivered. The `Ctrl-C` of a terminal
is not a signal request, though: it is a byte, and the terminal inside the box
does with it what a terminal does.

**The terminal follows the window.** The client's terminal stops being a
terminal while the session lasts: the keys go to the box as they are typed, and
the box's own terminal does the echoing — a terminal that echoed as well would
show every key twice. It is given back when the session is over.

The size of the window is the size of the terminal inside the box, and it
follows a resize: the machine holds the terminal, and the runtime is told about
the new size the way a program at a keyboard is told. The runtime's own
terminal cannot be resized from the outside — that is why the machine opens one
of its own and hands the runtime the other end.

**The agent's socket has a limit.** A unix socket's path is a fixed-size
field, and the machine's own path to it is longer than the path inside the
box. A box whose directory is so long that the machine's path does not fit
gets a shorter one (`/a.sock` instead of `/var/lib/tnt/agent.sock`); a box whose
directory is longer still gets no agent, and the session says so in the
machine's log. A forwarded socket (`--remote-forward` with a path on each
side) has the same limit, and says so too.

## ⚠️ Provisional: the wire protocols

The framings are not final. They are confined to a few files so they can be
changed in one place when the real protocols land.

**Client to gateway** — nothing, then bytes:

```
client -> gateway:  (nothing — the publish is named in the handshake)
gateway -> client:  "TNT/1 200 ok\n"        (optional)
then raw bytes in both directions
```

The client says nothing because it has nothing to add: the publish it wants
is named in the handshake, and the publish record says what that publish
opens — a port of a box, or the box itself. A line saying it anyway could
only disagree with the record.

**Public client to gateway** — no line, no certificate:

```
client -> gateway:  TLS handshake, SNI = <public name>.tnthub.app
                    (the client presents no certificate)
gateway -> client:  whatever the box says
```

The name in the handshake picks the publish. After TLS terminates, the bytes
are the application's own: v1 does not parse them and does not negotiate
ALPN.

**Machine to gateway** — a registration, then a connection per client:

```
machine -> gateway:  "TNT/2 publish id=pub-x node=nod_y port=80\n"
gateway -> machine:  "TNT/2 200 ok\n"
gateway -> machine:  "TNT/2 work work=7f3a\n"
machine -> gateway:  "TNT/2 work id=pub-x work=7f3a\n"
then the bytes of that one client
```

**Machine to platform** — JSON frames on a WebSocket:

```
{"type":"hello","fleet":"pool","host":"web-01","shared_fs":true,…}
{"type":"welcome","node_id":"nod_x","gateway":"127.0.0.1:8443","box_cpus":2,"box_memory_mib":1024,"idle_seconds":300}
{"type":"assign","id":"pub-x","box_id":"box_y","box":"web","port":80}
{"type":"register","id":"pub-x","box_id":"box_y","box":"web","port":80}
{"type":"start","box_id":"box_y","box":"web"}
{"type":"published","id":"pub-x"}
{"type":"unassign","id":"pub-x"}
{"type":"remove","box_id":"box_y","box":"web"}
{"type":"release","box_id":"box_y","box":"web"}
{"type":"sleep","box_id":"box_y","box":"web","idle_seconds":300}
{"type":"state","box_id":"box_y","state":"suspend","message":"the box fell asleep — nobody used it for 5m0s"}
{"type":"ping"}
{"type":"pong"}
{"type":"running","boxes":["box_y","box_z"]}
{"type":"error","error":"the fleet \"pool\" already has a machine…"}
```

The welcome frame carries the fleet's rule: how big its boxes are and how
long they may sit idle. The rule is not repeated on every box: the
platform decides when a box falls asleep, and it tells the machine what to
do, not when. The state frame is the machine saying where its box is —
`running`, `suspend` or `error` — and why, when there is a why.

The running frame is the machine saying which boxes it has running. That
list is the truth: the platform checks its own picture against it. A box
the platform believes is running on the machine and that the machine does
not have was lost — the machine restarted, or its container went with it —
so the platform takes it back and puts it to sleep. A box the machine is
running and the platform does not have on it is an orphan, and the machine
is told to let it go. The machine says it when it connects, whenever a box
comes up or goes to sleep, and once a minute besides.

The start frame is the platform saying that a box was made: a new box is
not asleep, it is a machine that has to be booted. The machine starts it
and says what happened in the state frame.

The register frame is the other half of publishing: the box is already
running, and the platform asks the machine to make a name work without
starting anything. Publishing a port does not boot a box; `start`, a
connection, or a machine reconnecting is what boots it.

The ping and pong frames keep the control connection honest; a dropped
connection is what marks the machine lost.

The sleep frame is the platform saying that a box has been idle for too
long: nobody is connected to it and nothing has happened to it for as long
as the fleet allows. The machine carries it out — it is the one that has
the container — and says what happened in the state frame.

The hello frame says where the machine keeps its boxes: `shared_fs` is
true when the fleet directory is on JuiceFS. The platform uses it to keep
a fleet to one machine unless every machine shares its directory.

The release frame is the machine being told to let a box go: the box has
moved to another machine of the fleet, the files are the same files, and
the container left behind has to stop and go away — two containers
writing to one box's files would ruin the box.

The error frame is the last frame on a connection the platform will not
have: it says why, and the machine stops instead of dialing again.

**The private key is on none of those lines.** It used to be a token that
was, and that was the wrong shape: the token would sit on every tunnel, in
every gateway log, for the lifetime of the connection. Identity now travels
in the handshake as a client certificate, and the frames carry only names
and ports. A public connection carries no identity at all: the name is the
address, and the platform recorded who published it.

The platform API paths are provisional for the same reason — see
`internal/api/client.go`. `GET /boxes` (the list) is one of them, and the
client accepts both a bare JSON array and a `{"boxes": […]}` envelope
because the shape is not settled yet.

`tnt server` implements the same provisional paths, in
`internal/platform/server.go`. When the real paths land, the client and the
server change together — that is the whole point of keeping them in one
file each.

All three protocols are written down in [`api/openapi.yaml`](api/openapi.yaml):
the HTTP one as OpenAPI, and the control channel and the gateway as
extensions, because OpenAPI has no way of describing a WebSocket or a TLS
tunnel.

> The website keeps copies of these references, and they can fall behind.
> When they differ from this repository, this repository wins: the code
> and `api/openapi.yaml` are the source of truth.

## Output language

**The CLI prints English only.** The feature files are in Chinese, but CLI
output ends up in logs, CI output and bug reports, where English is the
lingua franca.

## Global flags

| Flag | Meaning |
|---|---|
| `--endpoint <url>` | The platform to create the project on (`tnt project create` only; remembered afterwards). Empty: use the project's endpoint, then the default platform |
| `--gateway <addr>` | Gateway address. Empty: use the address the platform names |
| `--project <name>` | The local project to speak for, instead of the current one |
| `--name <name>` | The public name `tnt box publish` asks for (one DNS label). Empty: the platform picks a random `pub-…` |
| `--output <text\|json>` | Output format (default `text`) |
| `--json` | Shorthand for `--output json` |
| `--fleet <fleet>` | The fleet this machine joins (`tnt fleet connect`) |
| `--fleet-dir <dir>` | Where a machine keeps the rootfs and the boxes (default `$TNT_FLEET_DIR`) |
| `--sandbox <auto\|podman\|stub>` | How a machine runs its boxes: containers, or the stand-in (default `auto`) |
| `--idle-minutes <n>` | How long a new fleet's boxes may sit idle before they sleep (`tnt fleet create`) |
| `--cpus <n>` | How many CPUs each box of a new fleet gets (`tnt fleet create`) |
| `--memory-mib <n>` | How much memory each box of a new fleet gets (`tnt fleet create`) |
| `--oversubscription-ratio <f>` | How full a machine of a new fleet may get before it takes no more boxes (`tnt fleet create`) |

Flags of one command (`tnt box ssh` only):

| Flag | Meaning |
|---|---|
| `--stdio` | The bytes are piped straight through: the system's own `ssh` does the talking |
| `--print-config` | Print the ssh configuration that puts the ordinary `ssh` into a box |
| `--forward [LOCAL:]PORT` | Forward a local port to a port inside the box |
| `--remote-forward PORT:ADDRESS:PORT` | The machine listens on `PORT`, and what comes to it goes to `ADDRESS:PORT` here |
| `--agent` | Let the client's own ssh agent into the box |
| `--user <name>` | The user the session runs as inside the box |
| `--sftp` | The session is the sftp subsystem |
| `--tty` | Give the session a terminal, even when it runs a command |
| `--env <NAME=VALUE>` | A variable for the session; may be given more than once |

There is no `--local` / `--remote` switch any more: the client always talks
to a server, and the flags say *which* one. Without an endpoint it uses the
platform remembered with the project, or the default platform; the gateway
is always the one the platform names (or `--gateway`).

`tnt server` takes only `--config <path>` (default
`~/.config/tnt/server.yaml`); every server option lives in that YAML file
(see [`tnt server`](#tnt-server--the-platform-api-locally)). The gateway
keeps its flags:

| Flag | Meaning |
|---|---|
| `--addr <host:port>` | Listen address (`127.0.0.1:8443` for the gateway) |
| `--state <dsn>` | MySQL/TiDB DSN to serve, or `@/path/to/file` to read it from a file, e.g. `root@tcp(127.0.0.1:4000)/tnt` (default `root@tcp(127.0.0.1:4000)/tnt`, or `TNT_STATE_DSN`, or the systemd credential `state-dsn`) |
| `--quiet` | Do not log the tunnels |
| `--public-timeout <duration>` | How long a public connection waits for its box before it is closed (`tnt gateway` only; default `60s`) |

Flags work before or after the command: `tnt --json box create web` and
`tnt box create web --json` are the same.

Environment:

| Variable | Meaning |
|---|---|
| `TNT_CONFIG_DIR` | Directory holding `config.json`, `keys/`, `pki/`, `node.json`, `server.yaml`, `ssh_host_ed25519` and `services/` |
| `TNT_STATE_DSN` | MySQL/TiDB DSN used by `tnt gateway` when `--state` is not given (also accepts `@/path/to/file`); `tnt server` ignores it |
| `CREDENTIALS_DIRECTORY` | systemd credential directory; if it holds `state-dsn`, `tnt gateway` uses that file when neither `--state` nor `TNT_STATE_DSN` is set; `tnt server` ignores it |
| `TNT_BASE_URL` | The platform to talk to, instead of the stored one (unattended runs) |
| `TNT_GATEWAY` | Same as `--gateway` (the client/gateway; `tnt server` ignores it) |
| `TNT_PROJECT` | The local project to speak for, instead of the current one |
| `TNT_PROJECT_ID` | The project id, for a run that carries the key itself |
| `TNT_PROJECT_KEY` | The project's private key, base64url, for a run that has no files |
| `TNT_FLEET_DIR` | Same as `--fleet-dir` |
| `TNT_PODMAN` | The podman CLI to use (default `podman` on PATH) |

## Exit codes

| Code | Meaning |
|---|---|
| 0 | Success |
| 1 | Runtime failure (API error, network error, no such box) |
| 2 | Usage error (unknown command, unknown flag, bad arguments) |

`tnt box ssh` is the exception: it exits with the status of the command it
ran in the box, so a script can see how it ended.

## Credentials and state

```
$XDG_CONFIG_HOME/tnt/config.json          (or ~/.config/tnt/config.json)
$XDG_CONFIG_HOME/tnt/keys/<name>.json     the project's private key (0600)
$XDG_CONFIG_HOME/tnt/pki/ca.crt          the authority's certificate
$XDG_CONFIG_HOME/tnt/pki/ca.key          its private key (0600)
$XDG_CONFIG_HOME/tnt/node.json           which fleet this machine serves
$XDG_CONFIG_HOME/tnt/ssh_host_ed25519    the machine's SSH host key
$XDG_CONFIG_HOME/tnt/services/           installed service files, pid files and logs
```

`config.json` says which projects this machine knows and which one is
current. `keys/<name>.json` holds a project's private key and is written
with mode 0600. Both are the client's files, and the private key never
leaves this machine — the platform only ever sees the public half.

The platform's **database** is a MySQL/TiDB database named by the
`database.dsn` in the server's configuration file. The client never opens it, it only tells the
server where it is. It holds the projects, the boxes, the fleets, the
machines, the publishes, the certificates and the open connections.

The schema is in [`internal/store/migrations/`](internal/store/migrations):
numbered `.sql` files, applied in order, each one recorded in
`schema_migrations`. So the data is not a pile of JSON any more:

- **The schema says what the data is.** A fleet's name is unique, a
  box's state is one of the
  four the platform knows, and a box always belongs to a project that is
  there. The database refuses the rows the code would have to check for.
- **A write is a transaction.** A box and the event that says it was
  created go in together, or not at all.
- **Two processes write at once without a lock file of our own.** The
  platform and the gateway share the same database; the server's
  transactions keep them apart. The platform writes the boxes, the fleets
  and the machines; the gateway writes the connections; neither rolls the
  other back.

A **fleet** is a pool of machines and its members are the **nodes**; a
**box** is a workload that runs on one of those nodes, so its record says
which node it landed on. The operator edits the database by hand with any
MySQL client — and the change takes effect at once: the platform reads the
database fresh before every operation.

`pki/` is the platform's certificate authority. It lives in the local
config directory so the platform and the gateway — two processes serving
the same data — use the same root: the platform signs client certificates
with it, and the gateway checks them against it.

The database's `certificates` table is the other half: every certificate
the platform signs, by serial number, with a `revoked_at` when it stops
vouching for one. Revoking is `DELETE /projects/{id}/certificates` — the
call `tnt` makes when it stops vouching for a project's certificates.
`tnt project rotate` does **not** revoke the certificates already issued:
they keep working until they expire, which is at most fifteen minutes.
Deleting `pki/` is the blunt way to invalidate every certificate at once —
every chain breaks, including the gateway's own.

## Running the tests

The tests need a MySQL/TiDB server. They use `TNT_TEST_STATE_DSN` (default
`root@tcp(127.0.0.1:4000)/`) and give every test process its own database
named `tnt_test_<pid>`:

```bash
cd tnt
go test ./...              # everything
go test -v ./...           # scenario-by-scenario output
go test -v -run TestFeatures ./...   # BDD scenarios only
go test -v -run TestEndToEnd .       # the whole journey, real processes
go test -v -run TestEndToEndScenarios .  # the feature scenarios, real processes
go test -v -run TestOpenAPIMatchesTheServer .  # the spec against the server
```

BDD uses [godog](https://github.com/cucumber/godog). Scenarios live in
`features/*.feature`, step definitions in `features_test.go`.

Most scenarios get a **real platform server** over its own database, so the
CLI makes real HTTP requests over a loopback socket. `features/api.feature`
is the exception: it uses an `httptest` server that answers exactly what the
scenario says, to pin down the client's side of the contract.

Two stand-ins are used, and neither is a mock of the protocol:

- **The platform API** for `api.feature` is that `httptest` server.
- **The gateway** used by most scenarios is a real TLS server: it completes a
  real handshake, so the SNI (`<publish name>.tnthub.app`) and the tunnel
  bytes are verified end to end. `features/gateway.feature` starts the real
  gateway instead.

### The end-to-end test

`e2e_test.go` is the other end of the scale: nothing is faked at all.

It compiles the binary, starts the platform and the gateway as two real
processes over one local database, and walks the path a person walks —
create a project, create a fleet, join it, hold the control channel open,
create a sandbox, forward a port through the gateway, proxy SSH through it,
delete the sandbox, leave the fleet. The bytes really travel: HTTP to the
platform, TLS to the gateway, with the certificate the platform issued.

It is slow, so `go test -short` skips it.

### The end-to-end scenarios

`e2e_scenarios_test.go` walks the scenarios of the feature files with the
same real pieces: the binary is a process, the platform is a process, the
gateway is a process, the machine is a process, and the data is a real
MySQL/TiDB database that two of them have open at the same time.

The journeys are named after the features they come from — the identity
(`project.feature`), the fleets and the boxes (`fleet.feature`,
`box.feature`), the machines and the capacity (`machines.feature`) and the
signatures (`api.feature`) — so a run says which scenarios really went
end to end:

```bash
go test -v -run TestEndToEndScenarios .
```

It is slow too, so `go test -short` skips it.

### The podman sandbox

`internal/sandbox` has two implementations: the **podman** sandbox, which
runs a box in a container, and the **stand-in**, which pretends. The
stand-in is what the scenarios and the end-to-end test use — they are
about the protocol, not about containers.

The podman sandbox has a test of its own, and it needs a real rootfs and a
rootful podman, so it is skipped when either is missing:

```bash
TNT_TEST_ROOTFS=/srv/tnt/fleet/rootfs go test -run TestPodman ./internal/sandbox/
```

It checks the things that are easy to get wrong: that the box's first
process is the rootfs's own init, that a second port does not restart the
box, that a sleeping box leaves no container behind, and that a deleted
box leaves no container and no files behind.

### The spec is checked against the server

`api/openapi.yaml` describes the platform API. `openapi_test.go` drives
the real server through every operation in it and checks that the answers
are the ones the spec promises — the status, the fields it requires, and no
fields it does not know about. It also checks the other way round: every
path the platform serves is in the spec.

A spec nobody serves is worse than no spec, so it cannot drift quietly.

## Layout

```
tnt/
├── main.go                  Entry point (signals + Env assembly)
├── .gitea/
│   └── workflows/
│       └── release.yaml     A v* tag is a release: six targets, tar.gz + SHA256SUMS
├── api/
│   └── openapi.yaml         The platform API, written down (OpenAPI 3.0)
├── features/
│   ├── project.feature      Projects: create / list / use / rotate / forget
│   ├── block.feature        Blocks: create / fork / public / mount / box root
│   ├── box.feature          box create / list / publish / port-forward
│   ├── boxfleet.feature     box and the fleet it lives in
│   ├── cli.feature          Global conventions
│   ├── api.feature          The platform API contract (fake API + fake gateway)
│   ├── gateway.feature      The real gateway: certificates, tunnels, public names
│   ├── fleet.feature        Fleets: create / list / join / delete / access (system project)
│   ├── server.feature       tnt server — the platform over real HTTP
│   ├── machines.feature     The pool: machines, placement, leaving
│   ├── network.feature      One network per box
│   ├── node.feature         Joining a fleet: connect and node
│   ├── sandbox.feature      The podman sandbox's behaviour
│   ├── ssh.feature          Into a box, over SSH: the box needs no sshd
│   └── service.feature      The server, gateway and fleet node services
├── features_test.go         godog suite + step definitions + the fakes
├── e2e_test.go              The whole journey: real binary, real processes
├── e2e_scenarios_test.go    The feature scenarios with real processes
├── openapi_test.go          The spec against the server, both ways
└── internal/
    ├── api/                 Platform API client (HTTP)
    ├── blockstore/          Block metadata (MySQL/TiDB behind Metadata) + S3 signing/object client
    ├── blockwriter/         Block writer: sparse layer, checkpoints, Linux NBD mount
    ├── cli/                 Command dispatch, project, box, block, fleet, server, gateway, service
    ├── project/             Local projects: the config file and the keys
    ├── sign/                The signature scheme: Ed25519 over the request
    ├── gateway/             TLS dialer with SNI, client certificate, wire framing
    ├── node/                The control channel, the publisher, the local node file
    ├── sandbox/             The podman sandbox and the stand-in
    ├── pty/                 The machine's own terminal for a box session
    ├── sshd/                The machine's SSH endpoint: the sessions run in the boxes
    ├── pki/                 The certificate authority: client and server certificates
    ├── platform/            The platform: API server + gateway
    ├── service/             Long-running daemons: unit files, pid files, logs
    └── store/               The platform's storage (MySQL/TiDB and migrations, including block metadata)
```

### How the feature files are split

**By user-visible behaviour (the command groups), not by Go package, and not
all in one file.**

Gherkin's unit is the feature, not the file; one file may hold several
features. `api.feature` is a file of its own because it tests a different
thing — the contract between the client and the platform. `gateway.feature`,
`network.feature` and `sandbox.feature` are separate for the same reason:
they pin the data plane and the runtime, not a command.

godog walks `features/` with `fs.WalkDir`, so subdirectories work too and
`Paths` does not change.

## Writing new scenarios

Add a `.feature` file under `features/`, and add the step implementations to
`initializeScenario` in `features_test.go`.

**Three traps** (all hit while writing this):

1. **A step regex does not carry the keyword.** godog strips `假如` / `那么` /
   `并且` before matching, so write `^输出应该包含 (.*)$`, not
   `^那么 输出应该包含 (.*)$`.
2. **A feature file declares its dialect.** Chinese keywords need
   `# language: zh-CN` at the top and `功能:` / `场景:` / `背景:` (not
   `Feature:` / `Scenario:`).
3. **`Strict: true` is required.** godog passes with undefined steps by
   default, so a missing step implementation would still be green.

### What an undefined step looks like

godog prints the glue it wants; paste it into `initializeScenario`:

```
You can implement step definitions for undefined steps with these snippets:

func StepDefinitioninition1() error {
	return godog.ErrPending
}
```

(The `inition` in the function name is an upstream godog rename; it is
harmless — rename the function after pasting.)

## Dependencies

| Package | Purpose |
|---|---|
| `github.com/cucumber/godog` | BDD framework (tests only) |
| `github.com/cucumber/messages` | pulled in by godog |
| `gopkg.in/yaml.v3` | reads `api/openapi.yaml` (tests only) |
| `github.com/gorilla/websocket` | the node's control channel |
| `github.com/gliderlabs/ssh` | the SSH protocol, server side: the machine's SSH endpoint |
| `golang.org/x/crypto` | the SSH protocol, client side: `tnt box ssh` |
| `golang.org/x/term` | the local terminal: is there one, and how big is it |
| `golang.org/x/sys` | the system calls behind the terminal and service code |
| `github.com/go-sql-driver/mysql` | the platform's database — pure Go, so no cgo |

All of them are pure Go: no cgo, so the binary still cross-compiles like a Go
binary does.
