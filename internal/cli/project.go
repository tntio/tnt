package cli

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"text/tabwriter"

	"gitea.com/tnthub/tnt/internal/project"
	"gitea.com/tnthub/tnt/internal/sign"
)

// The project commands are the identity of the client.
//
// A project is a key pair. The private key stays on this machine; the
// platform keeps the public key and checks every request against it.
// There is no token to copy around and no password to forget.
//
// A machine may know several projects and use one of them at a time —
// the current one. The others are there to be switched to, and to be
// shared with other machines: a project on a CI machine and the same
// project on a laptop are the same project.

// runProject dispatches the project subcommands.
func runProject(ctx context.Context, g *globals, args []string, env *Env) int {
	if len(args) == 0 {
		fmt.Fprintln(env.Stderr,
			"tnt project: expected a subcommand (create, list, use, current, rotate, forget, delete)")
		return ExitUsage
	}

	sub := args[0]
	rest := args[1:]

	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt project %s: %v\n", sub, err)
		return ExitUsage
	}
	if err := rejectServerFlags(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt project %s: %v\n", sub, err)
		return ExitUsage
	}
	if err := rejectFleetSettings(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt project %s: %v\n", sub, err)
		return ExitUsage
	}
	if err := rejectFleetFlag(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt project %s: %v\n", sub, err)
		return ExitUsage
	}

	switch sub {
	case "create":
		return projectCreate(ctx, g, rest, env)
	case "list", "ls":
		return projectList(ctx, g, rest, env)
	case "use":
		return projectUse(ctx, g, rest, env)
	case "current":
		return projectCurrent(ctx, g, rest, env)
	case "rotate":
		return projectRotate(ctx, g, rest, env)
	case "forget":
		return projectForget(ctx, g, rest, env)
	case "delete":
		return projectDelete(ctx, g, rest, env)
	default:
		fmt.Fprintf(env.Stderr, "tnt project: unknown subcommand %q\n", sub)
		return ExitUsage
	}
}

// projectCreate makes a project.
//
// The key pair is made here, on this machine: the public half goes to
// the platform and the private half never leaves. The platform gives the
// key an id — derived from the key itself — and that id is what the
// project is from then on.
func projectCreate(ctx context.Context, g *globals, args []string, env *Env) int {
	if len(args) != 1 {
		fmt.Fprintln(env.Stderr, "tnt project create: expected exactly one project name")
		return ExitUsage
	}
	name := strings.TrimSpace(args[0])
	if name == "" {
		fmt.Fprintln(env.Stderr, "tnt project create: the project needs a name")
		return ExitUsage
	}
	if _, err := env.Store.Entry(name); err == nil {
		fmt.Fprintf(env.Stderr,
			"tnt project create: a project named %s already exists on this machine\n", name)
		return ExitUsage
	}

	key, err := sign.Generate()
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt project create: %v\n", err)
		return ExitError
	}

	conn, err := g.openPlatform(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt project create: %v\n", err)
		return ExitError
	}
	defer conn.close()

	created, err := conn.client.CreateProject(ctx, name, key.PublicKeyBase64())
	if err != nil {
		reportAPIError(env, "tnt project create", err)
		return ExitError
	}

	if err := saveProject(env, name, created.ID, g.savedEndpoint(), key); err != nil {
		fmt.Fprintf(env.Stderr, "tnt project create: %v\n", err)
		return ExitError
	}

	if g.output == "json" {
		return reportJSON(env, map[string]any{
			"id":   created.ID,
			"name": name,
		})
	}
	fmt.Fprintf(env.Stdout, "Project %s created (id=%s)\n", name, created.ID)
	return ExitOK
}

// saveProject writes a project to the local store: the entry in the
// config file and the key in its own file.
func saveProject(env *Env, name, id, endpoint string, key sign.Keypair) error {
	entry := project.Entry{
		ID:        id,
		Endpoint:  endpoint,
		PublicKey: key.PublicKeyBase64(),
	}
	if err := env.Store.Put(name, entry); err != nil {
		return err
	}
	return env.Store.SaveKey(name, &project.Key{
		ID:         id,
		PublicKey:  key.PublicKeyBase64(),
		PrivateKey: base64.RawURLEncoding.EncodeToString(key.Seed()),
	})
}

// projectList shows the projects this machine knows.
func projectList(ctx context.Context, g *globals, args []string, env *Env) int {
	if len(args) != 0 {
		fmt.Fprintf(env.Stderr, "tnt project list: unexpected argument %q\n", args[0])
		return ExitUsage
	}

	config, err := env.Store.Load()
	if err != nil {
		if !isNotFound(err) {
			fmt.Fprintf(env.Stderr, "tnt project list: %v\n", err)
			return ExitError
		}
		config = &project.Config{}
	}

	if g.output == "json" {
		projects := []map[string]any{}
		for _, name := range config.Names() {
			entry := config.Projects[name]
			projects = append(projects, map[string]any{
				"name":     name,
				"id":       entry.ID,
				"endpoint": entry.Endpoint,
				"current":  name == config.Current,
			})
		}
		return reportJSON(env, map[string]any{"projects": projects})
	}

	w := tabwriter.NewWriter(env.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tID\tPLATFORM")
	for _, name := range config.Names() {
		entry := config.Projects[name]
		mark := " "
		if name == config.Current {
			mark = "*"
		}
		fmt.Fprintf(w, "%s %s\t%s\t%s\n", mark, name, entry.ID, entry.Endpoint)
	}
	w.Flush()
	return ExitOK
}

// projectUse makes a project the current one.
func projectUse(ctx context.Context, g *globals, args []string, env *Env) int {
	if len(args) != 1 {
		fmt.Fprintln(env.Stderr, "tnt project use: expected exactly one project name")
		return ExitUsage
	}
	name, err := localProject(env, args[0])
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt project use: %v\n", err)
		return ExitUsage
	}

	if err := env.Store.Use(name); err != nil {
		if isNotFound(err) {
			fmt.Fprintf(env.Stderr, "tnt project use: no project named %s on this machine\n", name)
			return ExitUsage
		}
		fmt.Fprintf(env.Stderr, "tnt project use: %v\n", err)
		return ExitError
	}

	entry, err := env.Store.Entry(name)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt project use: %v\n", err)
		return ExitError
	}
	if g.output == "json" {
		return reportJSON(env, map[string]any{"current": name, "id": entry.ID})
	}
	fmt.Fprintf(env.Stdout, "Now using project %s (id=%s)\n", name, entry.ID)
	return ExitOK
}

// projectCurrent says which project is in use.
func projectCurrent(ctx context.Context, g *globals, args []string, env *Env) int {
	if len(args) != 0 {
		fmt.Fprintf(env.Stderr, "tnt project current: unexpected argument %q\n", args[0])
		return ExitUsage
	}

	entry, err := env.Store.Current()
	if err != nil {
		if isNotFound(err) {
			fmt.Fprintln(env.Stderr,
				"tnt project current: there is no project yet — run `tnt project create <name>`")
			return ExitError
		}
		fmt.Fprintf(env.Stderr, "tnt project current: %v\n", err)
		return ExitError
	}

	name, err := env.Store.CurrentName()
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt project current: %v\n", err)
		return ExitError
	}
	if g.output == "json" {
		return reportJSON(env, map[string]any{
			"name":     name,
			"id":       entry.ID,
			"endpoint": entry.Endpoint,
		})
	}
	fmt.Fprintf(env.Stdout, "Project %s (id=%s)\n", name, entry.ID)
	if entry.Endpoint != "" {
		fmt.Fprintf(env.Stdout, "Platform: %s\n", entry.Endpoint)
	}
	return ExitOK
}

// projectRotate replaces a project's key.
//
// The old key stops working the moment the platform has the new one:
// that is the point — it is how a leaked key is put out of business. The
// request itself is signed with the old key, so only its holder may
// replace it.
func projectRotate(ctx context.Context, g *globals, args []string, env *Env) int {
	if len(args) != 1 {
		fmt.Fprintln(env.Stderr, "tnt project rotate: expected exactly one project name")
		return ExitUsage
	}
	name, err := localProject(env, args[0])
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt project rotate: %v\n", err)
		return ExitUsage
	}

	cred, err := env.Store.Select(name)
	if err != nil {
		if isNotFound(err) {
			fmt.Fprintf(env.Stderr, "tnt project rotate: no project named %s on this machine\n", name)
			return ExitUsage
		}
		fmt.Fprintf(env.Stderr, "tnt project rotate: %v\n", err)
		return ExitError
	}

	key, err := sign.Generate()
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt project rotate: %v\n", err)
		return ExitError
	}

	conn, err := g.openProject(ctx, env, cred)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt project rotate: %v\n", err)
		return ExitError
	}
	defer conn.close()

	rotated, err := conn.client.RotateProjectKey(ctx, cred.ID, key.PublicKeyBase64())
	if err != nil {
		reportAPIError(env, "tnt project rotate", err)
		return ExitError
	}

	if err := env.Store.SaveKey(name, &project.Key{
		ID:         cred.ID,
		PublicKey:  key.PublicKeyBase64(),
		PrivateKey: base64.RawURLEncoding.EncodeToString(key.Seed()),
	}); err != nil {
		fmt.Fprintf(env.Stderr, "tnt project rotate: %v\n", err)
		return ExitError
	}

	if g.output == "json" {
		return reportJSON(env, map[string]any{"id": rotated.ID, "name": name})
	}
	fmt.Fprintf(env.Stdout, "Project %s rotated (id=%s)\n", name, rotated.ID)
	return ExitOK
}

// projectForget removes a project from this machine.
//
// Only the local half: the project is still on the platform, and another
// machine that knows the key may still use it. Use `tnt project delete`
// to take it away for good.
func projectForget(ctx context.Context, g *globals, args []string, env *Env) int {
	if len(args) != 1 {
		fmt.Fprintln(env.Stderr, "tnt project forget: expected exactly one project name")
		return ExitUsage
	}
	name, err := localProject(env, args[0])
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt project forget: %v\n", err)
		return ExitUsage
	}

	if err := env.Store.Forget(name); err != nil {
		if isNotFound(err) {
			fmt.Fprintf(env.Stderr, "tnt project forget: no project named %s on this machine\n", name)
			return ExitUsage
		}
		fmt.Fprintf(env.Stderr, "tnt project forget: %v\n", err)
		return ExitError
	}

	if g.output == "json" {
		return reportJSON(env, map[string]any{"forgotten": name})
	}
	fmt.Fprintf(env.Stdout, "Forgot project %s\n", name)
	return ExitOK
}

// projectDelete removes a project from the platform.
//
// The project has to be empty: boxes that belong to it would lose their
// owner, and the machines carrying them would keep running something
// nobody may reach.
func projectDelete(ctx context.Context, g *globals, args []string, env *Env) int {
	if len(args) != 1 {
		fmt.Fprintln(env.Stderr, "tnt project delete: expected exactly one project name")
		return ExitUsage
	}
	name, err := localProject(env, args[0])
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt project delete: %v\n", err)
		return ExitUsage
	}

	cred, err := env.Store.Select(name)
	if err != nil {
		if isNotFound(err) {
			fmt.Fprintf(env.Stderr, "tnt project delete: no project named %s on this machine\n", name)
			return ExitUsage
		}
		fmt.Fprintf(env.Stderr, "tnt project delete: %v\n", err)
		return ExitError
	}

	conn, err := g.openProject(ctx, env, cred)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt project delete: %v\n", err)
		return ExitError
	}
	defer conn.close()

	if err := conn.client.DeleteProject(ctx, cred.ID); err != nil {
		reportAPIError(env, "tnt project delete", err)
		return ExitError
	}

	// The project is gone on the platform, so it is gone here too.
	if err := env.Store.Forget(name); err != nil && !isNotFound(err) {
		fmt.Fprintf(env.Stderr, "tnt project delete: %v\n", err)
		return ExitError
	}

	if g.output == "json" {
		return reportJSON(env, map[string]any{"deleted": name, "id": cred.ID})
	}
	fmt.Fprintf(env.Stdout, "Project %s deleted (id=%s)\n", name, cred.ID)
	return ExitOK
}

// defaultProjectName is what a machine's first project is called.
//
// It is "default": the name says what it is. A machine may know several
// projects later, and the current one is the default — the way a profile
// is in other tools.
func defaultProjectName() string {
	return "default"
}

// isNotFound says whether the error is about a project that is not there.
func isNotFound(err error) bool {
	return errors.Is(err, project.ErrNotFound)
}
