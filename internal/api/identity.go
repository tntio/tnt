package api

import (
	"errors"
	"fmt"
	"strings"
)

// Identity is a thing a person may name.
//
// Everything the platform keeps has an id — that is what the API takes —
// and a name, which is what people say. A person may type either one, and
// the client works out which it is.
//
// The id is unique by construction. The name is not: a name is a label
// a person gives a thing, and it may be used twice — two boxes of the
// same project may both be called "web". That is why the name is never
// enough on its own.
type Identity struct {
	// ID is the thing's identifier.
	ID string
	// Name is what the thing is called.
	Name string
}

// IdentityError says that an identity does not name exactly one thing.
//
// There are two ways to fail, and they are told apart:
//
//   - the identity names nothing at all;
//   - the identity names more than one thing.
//
// The second one is the interesting one: the client must not pick one of
// them for the person, so the error says which ones it found and the
// person says which one they meant.
type IdentityError struct {
	// Identity is what was typed.
	Identity string
	// Matches are the things the identity names. It is empty when the
	// identity names nothing.
	Matches []Identity
	// Ambiguous says whether the identity named too many things, as
	// opposed to none.
	Ambiguous bool
}

func (e *IdentityError) Error() string {
	if !e.Ambiguous {
		return fmt.Sprintf("nothing is called %q", e.Identity)
	}
	ids := make([]string, 0, len(e.Matches))
	for _, m := range e.Matches {
		ids = append(ids, m.ID)
	}
	return fmt.Sprintf("%q names %d things: %s", e.Identity, len(e.Matches), strings.Join(ids, ", "))
}

// Resolve finds the thing an identity names.
//
// The order is fixed, and it is the same for every kind of thing:
//
//   - an **id** wins. It is unique by construction, so there is nothing
//     to choose between, and an id that is pasted in always means the
//     thing it was copied from;
//   - then a **name** — but only when exactly one thing carries it. A
//     name that two things carry is not a name of anything: the client
//     says so and lets the person use the id.
//
// The things it looks at are the caller's own: a project is the unit of
// isolation, and what another project owns is not there to be named.
//
// An identity that names nothing is an error too, and so is one that
// names more than one thing.
func Resolve(identity string, candidates []Identity) (Identity, error) {
	identity = strings.TrimSpace(identity)
	if identity == "" {
		return Identity{}, &IdentityError{Identity: identity}
	}

	// The id first: it is the one thing that cannot be ambiguous.
	for _, candidate := range candidates {
		if candidate.ID == identity {
			return candidate, nil
		}
	}

	matches := []Identity{}
	for _, candidate := range candidates {
		if candidate.Name == identity {
			matches = append(matches, candidate)
		}
	}

	switch len(matches) {
	case 0:
		return Identity{}, &IdentityError{Identity: identity}
	case 1:
		return matches[0], nil
	default:
		return Identity{}, &IdentityError{
			Identity:  identity,
			Matches:   matches,
			Ambiguous: true,
		}
	}
}

// ResolveID finds the id an identity names.
//
// It is Resolve for the callers that only need the id.
func ResolveID(identity string, candidates []Identity) (string, error) {
	found, err := Resolve(identity, candidates)
	if err != nil {
		return "", err
	}
	return found.ID, nil
}

// Ambiguous says whether an error is about an identity that named more
// than one thing.
//
// The two failures need different words: "there is no such box" and
// "which box did you mean" are not the same message.
func Ambiguous(err error) bool {
	var ie *IdentityError
	if !errors.As(err, &ie) {
		return false
	}
	return ie.Ambiguous
}

// MatchedIDs returns the ids an ambiguous identity named.
//
// It is empty for an error that is not about ambiguity.
func MatchedIDs(err error) []string {
	var ie *IdentityError
	if !errors.As(err, &ie) {
		return nil
	}
	ids := make([]string, 0, len(ie.Matches))
	for _, m := range ie.Matches {
		ids = append(ids, m.ID)
	}
	return ids
}
