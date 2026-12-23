package platform

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/store"
)

// internalWakeKey is the name of the key the gateway uses to wake a box.
const internalWakeKey = "wake"

// internalKeyHeader carries the shared key.
const internalKeyHeader = "X-TNT-Internal-Key"

// wake is the platform's internal half of a public connection.
//
// A public client reaches the gateway with a name, and the gateway knows
// which box that name belongs to. If the box is asleep, nobody is
// carrying it: the gateway cannot open a tunnel to a machine that is not
// publishing. So it asks the platform to wake the box, and this is where
// that request lands.
//
// The request is not a public one. The gateway and the platform share a
// database, and the key in it says the caller is the gateway.
func (s *Server) wake(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeInternal(r) {
		writeError(r, w, http.StatusUnauthorized, "invalid_internal_key",
			"the wake request did not come from the gateway")
		return
	}

	var body struct {
		Publish string `json:"publish"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(r, w, http.StatusBadRequest, "bad_request", "the request body is not valid JSON")
		return
	}

	publish, found := s.store.FindPublish(body.Publish)
	if !found || !publish.Public {
		writeError(r, w, http.StatusNotFound, "publish_not_found",
			fmt.Sprintf("there is no public publish %q", body.Publish))
		return
	}
	box, found := s.store.BoxByID(publish.Box)
	if !found {
		writeError(r, w, http.StatusNotFound, api.CodeBoxNotFound,
			fmt.Sprintf("the box of the publish %q is gone", body.Publish))
		return
	}

	// A box that is stopping is finishing its final checkpoint. Waking it
	// now would race the old writer's release with a new mount. The
	// gateway resets the public connection instead of waiting for a box
	// that is on its way down.
	if box.State == api.BoxStateStopping {
		writeError(r, w, http.StatusConflict, api.CodeBoxStopping,
			fmt.Sprintf("the box %q is stopping — wait for it to stop before waking it", box.Name))
		return
	}

	// The answer does not wait for the box: booting it is the machine's
	// work, and the gateway already knows how long it is willing to
	// wait. Saying "the platform has it" is enough.
	go s.wakeBox(box)
	writeJSON(w, http.StatusAccepted, map[string]string{
		"waking": box.ID,
		"box":    box.Name,
	})
}

// authorizeInternal says whether a request carries the shared key.
func (s *Server) authorizeInternal(r *http.Request) bool {
	key, ok := s.store.InternalKey(internalWakeKey)
	if !ok || key == "" {
		return false
	}
	got := r.Header.Get(internalKeyHeader)
	return subtle.ConstantTimeCompare([]byte(got), []byte(key)) == 1
}

// wakeBox puts a box on a machine and registers its public names.
//
// It is the same path a client takes when it asks for a box: the box is
// placed, the machine that carried it before lets it go, and the machine
// is told to publish. The difference is the reason. Here it is a public
// connection, and there is no client waiting on an HTTP response — the
// gateway is waiting for the control connection instead.
func (s *Server) wakeBox(box store.Box) {
	// A box that is already starting is on its way up: the machine that
	// is booting it reports running and registers its public publishes
	// when it comes up. Sending another instruction now would start the
	// same box a second time.
	box, starting, err := s.store.BeginBoxStart(box.ID, "a public connection asked for the box")
	if err != nil {
		s.hub.logf("could not wake the box %s: %v", box.ID, err)
		return
	}
	if !starting && box.State == api.BoxStateStarting {
		return
	}

	placed, machine, left, err := s.store.PlaceBox(box.ID)
	if err != nil {
		s.hub.logf("could not wake the box %s: %v", box.ID, err)
		return
	}
	if left != "" {
		s.hub.Release(left, placed.ID, placed.Name)
	}

	if err := s.store.RecordEvent(placed.ID, api.EventAsked,
		"a public connection asked for the box"); err != nil {
		s.hub.logf("could not record the event of the box %s: %v", placed.ID, err)
	}

	for _, publish := range s.store.PublicPublishes(placed.ID) {
		publish := publish
		go func() {
			if err := s.hub.Assign(machine.ID, publish.ID, publish.Box,
				placed.Name, publish.Port, publish.Kind); err != nil {
				s.hub.logf("could not wake the box %s for %s: %v",
					placed.Name, publish.ID, err)
			}
		}()
	}
}
