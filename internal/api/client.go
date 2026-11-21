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
	pathBoxEvents        = "/boxes/%s/events"
	pathBoxConnections   = "/boxes/%s/connections"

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

// The boxes live in box.go.
