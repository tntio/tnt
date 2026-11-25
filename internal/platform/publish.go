package platform

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/store"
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
func (s *Server) createPublish(w http.ResponseWriter, r *http.Request, boxID string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)

	// The box is in the path; the body says what to open: a port of the
	// box, or the box itself. A public publish says so too: the name is
	// the address, and the port is open to anybody.
	var body struct {
		Kind   string `json:"kind"`
		Port   int    `json:"port"`
		Public bool   `json:"public"`
		Name   string `json:"name"`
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

	kind := strings.TrimSpace(body.Kind)
	if kind == "" {
		kind = api.PublishKindPort
	}
	switch kind {
	case api.PublishKindPort:
		if body.Port < 1 || body.Port > 65535 {
			writeError(r, w, http.StatusBadRequest, "bad_request",
				"the port is required — it is the port inside the box")
			return
		}
	case api.PublishKindShell:
		// The session runs in the box: there is no port of it to name.
		body.Port = 0
	default:
		writeError(r, w, http.StatusBadRequest, "bad_request",
			"a publish opens a port of a box or the box itself")
		return
	}

	// The box has to be on a machine that can carry it. A box whose
	// machine is gone — it is down, or it was taken out of the fleet —
	// is put on the fleet's least loaded machine.
	//
	// A box that has nowhere to go waits for capacity: the client is
	// told at once, and the platform puts the box on a machine as soon
	// as one has room.
	box, found := s.ownBox(project, boxID)
	if !found {
		writeError(r, w, http.StatusNotFound, "box_not_found",
			fmt.Sprintf("box %q does not exist", boxID))
		return
	}

	// A public publish is a name, not a client's way in: it does not
	// place the box, it does not boot the box, and it does not need a
	// machine to be there right now. The record is the whole thing; the
	// first public connection wakes the box, and the machine registers
	// the name when it is running.
	//
	// A box that is already running is a box the name works for now, so
	// the machine is told to register it at once.
	if body.Public {
		if kind != api.PublishKindPort {
			writeError(r, w, http.StatusBadRequest, "bad_request",
				"a public publish opens a port, not the box itself")
			return
		}

		backend := store.NewBackend(s.store, project.ID)
		publish, err := backend.CreatePublicPublish(r.Context(), boxID, body.Port, body.Name)
		if err != nil {
			writeFault(r, w, err)
			return
		}

		if box.State == api.BoxStateRunning && box.Node != "" && s.hub.Online(box.Node) {
			if err := s.hub.Register(box.Node, publish.ID, box.ID,
				box.Name, publish.Port, publish.Kind); err != nil {
				// The record stands: the machine registers it again
				// when it reconnects, and the first client wakes the
				// box if it is asleep by then.
				s.hub.logf("could not register the public publish %s: %v", publish.ID, err)
			}
		}

		writeJSON(w, http.StatusCreated, api.Publish{
			ID:      publish.ID,
			Host:    store.PublishName(publish.ID),
			Box:     box.Name,
			Port:    publish.Port,
			Kind:    publish.Kind,
			Public:  true,
			Gateway: s.hub.gateway(),
			State:   api.PublishReady,
		})
		return
	}

	placed, machine, left, err := s.store.PlaceBox(box.ID)
	if err != nil {
		writeFault(r, w, err)
		return
	}

	// The machine that carried the box before still has the box's
	// container. It has to let the box go: the files are the same
	// files — the fleet directory is shared — and two containers
	// writing to one box would ruin it.
	//
	// A machine that is not there hears about it when it comes back:
	// it reports the boxes it still runs, and the platform tells it to
	// let go of the ones that moved away.
	if left != "" {
		s.hub.Release(left, placed.ID, placed.Name)
	}

	backend := store.NewBackend(s.store, project.ID)
	var publish *store.Publish
	if kind == api.PublishKindShell {
		publish, err = backend.CreateShellPublish(r.Context(), boxID)
	} else {
		publish, err = backend.CreatePublish(r.Context(), boxID, body.Port)
	}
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
	if err := s.hub.Assign(machine.ID, publish.ID, publish.Box, box.Name, publish.Port, publish.Kind); err != nil {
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
		Box:     box.Name,
		Port:    publish.Port,
		Kind:    publish.Kind,
		Gateway: s.hub.gateway(),
		State:   api.PublishReady,
	})
}

// listPublishes answers with the caller's open publishes on a box.
//
// A publish is one client's way in, so the list is the account's own: two
// clients asking for the same port hold two publishes.
func (s *Server) listPublishes(w http.ResponseWriter, r *http.Request, boxID string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)

	backend := store.NewBackend(s.store, project.ID)
	publishes, err := backend.ListPublishes(r.Context(), boxID)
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
func (s *Server) deletePublish(w http.ResponseWriter, r *http.Request, boxID, id string) {
	project, ok := s.requireProject(w, r)
	if !ok {
		return
	}
	noteProject(r, project)

	box, ok := s.ownBox(project, boxID)
	if !ok {
		writeError(r, w, http.StatusNotFound, "box_not_found",
			fmt.Sprintf("box %q does not exist", boxID))
		return
	}

	// Find it first: the machine has to be told to stop publishing.
	publish, found := s.store.FindPublish(id)
	if !found || publish.Project != project.ID || publish.Box != box.ID {
		writeError(r, w, http.StatusNotFound, "publish_not_found",
			fmt.Sprintf("there is no publish with that id on box %q", boxID))
		return
	}

	backend := store.NewBackend(s.store, project.ID)
	if err := backend.DeletePublish(r.Context(), id); err != nil {
		writeFault(r, w, err)
		return
	}

	s.hub.Unassign(box.Node, publish.ID)
	writeJSON(w, http.StatusOK, map[string]string{"deleted": id})
}
