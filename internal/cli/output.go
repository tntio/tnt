package cli

import (
	"encoding/json"
	"fmt"
	"io"
)

// printJSON writes a value as indented JSON.
//
// Used for the --output json mode of the commands that produce a single
// result. Streaming commands (port-forward, ssh-proxy) do not support it.
func printJSON(w io.Writer, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("encode output: %w", err)
	}
	if _, err := fmt.Fprintln(w, string(raw)); err != nil {
		return fmt.Errorf("write output: %w", err)
	}
	return nil
}

// reportJSON writes a value as JSON and says how the command went.
//
// It is the --output json mode of the commands that produce a single
// result.
func reportJSON(env *Env, v any) int {
	if err := printJSON(env.Stdout, v); err != nil {
		fmt.Fprintf(env.Stderr, "tnt: %v\n", err)
		return ExitError
	}
	return ExitOK
}
