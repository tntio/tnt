package cli

import (
	"errors"
	"fmt"
	"net/http"

	"gitea.com/tnthub/tnt/internal/api"
)

// reportAPIError prints a platform error the way it should be printed.
//
// The code and the message are for humans; the request id is what support
// needs to find the request, so it goes on its own line.
func reportAPIError(env *Env, prefix string, err error) {
	var apiErr *api.APIError
	if errors.As(err, &apiErr) {
		if apiErr.Status == http.StatusUnauthorized {
			// The platform did not accept the signature. That is one
			// thing with many causes, and the code says which.
			fmt.Fprintf(env.Stderr, "%s: the platform rejected the signature (%d): %s\n", prefix, apiErr.Status, apiErr.Code)
		} else {
			fmt.Fprintf(env.Stderr, "%s: %v\n", prefix, apiErr)
		}
		if apiErr.RequestID != "" {
			fmt.Fprintf(env.Stderr, "%s: request_id=%s\n", prefix, apiErr.RequestID)
		}
		return
	}
	fmt.Fprintf(env.Stderr, "%s: %v\n", prefix, err)
}

// reportRequestID prints the request id of an error, if it has one.
//
// Some errors print their own message — "the platform rejected the
// signature" reads better than an error code — but the request id still
// belongs on the screen, because that is what support asks for.
func reportRequestID(env *Env, err error) {
	var apiErr *api.APIError
	if errors.As(err, &apiErr) && apiErr.RequestID != "" {
		fmt.Fprintf(env.Stderr, "tnt: request_id=%s\n", apiErr.RequestID)
	}
}
