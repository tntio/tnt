// Package api is the HTTP client for the TNTHub platform API.
//
// The platform API lives on the API host:
//
//	https://api.tnthub.com/api/v1
//
// ⚠️ The endpoint paths below are provisional — the platform API has not
// been finalised. They are collected here so there is exactly one place to
// change when it lands.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"gitea.com/tnthub/tnt/internal/sign"
)

// DefaultEndpoint is the platform API base URL.
const DefaultEndpoint = "https://api.tnthub.com/api/v1"

// Provisional endpoint paths.
const (
	// pathProjects is where the projects live. A project is a key pair:
	// the client sends the public key once, and signs everything after
	// that.
	pathProjects = "/projects"
	// pathCurrentProject is the project behind the signature.
	pathCurrentProject = "/projects/current"
	// pathProjectKey replaces a project's key.
	pathProjectKey = "/projects/%s/key"
	// pathIssueCertificate is where a project is traded for a client
	// certificate — the ticket into the gateway.
	pathIssueCertificate = "/projects/%s/certificates"

	// The boxes are addressed by id.
	//
	// A person may type a name, but the client works out which box they
	// meant and sends the id: the id is the one thing that cannot be
	// ambiguous.
	pathCreateBox      = "/boxes"
	pathListBoxes      = "/boxes"
	pathDeleteBox      = "/boxes/%s"
	pathBoxPublishes   = "/boxes/%s/publishes"
	pathBoxPublish     = "/boxes/%s/publishes/%s"
	pathBoxEvents      = "/boxes/%s/events"
	pathBoxConnections = "/boxes/%s/connections"
	pathBoxStart       = "/boxes/%s/start"
	pathBoxStop        = "/boxes/%s/stop"

	// The blocks are addressed by id as well.
	pathListBlocks     = "/blocks"
	pathCreateBlock    = "/blocks"
	pathBlock          = "/blocks/%s"
	pathBlockResize    = "/blocks/%s/resize"
	pathBlockFork      = "/blocks/%s/fork"
	pathBlockClaim     = "/blocks/%s/claim"
	pathBlockHeartbeat = "/blocks/%s/heartbeat"
	pathBlockOpen      = "/blocks/%s/open"
	pathBlockStage     = "/blocks/%s/stage"
	pathBlockCommit    = "/blocks/%s/commit"
	pathBlockRelease   = "/blocks/%s/release"
	pathBlockFail      = "/blocks/%s/fail"
	pathBlockInspect   = "/blocks/%s/inspect"
	pathBlockSnapshot  = "/blocks/%s/snapshot"
	pathBlockRecover   = "/blocks/%s/recover"
	pathBlockReaders   = "/blocks/%s/readers"
	pathBlockReader    = "/blocks/%s/readers/%s"
	pathBlockParts     = "/blocks/%s/parts"
	pathBlockComplete  = "/blocks/%s/complete"
	pathBlockAbort     = "/blocks/%s/abort-upload"

	pathListFleets   = "/fleets"
	pathCreateFleet  = "/fleets"
	pathFleet        = "/fleets/%s"
	pathFleetMembers = "/fleets/%s/members"
	pathFleetMember  = "/fleets/%s/members/%s"
	pathFleetNodes   = "/fleets/%s/nodes"
	pathFleetNode    = "/fleets/%s/nodes/%s"
)

// Client calls the platform API.
//
// The client signs every request with the project's key. There is no
// bearer token to lose: the private key never leaves the machine, and the
// platform only ever sees a signature.
type Client struct {
	// Endpoint is the API base URL.
	Endpoint string
	// Project is the id of the project the client speaks for. Empty
	// means the client does not sign — which is only right for the one
	// request that creates a project.
	Project string
	// Key signs the requests. nil means the client does not sign.
	Key *sign.Keypair
	// HTTP is the underlying client. nil means a client with a timeout.
	HTTP *http.Client
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

// APIError is the error envelope returned by the platform.
type APIError struct {
	Status    int
	Code      string
	Message   string
	RequestID string
}

func (e *APIError) Error() string {
	switch {
	case e.Code != "" && e.Message != "":
		return fmt.Sprintf("%s: %s", e.Code, e.Message)
	case e.Code != "":
		return e.Code
	case e.Message != "":
		return e.Message
	default:
		return fmt.Sprintf("platform API returned %d", e.Status)
	}
}

// ErrorCode returns the machine-readable code of an API error.
//
// It is empty when the error did not come from the platform: a script
// that branches on the code has to know when there is none.
func ErrorCode(err error) string {
	var e *APIError
	if !asError(err, &e) {
		return ""
	}
	return e.Code
}

// IsAuthError reports whether the error is an authentication failure.
func IsAuthError(err error) bool {
	var e *APIError
	if !asError(err, &e) {
		return false
	}
	return e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden
}

func asError(err error, target **APIError) bool {
	for err != nil {
		if e, ok := err.(*APIError); ok {
			*target = e
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

type errorEnvelope struct {
	Error struct {
		Code      string `json:"code"`
		Message   string `json:"message"`
		RequestID string `json:"request_id"`
	} `json:"error"`
}

// do performs a request and decodes the JSON response into out.
func (c *Client) do(ctx context.Context, method, path string, body []byte, out any) error {
	url := strings.TrimRight(c.Endpoint, "/") + "/" + strings.TrimLeft(path, "/")

	var rdr io.Reader
	if len(body) > 0 {
		rdr = bytes.NewReader(body)
	}

	req, err := http.NewRequestWithContext(ctx, method, url, rdr)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	// The request is signed over the bytes that go on the wire: the
	// path as it is written, the body as it was sent. The platform
	// builds the same string and checks the signature against the
	// project's public key.
	if c.Key != nil && c.Project != "" {
		sig, err := sign.Sign(*c.Key, c.Project, method, signedPath(req.URL), body)
		if err != nil {
			return fmt.Errorf("sign the request: %w", err)
		}
		req.Header.Set("Authorization", sig.Header())
	}

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return fmt.Errorf("request platform API: %w", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}

	if resp.StatusCode >= 400 {
		return parseAPIError(resp.StatusCode, raw)
	}

	if out == nil || len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}

// signedPath is the path a signature is made over.
//
// It is the path as it goes on the wire, query and all — the same bytes
// the platform reads off the request line.
func signedPath(u *url.URL) string {
	path := u.EscapedPath()
	if u.RawQuery != "" {
		path += "?" + u.RawQuery
	}
	return path
}

func parseAPIError(status int, raw []byte) *APIError {
	e := &APIError{Status: status}

	var env errorEnvelope
	if err := json.Unmarshal(raw, &env); err == nil && env.Error.Code != "" {
		e.Code = env.Error.Code
		e.Message = env.Error.Message
		e.RequestID = env.Error.RequestID
		return e
	}

	// Not an error envelope. It may still be a useful short message, but a
	// proxy's HTML error page is not — dumping it into the CLI output
	// buries the actual problem.
	txt := strings.TrimSpace(string(raw))
	if txt != "" && !strings.HasPrefix(txt, "<") && len(txt) <= 200 {
		e.Message = txt
	}
	return e
}

// Project identifies the project a request speaks for.
type Project struct {
	// ID is the project's identity.
	ID string `json:"id"`
	// Name is what the project is called.
	Name string `json:"name"`
	// PublicKey is the project's public key, in base64url.
	PublicKey string `json:"public_key,omitempty"`
	// System reports whether the project is the platform's own — tnt
	// itself. It is the project that may run the fleet commands.
	System bool `json:"system"`
}

// CurrentProject resolves the project behind the signature.
func (c *Client) CurrentProject(ctx context.Context) (*Project, error) {
	var p Project
	if err := c.do(ctx, http.MethodGet, pathCurrentProject, nil, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// ProjectRequest is what the client sends when it creates a project.
//
// The public key is the whole credential. The id is not sent: the
// platform derives it from the key, so nobody may claim an id that
// belongs to another key.
type ProjectRequest struct {
	Name      string `json:"name"`
	PublicKey string `json:"public_key"`
}

// CreateProject registers a project.
//
// This request is not signed: the project does not exist yet. It is the
// one request in the protocol that says "here is a key, give it an id".
func (c *Client) CreateProject(ctx context.Context, name, publicKey string) (*Project, error) {
	body, err := json.Marshal(ProjectRequest{Name: name, PublicKey: publicKey})
	if err != nil {
		return nil, fmt.Errorf("encode the project: %w", err)
	}
	var p Project
	if err := c.do(ctx, http.MethodPost, pathProjects, body, &p); err != nil {
		return nil, err
	}
	if p.ID == "" {
		return nil, fmt.Errorf("the platform returned a project without an id")
	}
	return &p, nil
}

// RotateProjectKey replaces the project's key.
//
// The id stays; the old key stops working. The request is signed with the
// old key, so only its holder may replace it.
func (c *Client) RotateProjectKey(ctx context.Context, projectID, publicKey string) (*Project, error) {
	body, err := json.Marshal(ProjectRequest{PublicKey: publicKey})
	if err != nil {
		return nil, fmt.Errorf("encode the key: %w", err)
	}
	var p Project
	if err := c.do(ctx, http.MethodPost, fmt.Sprintf(pathProjectKey, projectID), body, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// DeleteProject removes the project.
//
// It is refused while the project still holds boxes: they would lose
// their owner.
func (c *Client) DeleteProject(ctx context.Context, projectID string) error {
	return c.do(ctx, http.MethodDelete, fmt.Sprintf("/projects/%s", projectID), nil, nil)
}

// Certificate is a client certificate the platform issued.
//
// It is the trade the gateway protocol rests on: the project buys this,
// and this is what the gateway sees. The private key itself never goes to
// the gateway.
type Certificate struct {
	// Certificate is the PEM encoded certificate chain.
	Certificate string `json:"certificate"`
	// PrivateKey is the PEM encoded private key that goes with it.
	PrivateKey string `json:"private_key"`
	// CA is the PEM encoded authority that signed it — the same authority
	// the gateway presents its own certificate under.
	CA string `json:"ca"`
	// Serial is the certificate's serial number in hex. The platform
	// records it, and the gateway checks it, which is how a revoked
	// certificate stops working before it expires.
	Serial string `json:"serial"`
	// ExpiresAt is when the certificate stops being valid.
	ExpiresAt string `json:"expires_at"`
}

// IssueCertificate trades the project for a client certificate.
//
// The platform is the only one that can do this: it knows the project, and it
// holds the authority the gateway trusts.
func (c *Client) IssueCertificate(ctx context.Context) (*Certificate, error) {
	var cert Certificate
	if err := c.do(ctx, http.MethodPost, fmt.Sprintf(pathIssueCertificate, c.Project), nil, &cert); err != nil {
		return nil, err
	}
	if cert.Certificate == "" || cert.PrivateKey == "" || cert.CA == "" {
		return nil, fmt.Errorf("the platform returned an incomplete certificate")
	}
	return &cert, nil
}

// RevokeCertificates revokes every certificate the account still holds.
//
// It is what forgetting a project does: the key is given up, and so are
// the certificates it bought. A revoked certificate is refused at the next
// handshake, so this reaches the gateway even though the gateway never sees
// the key.
func (c *Client) RevokeCertificates(ctx context.Context) (int, error) {
	var out struct {
		Revoked int `json:"revoked"`
	}
	if err := c.do(ctx, http.MethodDelete, fmt.Sprintf(pathIssueCertificate, c.Project), nil, &out); err != nil {
		return 0, err
	}
	return out.Revoked, nil
}

// The boxes live in box.go.
