package cli

import (
	"context"
	"fmt"
	"strings"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/project"
)

// The identity of a thing.
//
// A person may type the id of a box or the name of one, and the client
// works out which it is: an id is unique by construction, so it always
// wins, and a name is only used when exactly one thing carries it.
//
// The platform's API takes ids — the identity is resolved here, on the
// client, and the id is what goes on the wire.

// resolveBox finds the box an identity names.
//
// The boxes it looks at are the caller's own: a project is the unit of
// isolation, and the boxes of another project are not the caller's to
// name, let alone to act on.
//
// A name may be used twice — two boxes of the same project may carry it
// — and then the name is not enough: the client says so and asks for
// the id.
func resolveBox(ctx context.Context, client *api.Client, identity string) (api.Box, error) {
	boxes, err := client.ListBoxes(ctx)
	if err != nil {
		return api.Box{}, err
	}

	candidates := make([]api.Identity, 0, len(boxes))
	for _, box := range boxes {
		candidates = append(candidates, api.Identity{ID: box.ID, Name: box.Name})
	}

	found, err := api.Resolve(identity, candidates)
	if err != nil {
		return api.Box{}, identityError("box", "boxes", identity, err)
	}
	for _, box := range boxes {
		if box.ID == found.ID {
			return box, nil
		}
	}
	return api.Box{}, fmt.Errorf("no box matches %q", identity)
}

// resolveBlock finds the block an identity names.
//
// The blocks it looks at are the caller's own and the public blocks:
// private blocks of other projects are not there to be named.
func resolveBlock(ctx context.Context, client *api.Client, identity string) (api.Block, error) {
	blocks, err := client.ListBlocks(ctx)
	if err != nil {
		return api.Block{}, err
	}
	candidates := make([]api.Identity, 0, len(blocks))
	for _, block := range blocks {
		candidates = append(candidates, api.Identity{ID: block.ID, Name: block.Name})
	}
	found, err := api.Resolve(identity, candidates)
	if err != nil {
		return api.Block{}, identityError("block", "blocks", identity, err)
	}
	for _, block := range blocks {
		if block.ID == found.ID {
			return block, nil
		}
	}
	return api.Block{}, fmt.Errorf("no block matches %q", identity)
}

// resolveFleet finds the fleet an identity names.
//
// The fleets it looks at are the ones the caller may use.
func resolveFleet(ctx context.Context, client *api.Client, identity string) (api.Fleet, error) {
	fleets, err := client.ListFleets(ctx)
	if err != nil {
		return api.Fleet{}, err
	}

	candidates := make([]api.Identity, 0, len(fleets))
	for _, fleet := range fleets {
		candidates = append(candidates, api.Identity{ID: fleet.ID, Name: fleet.Name})
	}

	found, err := api.Resolve(identity, candidates)
	if err != nil {
		return api.Fleet{}, identityError("fleet", "fleets", identity, err)
	}
	for _, fleet := range fleets {
		if fleet.ID == found.ID {
			return fleet, nil
		}
	}
	return api.Fleet{}, fmt.Errorf("no fleet matches %q", identity)
}

// resolveProject finds the local project an identity names.
//
// The local projects are the ones this machine knows. Their names are
// unique here — the config file is a map — but their ids are what the
// platform knows them by, and an id may be typed as well.
func resolveProject(config *project.Config, identity string) (string, error) {
	candidates := []api.Identity{}
	for _, name := range config.Names() {
		entry := config.Projects[name]
		candidates = append(candidates, api.Identity{ID: entry.ID, Name: name})
	}

	found, err := api.Resolve(identity, candidates)
	if err != nil {
		return "", identityError("project", "projects", identity, err)
	}
	for _, name := range config.Names() {
		if config.Projects[name].ID == found.ID {
			return name, nil
		}
	}
	return "", fmt.Errorf("no project matches %q", identity)
}

// localProject finds the local project an identity names.
//
// It is the same rule as everywhere else: an id wins, and a name has to
// be unique among the projects this machine knows.
func localProject(env *Env, identity string) (string, error) {
	config, err := env.Store.Load()
	if err != nil {
		if isNotFound(err) {
			return "", fmt.Errorf("no project matches %q", identity)
		}
		return "", err
	}

	return resolveProject(config, identity)
}

// identityError words the failure of a resolution.
//
// Two failures, two sentences: an identity that names nothing is a
// mistake, and an identity that names too much is a question — the
// answer is the id of the one that was meant.
func identityError(kind, plural, identity string, err error) error {
	if api.Ambiguous(err) {
		ids := api.MatchedIDs(err)
		return fmt.Errorf("%q names %d %s (%s) — use the id",
			identity, len(ids), plural, strings.Join(ids, ", "))
	}
	return fmt.Errorf("no %s matches %q", kind, identity)
}
