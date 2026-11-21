package platform

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"tnthub.com/tnt/internal/api"
	"tnthub.com/tnt/internal/store"
)

// createPublish opens a way into a port of a box.
//
// The client asks, the platform picks the machine that carries the box and
// tells it to publish the port to the gateway, and the answer is the name
// the client uses from then on.
//
// The name is per publish, not per box: two clients asking for the same
// port get two names, and one of them going away does not take the other
// one with it.
func (s *Server) createPublish(w http.ResponseWriter, r *http.Request) {
	token, ok := s.requireToken(w, r)
	if !ok {
		return
	}
	user, found := s.store.UserByToken(token)
	if !found {
		writeError(r, w, http.StatusUnauthorized, "invalid_token", "the token was rejected by the platform")
		return
	}
	noteUser(r, user.Login)

	var body struct {
		Box  string `json:"box"`
		Port int    `json:"port"`
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(r, w, http.StatusBadRequest, "bad_request", "could not read the request body")
		return
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			writeError(r, w, http.StatusBadRequest, "bad_request", "the request body is not valid JSON")
			return
		}
	}
	if strings.TrimSpace(body.Box) == "" {
		writeError(r, w, http.StatusBadRequest, "bad_request", "the box name is required")
		return
	}
	if body.Port < 1 || body.Port > 65535 {
		writeError(r, w, http.StatusBadRequest, "bad_request",
			"the port is required — it is the port inside the box")
		return
	}

	backend := store.NewBackend(s.store, token)
	publish, err := backend.CreatePublish(r.Context(), body.Box, body.Port)
	if err != nil {
		writeFault(r, w, err)
		return
	}

	// Tell the machine to publish it, and wait for it to say it has. A
	// name that leads nowhere is worse than no name at all, so the
	// publish is only handed out once the tunnel is open.
	if err := s.hub.Assign(publish.Node, publish.ID, body.Box, publish.Port); err != nil {
		backend.DeletePublish(r.Context(), publish.ID)
		writeFault(r, w, err)
		return
	}

	writeJSON(w, http.StatusCreated, api.Publish{
		ID:      publish.ID,
		Host:    store.PublishName(publish.ID),
		Box:     body.Box,
		Port:    publish.Port,
		Gateway: s.hub.gateway(),
		State:   api.PublishReady,
	})
}

// deletePublish closes a publish.
//
// The machine stops publishing the port, and the name goes away with it.
func (s *Server) deletePublish(w http.ResponseWriter, r *http.Request, id string) {
	token, ok := s.requireToken(w, r)
	if !ok {
		return
	}
	user, found := s.store.UserByToken(token)
	if !found {
		writeError(r, w, http.StatusUnauthorized, "invalid_token", "the token was rejected by the platform")
		return
	}
	noteUser(r, user.Login)

	// Find it first: the machine has to be told to stop publishing.
	publish, found := s.store.FindPublish(id)
	if !found {
		writeError(r, w, http.StatusNotFound, "publish_not_found",
			"there is no publish with that id")
		return
	}

	backend := store.NewBackend(s.store, token)
	if err := backend.DeletePublish(r.Context(), id); err != nil {
		writeFault(r, w, err)
		return
	}

	s.hub.Unassign(publish.Node, publish.ID)
	writeJSON(w, http.StatusOK, map[string]string{"deleted": id})
}
