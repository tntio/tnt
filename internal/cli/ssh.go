package cli

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/user"
	"strings"
	"sync"
	"time"

	gossh "golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/term"

	"gitea.com/tnthub/tnt/internal/gateway"
)

// sshTimeout is how long the client waits for the SSH handshake.
//
// The handshake is over a tunnel that is already open, so it is quick
// when it works at all.
const sshTimeout = 30 * time.Second

// sshHost is the name the client says it is talking to.
//
// It is not a host name: the other end is the machine that carries the
// box, reached through a tunnel the platform opened. The name only has
// to be there.
const sshHost = "tnt"

// sshHostSuffix is what the ssh configuration puts after the box's
// name.
//
// The configuration matches `*.tnthub`, so the host the user types is
// the box's name with this after it. The suffix is dropped before the
// name is looked up.
const sshHostSuffix = ".tnthub"

// boxSSH connects to a box's shell.
//
// The box needs no sshd of its own: the machine that carries it speaks
// the SSH protocol, and the session runs **in the box** — the box's own
// filesystem, the box's own processes.
//
// Two ways to use it:
//
//	tnt box ssh web -- ls -l     the client line speaks SSH itself
//	tnt box ssh web --stdio      the bytes are piped, and the system's
//	                             own ssh does the talking
//
// The second one is what puts the ordinary `ssh` into a box:
//
//	Host *.tnthub
//		ProxyCommand tnt box ssh --stdio %h
//		StrictHostKeyChecking=no
//		UserKnownHostsFile=/dev/null
//		LogLevel ERROR
//
// The host key is the machine's, and it is not checked: the tunnel is
// already the client's proof of who it is, and the key says nothing
// about the box. Nothing is kept, so every connection is a first
// sighting — and ssh says so on INFO at every one of them, which is why
// the level is turned down. Coder's ssh configuration does the same.
func boxSSH(ctx context.Context, g *globals, args []string, env *Env) int {
	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box ssh: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetSettings(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box ssh: %v\n", err)
		return ExitUsage
	}
	if err := rejectFleetFlag(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt box ssh: %v\n", err)
		return ExitUsage
	}

	// The configuration the user may ask for comes before the box: it
	// is not about any box at all.
	if g.printConfig {
		fmt.Fprint(env.Stdout, sshConfigSnippet())
		return ExitOK
	}

	if len(args) != 1 {
		fmt.Fprintln(env.Stderr, "tnt box ssh: usage: tnt box ssh <box> [--stdio] [-- command]")
		return ExitUsage
	}

	// The command to run in the box. It is everything after the
	// separator, so that its flags are the command's and not tnt's.
	command := strings.Join(g.trailing, " ")

	// The system's own ssh does the talking under --stdio: it asks for
	// the agent, it forwards the ports, it names the user and it asks
	// for the subsystem. tnt's own flags would have nothing to say,
	// and saying nothing quietly would hide a wrong command line.
	if g.stdio {
		if flag := stdioFlag(g); flag != "" {
			fmt.Fprintf(env.Stderr,
				"tnt box ssh: %s means nothing with --stdio — the system's own ssh does that\n",
				flag)
			return ExitUsage
		}
	}

	if g.sftp && command != "" {
		fmt.Fprintln(env.Stderr, "tnt box ssh: a session is either the sftp subsystem or a command, not both")
		return ExitUsage
	}

	// The remote forwards are read before anything is opened: a
	// forward that is written wrongly is a mistake in the command
	// line, and it should be said so before the box is even woken up.
	forwards, err := parseRemoteForwards(g.remoteForwards)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box ssh: %v\n", err)
		return ExitUsage
	}

	// The variables of the session are read for the same reason.
	variables, err := sessionEnv(g.env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box ssh: %v\n", err)
		return ExitUsage
	}

	conn, err := g.connect(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box ssh: %v\n", err)
		return ExitError
	}
	defer conn.close()

	// The box is named by a name or an id, and the candidates are the
	// caller's own boxes: nobody gets into a box of another project.
	//
	// The name may come from the ssh configuration, where it is the
	// host the user typed: mybox.tnthub.
	box, err := resolveBox(ctx, conn.client, strings.TrimSuffix(args[0], sshHostSuffix))
	if err != nil {
		reportAPIError(env, "tnt box ssh", err)
		return ExitError
	}

	// The way in: a publish of the box's shell. It is not a port — the
	// session runs in the box.
	publish, err := conn.client.CreateShellPublish(ctx, box.ID)
	if err != nil {
		reportAPIError(env, "tnt box ssh", err)
		return ExitError
	}
	defer conn.client.DeletePublish(ctx, box.ID, publish.ID)

	dialer, cleanup, err := g.openTunnel(ctx, env, conn, g.gatewayAddress(publish.Gateway))
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box ssh: %v\n", err)
		return ExitError
	}
	defer cleanup()

	tunnel, br, err := dialGateway(ctx, dialer, publish.ID, gateway.Request{Kind: gateway.KindShell})
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box ssh: %v\n", err)
		return ExitError
	}
	defer tunnel.Close()

	if g.stdio {
		return sshPipe(ctx, tunnel, br, env)
	}

	opts := sshOptions{
		command:  command,
		login:    g.user,
		forward:  g.forward,
		agent:    g.agent,
		sftp:     g.sftp,
		forwards: forwards,
		tty:      g.tty,
		env:      variables,
	}
	return sshClient(ctx, tunnel, br, opts, env)
}

// sessionEnv reads the variables of a command line.
//
// The syntax is Coder's: one flag may carry several variables, written
// as NAME=VALUE and separated by commas.
func sessionEnv(values []string) ([]string, error) {
	variables := []string{}
	for _, value := range values {
		for _, pair := range strings.Split(value, ",") {
			pair = strings.TrimSpace(pair)
			if pair == "" {
				continue
			}
			name, _, ok := strings.Cut(pair, "=")
			if !ok || strings.TrimSpace(name) == "" {
				return nil, fmt.Errorf("an environment variable is written as NAME=VALUE, got %q", pair)
			}
			variables = append(variables, pair)
		}
	}
	return variables, nil
}

// stdioFlag says which flag was given to a `--stdio` session, where it
// means nothing.
func stdioFlag(g *globals) string {
	for _, f := range []struct {
		given bool
		name  string
	}{
		{g.forwardSet, "--forward"},
		{g.agentSet, "--agent"},
		{g.userSet, "--user"},
		{g.sftpSet, "--sftp"},
		{g.remoteForwardSet, "--remote-forward"},
	} {
		if f.given {
			return f.name
		}
	}
	return ""
}

// sshOptions are the things the client was asked for.
type sshOptions struct {
	// command is what to run in the box. Empty means a shell.
	command string
	// login is the name the session runs as inside the box. Empty
	// means the name of the person at the keyboard.
	login string
	// forward is the local port that is forwarded into the box.
	forward string
	// agent says the client's ssh agent goes into the box.
	agent bool
	// sftp says the session is the sftp subsystem.
	sftp bool
	// forwards are the ports that are forwarded from the box.
	forwards []remoteForward
	// tty says the session is given a terminal even when it runs a
	// command.
	tty bool
	// env are the variables the session is given.
	env []string
}

// sshPipe hands the tunnel's bytes to the standard input and back.
//
// It is what `--stdio` is: the bytes go straight through, and whatever
// is on the other end of them does the talking. The system's own ssh
// does the talking here.
func sshPipe(ctx context.Context, tunnel net.Conn, br *bufio.Reader, env *Env) int {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		io.Copy(tunnel, env.Stdin)
		// Half-close, so the other side sees the end of the input.
		if c, ok := tunnel.(interface{ CloseWrite() error }); ok {
			c.CloseWrite()
		}
	}()
	go func() {
		defer wg.Done()
		io.Copy(env.Stdout, br)
	}()

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-ctx.Done():
	}
	return ExitOK
}

// sshClient speaks SSH to the machine, and runs the command in the box.
//
// The session is the client's own: the handshake goes to the machine's
// SSH endpoint through the tunnel, and what the session runs is run in
// the box.
func sshClient(ctx context.Context, tunnel net.Conn, br *bufio.Reader, opts sshOptions, env *Env) int {
	config := &gossh.ClientConfig{
		User: loginName(opts.login),
		// The host key is the machine's, and it is not checked: the
		// tunnel is already the proof of who the client is, and the key
		// says nothing about the box.
		HostKeyCallback: gossh.InsecureIgnoreHostKey(),
		Timeout:         sshTimeout,
	}

	// The gateway's answer was read through the reader, and reading it
	// may have pulled the first bytes of the session along with it.
	// They are read from there, or they are lost.
	conn, chans, reqs, err := gossh.NewClientConn(bufferedConn{Conn: tunnel, br: br}, sshHost, config)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box ssh: the handshake failed: %v\n", err)
		return ExitError
	}
	client := gossh.NewClient(conn, chans, reqs)
	defer client.Close()

	// A command line that is cancelled does not leave a session
	// running: the connection goes with it.
	go func() {
		<-ctx.Done()
		client.Close()
	}()

	// The client's ssh agent goes into the box when it is asked for.
	// The agent is the client's own: the client serves it, and the
	// machine only carries the bytes.
	if opts.agent {
		if err := forwardAgent(client); err != nil {
			fmt.Fprintf(env.Stderr, "tnt box ssh: %v\n", err)
			return ExitError
		}
	}

	// A forwarded port is a local listener whose connections travel
	// into the box.
	if opts.forward != "" {
		listener, err := forwardPorts(client, opts.forward)
		if err != nil {
			fmt.Fprintf(env.Stderr, "tnt box ssh: %v\n", err)
			return ExitError
		}
		defer listener.Close()
	}

	// The sftp subsystem is a session of its own: the SFTP protocol
	// goes over it, and the client's own streams carry it.
	if opts.sftp {
		return sshSftp(ctx, client, opts, env)
	}

	session, err := client.NewSession()
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box ssh: the session failed: %v\n", err)
		return ExitError
	}
	defer session.Close()

	session.Stdout = env.Stdout
	session.Stderr = env.Stderr

	// The session's input is this machine's own input, and it is written
	// into the session by hand.
	//
	// The session library would do it by itself, and then wait for it:
	// the session is not over until the person at the keyboard has said
	// that there is no more. A command that has answered is over, and it
	// does not wait for the keyboard — so the writing is done here, and
	// the session is free to end when the command ends.
	if env.Stdin != nil {
		stdin, err := session.StdinPipe()
		if err != nil {
			fmt.Fprintf(env.Stderr, "tnt box ssh: the session's input failed: %v\n", err)
			return ExitError
		}
		go func() {
			io.Copy(stdin, env.Stdin)
			stdin.Close()
		}()
	}

	// The agent is asked for on the session, before the session starts:
	// the box has to know about it before the command begins.
	if opts.agent {
		if err := agent.RequestAgentForwarding(session); err != nil {
			fmt.Fprintf(env.Stderr, "tnt box ssh: the box refused the ssh agent: %v\n", err)
			return ExitError
		}
	}

	// The remote forwards are the other way round: the machine listens,
	// and what comes to that listener travels back over this connection
	// to the address on this machine.
	for _, forward := range opts.forwards {
		if err := sshRemoteForward(ctx, env.Stderr, client, forward); err != nil {
			fmt.Fprintf(env.Stderr, "tnt box ssh: %v\n", err)
			return ExitError
		}
		fmt.Fprintf(env.Stderr, "tnt box ssh: the remote forward is ready: %s\n", forward.describe())
	}

	// The variables the session is given. They have to be sent before
	// the session starts: the box's command is started with them.
	for _, pair := range opts.env {
		name, value, _ := strings.Cut(pair, "=")
		if err := session.Setenv(name, value); err != nil {
			fmt.Fprintf(env.Stderr, "tnt box ssh: the variable %q was refused: %v\n", name, err)
			return ExitError
		}
	}

	// A command is run without a terminal: its output is what it says,
	// not what a terminal would make of it. A session with no command
	// is a person at a keyboard, and a person gets a terminal — when
	// there is one here to give.
	//
	// A command that asks for a terminal gets one whether or not there
	// is one here: that is what asking for one means.
	name, rows, cols, hasTerminal := localTerminal(env.Stdin)
	if opts.tty || (opts.command == "" && hasTerminal) {
		if !hasTerminal {
			// There is no terminal here to copy the size from, so
			// the size is one that fits: the same one Coder uses.
			name, rows, cols = "xterm-256color", 128, 128
		} else {
			// The terminal here stops being a terminal and becomes a
			// wire: the keys go to the box as they are typed, and the
			// box's own terminal does the echoing. A terminal that
			// echoed as well would show every key twice.
			//
			// It is given back when the session is over — it belongs
			// to the person at the keyboard, not to the box.
			restore, err := rawTerminal(env.Stdin)
			if err != nil {
				fmt.Fprintf(env.Stderr, "tnt box ssh: the terminal was not changed: %v\n", err)
				return ExitError
			}
			defer restore()
		}
		modes := gossh.TerminalModes{gossh.ECHO: 1, gossh.TTY_OP_ISPEED: 14400}
		if err := session.RequestPty(name, rows, cols, modes); err != nil {
			fmt.Fprintf(env.Stderr, "tnt box ssh: the terminal was refused: %v\n", err)
			return ExitError
		}
	}
	if opts.command == "" {
		err = session.Shell()
	} else {
		err = session.Start(opts.command)
	}

	// The window is watched while the session lasts: when it changes,
	// the box is told, so that the program inside lays itself out for
	// the window there is now.
	if hasTerminal {
		defer watchWindow(session, env.Stdin)()
		// The size the session was asked for can be out of date
		// already, so it is told again now that there is a session to
		// tell.
		sendWindowSize(session, env.Stdin)
	}

	// One wait, and one only: the session's own status is what the
	// command left behind.
	waitErr := session.Wait()
	if err != nil && waitErr == nil {
		waitErr = err
	}
	if waitErr == nil {
		return ExitOK
	}

	// The command's own status is the client's status: a script that
	// runs something in a box has to be able to see how it ended.
	var exitErr *gossh.ExitError
	if errors.As(waitErr, &exitErr) {
		return exitErr.ExitStatus()
	}
	if errors.Is(waitErr, io.EOF) {
		return ExitOK
	}
	fmt.Fprintf(env.Stderr, "tnt box ssh: %v\n", waitErr)
	return ExitError
}

// loginName is the name the session runs as inside the box.
//
// It is the name of the person at the keyboard, unless another one was
// asked for. The name says which *user* the session runs as — never
// which box: the box is the tunnel's.
func loginName(wanted string) string {
	wanted = strings.TrimSpace(wanted)
	if wanted != "" {
		return wanted
	}

	if current, err := user.Current(); err == nil && current.Username != "" {
		return current.Username
	}
	return "tnt"
}

// forwardAgent lets the client's ssh agent into the box.
//
// The client serves its own agent: the box gets a socket, and every
// connection to it comes back to the client, which answers from the
// agent it has.
func forwardAgent(client *gossh.Client) error {
	socket := strings.TrimSpace(os.Getenv("SSH_AUTH_SOCK"))
	if socket == "" {
		return fmt.Errorf("there is no ssh agent to forward — SSH_AUTH_SOCK is not set")
	}

	if err := agent.ForwardToRemote(client, socket); err != nil {
		return fmt.Errorf("the ssh agent could not be reached: %w", err)
	}
	return nil
}

// subsystemRequest asks for a subsystem.
//
// It is the shape the SSH protocol gives the request. The library's own
// session cannot ask for one — it insists on the session being started
// first, and a subsystem *is* the session — so the request is asked for
// here.
type subsystemRequest struct {
	Subsystem string
}

// sshSftp opens the sftp subsystem and carries the protocol.
//
// The files are the box's own: the sftp server runs inside the box, so
// it sees the box's filesystem and the box's permissions.
func sshSftp(ctx context.Context, client *gossh.Client, opts sshOptions, env *Env) int {
	ch, reqs, err := client.OpenChannel("session", nil)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box ssh: the session failed: %v\n", err)
		return ExitError
	}
	defer ch.Close()

	// The session's own status is what the sftp server left behind, and
	// it is what the command returns: a session that failed is not a
	// session that worked.
	status := make(chan int, 1)
	go func() {
		code := 0
		for req := range reqs {
			ok := false
			if req.Type == "exit-status" && len(req.Payload) >= 4 {
				code = int(binary.BigEndian.Uint32(req.Payload))
				ok = true
			}
			if req.WantReply {
				_ = req.Reply(ok, nil)
			}
		}
		status <- code
	}()

	// The agent is asked for before the subsystem starts, so that the
	// box knows about it before the transfer begins.
	if opts.agent {
		ok, err := ch.SendRequest("auth-agent-req@openssh.com", true, nil)
		if err != nil || !ok {
			fmt.Fprintln(env.Stderr, "tnt box ssh: the box refused the ssh agent")
			return ExitError
		}
	}

	ok, err := ch.SendRequest("subsystem", true, gossh.Marshal(subsystemRequest{Subsystem: "sftp"}))
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt box ssh: the sftp subsystem failed: %v\n", err)
		return ExitError
	}
	if !ok {
		fmt.Fprintln(env.Stderr, "tnt box ssh: the box refused the sftp subsystem")
		return ExitError
	}

	var wg sync.WaitGroup
	wg.Add(3)

	go func() {
		defer wg.Done()
		_, _ = io.Copy(ch, env.Stdin)
		_ = ch.CloseWrite()
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(env.Stdout, ch)
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(env.Stderr, ch.Stderr())
	}()

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-ctx.Done():
	}

	// The session's end comes with its status: the channel is closed
	// after the request that carries it.
	select {
	case code := <-status:
		return code
	case <-ctx.Done():
		return ExitOK
	}
}

// forwardPorts opens a local port and sends what comes to it into the
// box.
//
// The port is a port of the box: the machine dials the box's own
// address, the same way it does for a published port.
func forwardPorts(client *gossh.Client, spec string) (net.Listener, error) {
	parsed, err := ParsePortSpec(spec)
	if err != nil {
		return nil, err
	}

	listener, err := net.Listen("tcp", parsed.Address())
	if err != nil {
		return nil, fmt.Errorf("the local port could not be opened: %w", err)
	}

	go func() {
		for {
			local, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer local.Close()

				remote, err := client.Dial("tcp",
					fmt.Sprintf("127.0.0.1:%d", parsed.RemotePort))
				if err != nil {
					return
				}
				defer remote.Close()

				relayBytes(local, remote)
			}()
		}
	}()

	return listener, nil
}

// relayBytes carries bytes in both directions until either side is done.
func relayBytes(a io.ReadWriteCloser, b io.ReadWriteCloser) {
	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		_, _ = io.Copy(a, b)
		_ = a.Close()
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(b, a)
		_ = b.Close()
	}()

	wg.Wait()
}

// bufferedConn reads through the reader the handshake left behind.
//
// The gateway's answer was read through a buffered reader, and reading
// it may have pulled the first bytes of the session along with it. They
// are read from there, or they are lost.
type bufferedConn struct {
	net.Conn
	br *bufio.Reader
}

// Read reads through the reader.
func (c bufferedConn) Read(p []byte) (int, error) {
	return c.br.Read(p)
}

// localTerminal says what the local terminal looks like.
//
// The box's terminal is made the same size: a program that lays its
// output out for a terminal of that size has to be told one.
func localTerminal(in io.Reader) (name string, height, width int, ok bool) {
	f, isFile := in.(*os.File)
	if !isFile {
		return "", 0, 0, false
	}
	fd := int(f.Fd())
	if !term.IsTerminal(fd) {
		return "", 0, 0, false
	}

	name = strings.TrimSpace(os.Getenv("TERM"))
	if name == "" {
		name = "xterm-256color"
	}
	width, height, err := term.GetSize(fd)
	if err != nil {
		return name, 24, 80, true
	}
	return name, height, width, true
}

// sshConfigSnippet is the ssh configuration that puts the ordinary ssh
// into a box.
//
// It is what `tnt box ssh --print-config` prints: the caller puts it in
// ~/.ssh/config, and `ssh mybox.tnthub` goes into the box.
func sshConfigSnippet() string {
	binary := "tnt"
	if path, err := os.Executable(); err == nil && path != "" {
		binary = path
	}
	return fmt.Sprintf(`# ------------START-TNT---------------
# This section is managed by tnt. DO NOT EDIT.
#
# The host is the box's name: ssh mybox.tnthub goes into mybox.
Host *%s
	ProxyCommand %s box ssh --stdio %%h
	StrictHostKeyChecking=no
	UserKnownHostsFile=/dev/null
	LogLevel ERROR
# ------------END-TNT---------------
`, sshHostSuffix, binary)
}
