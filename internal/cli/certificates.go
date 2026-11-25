package cli

import (
	"context"
	"crypto/tls"
	"sync"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/pki"
)

// certificateSource is a client certificate that keeps itself fresh.
//
// The certificate is short-lived — minutes, not days — because it is a
// bearer credential: whoever holds it is the project. That is fine for a
// connection that is already up, since TLS looks at the certificate once,
// in the handshake. It is not fine for a command that opens new
// connections for hours, which is exactly what `tnt box port-forward` does.
//
// So the source hands out a TLS configuration, not a certificate, and
// replaces the certificate underneath when less than pki.RefreshAt is left.
// Every new connection after that uses the fresh one; the ones already up
// are not disturbed.
type certificateSource struct {
	client *api.Client
	// now is the clock. Tests advance it; everything else uses time.Now.
	now func() time.Time

	mu      sync.Mutex
	cfg     *tls.Config
	expires time.Time
}

// newCertificateSource returns a source that buys certificates with the
// given client's project.
func newCertificateSource(client *api.Client) *certificateSource {
	return &certificateSource{client: client, now: time.Now}
}

// TLSConfig returns a TLS configuration carrying a certificate that is good
// for a while yet.
//
// It is called once per new connection, so the refresh is invisible: the
// connection that crosses the threshold is the one that pays for the new
// certificate.
func (s *certificateSource) TLSConfig(ctx context.Context) (*tls.Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.cfg != nil && s.expires.Sub(s.now()) > pki.RefreshAt {
		return s.cfg, nil
	}

	issued, err := s.client.IssueCertificate(ctx)
	if err != nil {
		return nil, err
	}
	cfg, err := pki.ClientConfig(
		[]byte(issued.Certificate),
		[]byte(issued.PrivateKey),
		[]byte(issued.CA),
	)
	if err != nil {
		return nil, err
	}

	expires, err := time.Parse(time.RFC3339, issued.ExpiresAt)
	if err != nil {
		// The platform gave no usable expiry. Trust the certificate for
		// its whole life anyway — guessing short would only mean asking
		// for another one.
		expires = s.now().Add(pki.ClientLifetime)
	}

	s.cfg = cfg
	s.expires = expires
	return cfg, nil
}
