package cli

import (
	"context"

	"tnthub.com/tnt/internal/api"
	"tnthub.com/tnt/internal/local"
)

// backend is what the CLI needs from the platform.
//
// Two implementations satisfy it:
//
//   - api.Client talks to the platform API over HTTP. The platform API does
//     not exist yet, so it is only used when it is asked for explicitly.
//   - local.Backend keeps everything in a local file. This is the default,
//     so tnt is usable today.
//
// Keeping the interface here (rather than in the platform package) is
// deliberate: the CLI decides what it needs, and both implementations are
// swappable without touching the command code.
type backend interface {
	// Whoami resolves the account behind the current token.
	Whoami(ctx context.Context) (*api.User, error)
	// CreateToken issues a new token, which means a new account.
	CreateToken(ctx context.Context) (*api.Token, error)
	// CreateBox creates a sandbox.
	CreateBox(ctx context.Context, name string) (*api.Box, error)
	// ListBoxes returns the boxes belonging to the current account.
	ListBoxes(ctx context.Context) ([]api.Box, error)
}

// backendFor builds the backend for the current mode.
func (g *globals) backendFor(env *Env, token string) (backend, error) {
	if g.remote {
		return &api.Client{Endpoint: g.endpoint, Token: token}, nil
	}

	store := local.NewStore(env.statePath())
	return local.NewBackend(store, token), nil
}

// localGateway starts the in-process gateway used by the local backend.
//
// It is only needed by the commands that reach a box. It speaks the same
// TLS+SNI scheme as the real gateway, so nothing else in the client has to
// know which one it is talking to.
func (g *globals) localGateway(env *Env) (*local.Gateway, error) {
	if g.remote {
		return nil, nil
	}
	store := local.NewStore(env.statePath())
	return local.StartGateway(store)
}
