package cli

import (
	"context"
	"errors"
	"fmt"

	"tnthub.com/tnt/internal/api"
	"tnthub.com/tnt/internal/credential"
	"tnthub.com/tnt/internal/pki"
)

// runAuth dispatches the auth subcommands.
func runAuth(ctx context.Context, g *globals, args []string, env *Env) int {
	if len(args) == 0 {
		fmt.Fprintln(env.Stderr, "tnt auth: expected a subcommand (login, whoami, logout)")
		return ExitUsage
	}

	sub := args[0]
	rest := args[1:]

	if err := rejectUnknown(g.unknown); err != nil {
		fmt.Fprintf(env.Stderr, "tnt auth %s: %v\n", sub, err)
		return ExitUsage
	}

	if err := rejectServerFlags(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt auth %s: %v\n", sub, err)
		return ExitUsage
	}

	if err := rejectFleetSettings(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt auth %s: %v\n", sub, err)
		return ExitUsage
	}
	if err := rejectFleetFlag(g); err != nil {
		fmt.Fprintf(env.Stderr, "tnt auth %s: %v\n", sub, err)
		return ExitUsage
	}

	switch sub {
	case "login":
		return authLogin(ctx, g, rest, env)
	case "whoami":
		return authWhoami(ctx, g, rest, env)
	case "logout":
		return authLogout(ctx, g, rest, env)
	default:
		fmt.Fprintf(env.Stderr, "tnt auth: unknown subcommand %q\n", sub)
		return ExitUsage
	}
}

// reportAPIError prints a platform error the way it should be printed.
//
// The code and the message are for humans; the request id is what support
// needs to find the request, so it goes on its own line.
func reportAPIError(env *Env, prefix string, err error) {
	var apiErr *api.APIError
	if errors.As(err, &apiErr) {
		fmt.Fprintf(env.Stderr, "%s: %v\n", prefix, apiErr)
		if apiErr.RequestID != "" {
			fmt.Fprintf(env.Stderr, "%s: request_id=%s\n", prefix, apiErr.RequestID)
		}
		return
	}
	fmt.Fprintf(env.Stderr, "%s: %v\n", prefix, err)
}

// reportRequestID prints the request id of an error, if it has one.
//
// Some errors print their own message — "the token was rejected by the
// platform" reads better than an error code — but the request id still
// belongs on the screen, because that is what support asks for.
func reportRequestID(env *Env, err error) {
	var apiErr *api.APIError
	if errors.As(err, &apiErr) && apiErr.RequestID != "" {
		fmt.Fprintf(env.Stderr, "tnt: request_id=%s\n", apiErr.RequestID)
	}
}

// authLogin logs the user in.
//
// With --token the given token is used. Without it, a new token is created
// on the platform — the token is what identifies the user, so a new token
// means a new account.
func authLogin(ctx context.Context, g *globals, args []string, env *Env) int {
	if len(args) > 0 {
		fmt.Fprintf(env.Stderr, "tnt auth login: unexpected argument %q\n", args[0])
		return ExitUsage
	}

	conn, err := g.openPlatform(ctx, env, g.token)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt auth login: %v\n", err)
		return ExitError
	}
	defer conn.close()
	client := conn.client

	// A token given on the command line is the user's own; verify it works
	// before storing it.
	if g.hasToken {
		user, err := client.Whoami(ctx)
		if err != nil {
			if api.IsAuthError(err) {
				fmt.Fprintln(env.Stderr, "tnt auth login: the token was rejected by the platform")
				reportRequestID(env, err)
				return ExitError
			}
			reportAPIError(env, "tnt auth login", err)
			return ExitError
		}

		if err := env.Store.Save(&credential.Credential{
			Token:    g.token,
			Endpoint: g.endpoint,
		}); err != nil {
			fmt.Fprintf(env.Stderr, "tnt auth login: %v\n", err)
			return ExitError
		}

		if g.output == "json" {
			return reportJSON(env, map[string]any{
				"token": g.token,
				"user":  user,
			})
		}
		fmt.Fprintf(env.Stdout, "Logged in as %s\n", describeUser(user))
		return ExitOK
	}

	// No token given: ask the platform for one.
	created, err := client.CreateToken(ctx)
	if err != nil {
		reportAPIError(env, "tnt auth login", err)
		return ExitError
	}

	if err := env.Store.Save(&credential.Credential{
		Token:    created.Token,
		Endpoint: g.endpoint,
	}); err != nil {
		fmt.Fprintf(env.Stderr, "tnt auth login: %v\n", err)
		return ExitError
	}

	if g.output == "json" {
		return reportJSON(env, map[string]any{
			"token": created.Token,
			"user":  created.User,
		})
	}
	fmt.Fprintf(env.Stdout, "Logged in as %s\n", describeUser(&created.User))
	return ExitOK
}

// authWhoami shows the account behind the stored token.
func authWhoami(ctx context.Context, g *globals, args []string, env *Env) int {
	if len(args) > 0 {
		fmt.Fprintf(env.Stderr, "tnt auth whoami: unexpected argument %q\n", args[0])
		return ExitUsage
	}

	token := g.token
	if !g.hasToken {
		stored, err := tokenFromStore(env)
		if err != nil {
			fmt.Fprintf(env.Stderr, "tnt auth whoami: %v\n", err)
			return ExitError
		}
		token = stored
	}

	conn, err := g.openPlatform(ctx, env, token)
	if err != nil {
		fmt.Fprintf(env.Stderr, "tnt auth whoami: %v\n", err)
		return ExitError
	}
	defer conn.close()

	user, err := conn.client.Whoami(ctx)
	if err != nil {
		reportAPIError(env, "tnt auth whoami", err)
		return ExitError
	}

	if g.output == "json" {
		return reportJSON(env, map[string]any{
			"user":  user,
			"token": token,
		})
	}
	fmt.Fprintf(env.Stdout, "%s\n", describeUser(user))
	return ExitOK
}

// authLogout gives up the stored token, and the certificates it bought.
//
// A certificate is a bearer credential: whoever holds it is the account,
// whether or not they still have the token. So logging out revokes them at
// the platform first — the gateway checks the record on every handshake,
// which is how a certificate stops working before its fifteen minutes are
// up.
//
// Revoking is best effort. An unreachable platform must not trap somebody
// in a session they want out of: the token is forgotten anyway, and the
// certificates expire on their own soon enough.
func authLogout(ctx context.Context, g *globals, args []string, env *Env) int {
	if len(args) > 0 {
		fmt.Fprintf(env.Stderr, "tnt auth logout: unexpected argument %q\n", args[0])
		return ExitUsage
	}

	revoked := 0
	if cred, err := env.Store.Load(); err == nil {
		endpoint := g.endpoint
		if endpoint == "" {
			endpoint = cred.Endpoint
		}
		n, err := revokeCertificates(ctx, g, env, cred.Token, endpoint)
		switch {
		case err != nil:
			fmt.Fprintf(env.Stderr, "tnt auth logout: the platform did not revoke the certificates: %v\n", err)
			fmt.Fprintf(env.Stderr, "tnt auth logout: they expire on their own within %d minutes\n",
				int(pki.ClientLifetime.Minutes()))
		default:
			revoked = n
		}
	}

	if err := env.Store.Clear(); err != nil {
		fmt.Fprintf(env.Stderr, "tnt auth logout: %v\n", err)
		return ExitError
	}

	if g.output == "json" {
		return reportJSON(env, map[string]any{"logged_out": true, "revoked": revoked})
	}
	fmt.Fprintln(env.Stdout, "Logged out")
	return ExitOK
}

// revokeCertificates asks the platform to revoke everything the token
// bought.
//
// The endpoint may come from the stored credential, so logging out reaches
// the platform the token was issued for even when no --endpoint is given.
func revokeCertificates(ctx context.Context, g *globals, env *Env, token, endpoint string) (int, error) {
	local := *g
	local.endpoint = endpoint

	conn, err := local.openPlatform(ctx, env, token)
	if err != nil {
		return 0, err
	}
	defer conn.close()

	return conn.client.RevokeCertificates(ctx)
}

// describeUser renders a user for human output.
//
// An administrator is marked, because the fleet commands — and only they —
// depend on it, and knowing which account you are saves a puzzled
// "administrators only".
func describeUser(u *api.User) string {
	if u == nil {
		return "unknown"
	}
	for _, s := range []string{u.Login, u.Email, u.ID} {
		if s != "" {
			if u.Admin {
				return s + " (administrator)"
			}
			return s
		}
	}
	return "unknown"
}

// reportJSON writes a JSON result and returns the exit code.
func reportJSON(env *Env, v any) int {
	if err := printJSON(env.Stdout, v); err != nil {
		fmt.Fprintf(env.Stderr, "tnt: %v\n", err)
		return ExitError
	}
	return ExitOK
}
