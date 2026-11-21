package platform

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"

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
func (s *Server) createPublish(w http.ResponseWriter, r *http.Request, boxName string) {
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

	// The box is in the path; the body only says which port inside it.
	var body struct {
		Port int `json:"port"`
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
	if body.Port < 1 || body.Port > 65535 {
		writeError(r, w, http.StatusBadRequest, "bad_request",
			"the port is required — it is the port inside the box")
		return
	}

	// The box has to be on a machine that can carry it. A box whose
	// machine is gone — it is down, or it was taken out of the fleet —
	// is put on the fleet's least loaded machine.
	//
	// A box that has nowhere to go waits for capacity: the client is
	// told at once, and the platform puts the box on a machine as soon
	// as one has room.
	box, found := s.store.BoxByOwner(user.ID, boxName)
	if !found {
		writeError(r, w, http.StatusNotFound, "box_not_found",
			fmt.Sprintf("box %q does not exist", boxName))
		return
	}
	placed, machine, err := s.store.PlaceBox(box.ID)
	if err != nil {
		writeFault(r, w, err)
		return
	}

	// The machine that carried the box before still has the box's
	// container. It has to let the box go: the files are the same
	// files — the fleet directory is shared — and two containers
	// writing to one box would ruin it.
	//
	// A machine that is not there is told when it comes back.
	if placed.Release != "" && placed.Release != machine.ID {
		if s.hub.Release(placed.Release, placed.ID, placed.Name) {
			if err := s.store.ClearRelease(placed.ID); err != nil {
				s.hub.logf("could not record that the machine let the box %s go: %v", placed.ID, err)
			}
		}
	}

	backend := store.NewBackend(s.store, token)
	publish, err := backend.CreatePublish(r.Context(), boxName, body.Port)
	if err != nil {
		writeFault(r, w, err)
		return
	}

	// A client asked for the box, and that is written down.
	//
	// The box's clock runs from the last thing that happened to it: a
	// box somebody just asked for is not a box that has been sitting
	// idle, and it must not be put to sleep while the client is on its
	// way.
	if err := s.store.RecordEvent(publish.Box, api.EventAsked,
		"a client asked for the box"); err != nil {
		s.hub.logf("could not record the event of the box %s: %v", publish.Box, err)
	}

	// Tell the machine to publish it, and wait for it to say it has. A
	// name that leads nowhere is worse than no name at all, so the
	// publish is only handed out once the tunnel is open.
	//
	// The machine may not be there after all. The box waits for a
	// machine then, and the client is told at once rather than waiting
	// for one that may never come back.
	if err := s.hub.Assign(publish.Node, publish.ID, publish.Box, boxName, publish.Port); err != nil {
		backend.DeletePublish(r.Context(), publish.ID)
		if fault, ok := api.AsFault(err); ok && fault.Code == api.CodeWaitingCapacity {
			if err := s.store.WaitForCapacity(placed.ID,
				"the machine that was to run the box is not there"); err != nil {
				s.hub.logf("could not put the box %s back to waiting: %v", placed.ID, err)
			}
		}
		writeFault(r, w, err)
		return
	}

	writeJSON(w, http.StatusCreated, api.Publish{
		ID:      publish.ID,
		Host:    store.PublishName(publish.ID),
		Box:     boxName,
		Port:    publish.Port,
		Gateway: s.hub.gateway(),
		State:   api.PublishReady,
	})
}

// listPublishes answers with the caller's open publishes on a box.
//
// A publish is one client's way in, so the list is the account's own: two
// clients asking for the same port hold two publishes.
func (s *Server) listPublishes(w http.ResponseWriter, r *http.Request, boxName string) {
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

	backend := store.NewBackend(s.store, token)
	publishes, err := backend.ListPublishes(r.Context(), boxName)
	if err != nil {
		writeFault(r, w, err)
		return
	}
	for i := range publishes {
		publishes[i].Gateway = s.hub.gateway()
	}
	if publishes == nil {
		publishes = []api.Publish{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"publishes": publishes})
}

// deletePublish closes a publish.
//
// The machine stops publishing the port, and the name goes away with it.
//
// The box is part of the path, so it has to be the box the publish
// actually opens: a publish id does not become a way into a different box
// by naming it under that box.
func (s *Server) deletePublish(w http.ResponseWriter, r *http.Request, boxName, id string) {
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

	box, ok := s.store.BoxByOwner(user.ID, boxName)
	if !ok {
		writeError(r, w, http.StatusNotFound, "box_not_found",
			fmt.Sprintf("box %q does not exist", boxName))
		return
	}

	// Find it first: the machine has to be told to stop publishing.
	publish, found := s.store.FindPublish(id)
	if !found || publish.Owner != user.ID || publish.Box != box.ID {
		writeError(r, w, http.StatusNotFound, "publish_not_found",
			fmt.Sprintf("there is no publish with that id on box %q", boxName))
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
