package gateway

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
)

// Credential turns the certificate the platform issued into a TLS
// configuration for the tunnel.
//
// The certificate is the client's identity: the gateway asks for it during
// the handshake and checks it against the authority that signed it. The
// authority's own certificate comes with it, so the client can check the
// gateway right back — mutual TLS, with both sides trusting one root.
//
// The caller still sets ServerName: that is per box, because the box is
// what the gateway routes on.
func Credential(certificatePEM, keyPEM, authorityPEM []byte) (*tls.Config, error) {
	cert, err := tls.X509KeyPair(certificatePEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("load the client certificate: %w", err)
	}

	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(authorityPEM) {
		return nil, errors.New("the authority certificate is not PEM")
	}

	return &tls.Config{
		Certificates: []tls.Certificate{cert},
		RootCAs:      roots,
		MinVersion:   tls.VersionTLS12,
	}, nil
}
