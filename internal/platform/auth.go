package platform

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"io"
	"net/http"
	"sync"
	"time"

	"tnthub.com/tnt/internal/api"
	"tnthub.com/tnt/internal/sign"
	"tnthub.com/tnt/internal/store"
)

// The platform does not keep a secret for a project: it keeps the public
// key and checks every signature against it. What it does keep is a
// memory of the nonces it has already seen, because a signature that can
// be replayed is not a signature at all.

// maxBody is how much of a request body is read to sign it.
//
// The API speaks JSON and the bodies are small. The limit is here so that
// a large upload cannot be used to make the platform read everything into
// memory.
const maxBody = 1 << 20

// requireProject checks the request's signature and says who is asking.
//
// The order of the checks matters:
//
//  1. The header has to be a signature of this scheme.
//  2. The project has to exist — otherwise there is no key to check
//     against.
//  3. The date has to be close enough to now, so that a captured request
//     cannot be replayed much later.
//  4. The signature has to match the request, byte for byte.
//  5. The nonce has to be new. This comes last on purpose: a nonce is
//     only spent once the request is known to be genuine, so nobody can
//     burn a project's nonces with made up requests.
//
// It returns the project the request speaks for.
func (s *Server) requireProject(w http.ResponseWriter, r *http.Request) (store.Project, bool) {
	project, fault := verify(s.store, s.nonces, r)
	if fault != nil {
		writeError(r, w, fault.Status, fault.Code, fault.Message)
		return store.Project{}, false
	}
	return project, true
}

// verify checks a request's signature and says who is asking.
//
// It is the same check for every kind of request — the API calls and the
// machine's control connection alike — so it lives here and not in a
// handler.
func verify(st *store.Store, nonces *nonceSet, r *http.Request) (store.Project, *api.Fault) {
	header := r.Header.Get("Authorization")
	if header == "" {
		return store.Project{}, api.NewFault(http.StatusUnauthorized, api.CodeInvalidSignature,
			"the request carries no signature")
	}
	sig, err := sign.Parse(header)
	if err != nil {
		return store.Project{}, api.NewFault(http.StatusUnauthorized, api.CodeInvalidSignature, "%s", err.Error())
	}

	project, found := st.ProjectByID(sig.Credential)
	if !found {
		return store.Project{}, api.NewFault(http.StatusUnauthorized, api.CodeUnknownProject,
			"the platform does not know the project %q", sig.Credential)
	}

	// The clocks of the client and the platform are not the same clock.
	// Five minutes is the difference that is allowed.
	now := time.Now()
	skew := now.Sub(time.Unix(sig.Date, 0))
	if skew > sign.ClockSkew || skew < -sign.ClockSkew {
		return store.Project{}, api.NewFault(http.StatusUnauthorized, api.CodeExpiredSignature,
			"the request is dated %s, and the platform's clock says %s",
			time.Unix(sig.Date, 0).UTC().Format(time.RFC3339),
			now.UTC().Format(time.RFC3339))
	}

	body, err := requestBody(r)
	if err != nil {
		return store.Project{}, api.NewFault(http.StatusBadRequest, api.CodeBadRequest, "%s", err.Error())
	}

	public, err := base64.RawURLEncoding.DecodeString(project.PublicKey)
	if err != nil || len(public) != ed25519.PublicKeySize {
		return store.Project{}, api.NewFault(http.StatusUnauthorized, api.CodeInvalidSignature,
			"the platform has no usable key for this project")
	}
	if err := sign.Verify(ed25519.PublicKey(public), r.Method, signedPath(r), body, sig); err != nil {
		return store.Project{}, api.NewFault(http.StatusUnauthorized, api.CodeInvalidSignature,
			"the signature does not match the request")
	}

	if !nonces.claim(project.ID, sig.Nonce) {
		return store.Project{}, api.NewFault(http.StatusUnauthorized, api.CodeReplayedRequest,
			"this request has been made before")
	}

	return project, nil
}

// requestBody reads the body and puts it back.
//
// The signature is made over the body, so the platform has to read it —
// and the handler still needs it, so it is put back rather than consumed.
func requestBody(r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxBody {
		return nil, errBodyTooLarge
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	return raw, nil
}

// errBodyTooLarge says the body is bigger than the platform will read.
var errBodyTooLarge = &bodyError{"the request body is too large"}

type bodyError struct{ text string }

func (e *bodyError) Error() string { return e.text }

// signedPath is the path a signature is made over.
//
// It is the path as it goes on the wire, query and all — the same bytes
// the client signed.
func signedPath(r *http.Request) string {
	path := r.URL.EscapedPath()
	if r.URL.RawQuery != "" {
		path += "?" + r.URL.RawQuery
	}
	return path
}

// nonceSet remembers the nonces that have been used.
//
// A nonce only has to be different from the ones used recently: it is
// interesting exactly as long as the signature it belongs to could still
// be accepted. The set is in memory, because a nonce that outlives the
// process is of no use to anybody.
type nonceSet struct {
	mu   sync.Mutex
	seen map[string]time.Time
	now  func() time.Time
}

// newNonceSet returns an empty set.
func newNonceSet() *nonceSet {
	return &nonceSet{seen: map[string]time.Time{}, now: time.Now}
}

// claim says whether a nonce is new.
//
// It is false when the nonce has been seen before: the request is a copy
// of one that already happened.
func (n *nonceSet) claim(project, nonce string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()

	now := n.now()
	key := project + ":" + nonce
	if _, seen := n.seen[key]; seen {
		return false
	}
	n.seen[key] = now

	// The old ones are of no use any more: a signature that old is
	// refused anyway.
	for k, at := range n.seen {
		if now.Sub(at) > sign.ClockSkew {
			delete(n.seen, k)
		}
	}
	return true
}
