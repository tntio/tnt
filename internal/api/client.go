// Package api is the HTTP client for the TNTHub platform API.
//
// The platform API lives on the same domain as the site:
//
//	https://tnthub.com/api/v1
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
)

// DefaultEndpoint is the platform API base URL.
const DefaultEndpoint = "https://tnthub.com/api/v1"

// Provisional endpoint paths.
const (
	pathWhoami      = "/auth/whoami"
	pathCreateToken = "/auth/tokens"
	// pathIssueCertificate is where a token is traded for a client
	// certificate — the ticket into the gateway.
	pathIssueCertificate = "/auth/certificates"
	pathCreateBox        = "/boxes"
	pathListBoxes        = "/boxes"
	pathDeleteBox        = "/boxes/%s"
	pathBoxPublishes     = "/boxes/%s/publishes"
	pathBoxPublish       = "/boxes/%s/publishes/%s"

	pathListFleets   = "/fleets"
	pathCreateFleet  = "/fleets"
	pathFleet        = "/fleets/%s"
	pathFleetMembers = "/fleets/%s/members"
	pathFleetMember  = "/fleets/%s/members/%s"
	pathFleetNodes   = "/fleets/%s/nodes"
	pathFleetNode    = "/fleets/%s/nodes/%s"
)

// Client calls the platform API.
type Client struct {
	// Endpoint is the API base URL.
	Endpoint string
	// Token authenticates the user. Empty means unauthenticated.
	Token string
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
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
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

// User identifies the account a token belongs to.
type User struct {
	ID    string `json:"id"`
	Login string `json:"login"`
	Email string `json:"email"`
	// Admin reports whether the account may run the administrative
	// commands — the fleet ones, today.
	Admin bool `json:"admin"`
}

// Whoami resolves the user behind the current token.
func (c *Client) Whoami(ctx context.Context) (*User, error) {
	var u User
	if err := c.do(ctx, http.MethodGet, pathWhoami, nil, &u); err != nil {
		return nil, err
	}
	return &u, nil
}

// Token is a newly issued API token.
type Token struct {
	Token string `json:"token"`
	User  User   `json:"user"`
}

// CreateToken issues a new token.
//
// This is what `tnt auth login` does when the user does not pass one
// themselves. The token becomes the user's identity.
func (c *Client) CreateToken(ctx context.Context) (*Token, error) {
	var t Token
	if err := c.do(ctx, http.MethodPost, pathCreateToken, nil, &t); err != nil {
		return nil, err
	}
	if t.Token == "" {
		return nil, fmt.Errorf("platform API returned an empty token")
	}
	return &t, nil
}

// Certificate is a client certificate the platform issued.
//
// It is the trade the gateway protocol rests on: the token buys this, and
// this is what the gateway sees. The token itself never goes to the
// gateway.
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

// IssueCertificate trades the current token for a client certificate.
//
// The platform is the only one that can do this: it knows the token, and it
// holds the authority the gateway trusts.
func (c *Client) IssueCertificate(ctx context.Context) (*Certificate, error) {
	var cert Certificate
	if err := c.do(ctx, http.MethodPost, pathIssueCertificate, nil, &cert); err != nil {
		return nil, err
	}
	if cert.Certificate == "" || cert.PrivateKey == "" || cert.CA == "" {
		return nil, fmt.Errorf("the platform returned an incomplete certificate")
	}
	return &cert, nil
}

// RevokeCertificates revokes every certificate the account still holds.
//
// It is what logging out does: the token is given up, and so are the
// certificates it bought. A revoked certificate is refused at the next
// handshake, so this reaches the gateway even though the gateway never sees
// the token.
func (c *Client) RevokeCertificates(ctx context.Context) (int, error) {
	var out struct {
		Revoked int `json:"revoked"`
	}
	if err := c.do(ctx, http.MethodDelete, pathIssueCertificate, nil, &out); err != nil {
		return 0, err
	}
	return out.Revoked, nil
}

// Box is a sandbox.
//
// Every box lives in exactly one fleet. The platform refuses to create a
// box when the caller may use no fleet, so Fleet is never empty.
type Box struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	State string `json:"state"`
	// Fleet is the name of the fleet the box was placed in. The platform
	// tells it to administrators only.
	Fleet string `json:"fleet,omitempty"`
	// Node is the id of the machine the box runs on.
	Node string `json:"node,omitempty"`
	// NodeHost is the machine's name, which is what a person reads.
	NodeHost string `json:"node_host,omitempty"`
}

// ListBoxes returns the boxes that belong to the current account.
//
// The platform might answer with a bare array or with an envelope; both are
// accepted, because the shape is provisional anyway and a strict reading
// would only make the client brittle.
func (c *Client) ListBoxes(ctx context.Context) ([]Box, error) {
	var raw json.RawMessage
	if err := c.do(ctx, http.MethodGet, pathListBoxes, nil, &raw); err != nil {
		return nil, err
	}

	boxes, err := decodeBoxes(raw)
	if err != nil {
		return nil, err
	}
	return boxes, nil
}

// decodeBoxes reads a list of boxes out of a platform response.
func decodeBoxes(raw json.RawMessage) ([]Box, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return []Box{}, nil
	}

	// A bare array: [{"id":…},…]
	if strings.HasPrefix(trimmed, "[") {
		var boxes []Box
		if err := json.Unmarshal(raw, &boxes); err != nil {
			return nil, fmt.Errorf("decode box list: %w", err)
		}
		if boxes == nil {
			return []Box{}, nil
		}
		return boxes, nil
	}

	// An envelope: {"boxes":[…]} or {"items":[…]}
	var env struct {
		Boxes []Box `json:"boxes"`
		Items []Box `json:"items"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("decode box list: %w", err)
	}
	switch {
	case env.Boxes != nil:
		return env.Boxes, nil
	case env.Items != nil:
		return env.Items, nil
	}
	return []Box{}, nil
}

// CreateBox creates a sandbox.
//
// The request names the box and nothing else: the platform picks the
// fleet, so the client never says which one.
func (c *Client) CreateBox(ctx context.Context, name string) (*Box, error) {
	body, err := json.Marshal(map[string]string{"name": name})
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}

	var b Box
	if err := c.do(ctx, http.MethodPost, pathCreateBox, body, &b); err != nil {
		return nil, err
	}
	return &b, nil
}

// DeleteBox deletes a sandbox.
//
// The owner may always delete their own box. Everybody else needs access
// to the fleet the box lives in.
func (c *Client) DeleteBox(ctx context.Context, name string) error {
	return c.do(ctx, http.MethodDelete, fmt.Sprintf(pathDeleteBox, url.PathEscape(name)), nil, nil)
}
