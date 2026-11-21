// Package pki issues the certificates the gateway and its clients use.
//
// The platform is the authority: it keeps one CA next to its state file and
// signs two kinds of certificate with it.
//
//   - A **client** certificate, issued to an account when it presents its
//     token. That is the exchange that replaces putting the token on the
//     wire: the token buys a certificate, and the certificate is what the
//     gateway sees.
//   - A **server** certificate, for the gateway itself, so a client can
//     verify it.
//
// Both sides verify the other with the same CA, which is what makes it
// mutual TLS: the client proves who it is to the gateway, and the gateway
// proves who it is to the client.
//
// The files live next to the state file, in `pki/`:
//
//	~/.config/tnt/pki/ca.crt    the authority's certificate (public)
//	~/.config/tnt/pki/ca.key    its private key (0600)
//
// This is a mock, so the gateway runs on the same machine as the platform
// and can share the directory. A real deployment keeps the CA key on the
// platform and hands the gateway only its own certificate and the CA
// certificate.
package pki

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"
)

// Lifetimes.
//
// The client certificate is the one that matters: it is a bearer
// credential, so it is short-lived compared with the CA. A real platform
// would issue minutes and refresh them; this one issues a working day,
// because a `tnt box port-forward` may sit open for a while and there is no
// refresh loop here.
const (
	// CALifetime is how long the authority's own certificate lasts.
	CALifetime = 10 * 365 * 24 * time.Hour
	// ClientLifetime is how long a client certificate lasts.
	ClientLifetime = 12 * time.Hour
	// ServerLifetime is how long the gateway's certificate lasts.
	ServerLifetime = 30 * 24 * time.Hour
)

// File names inside the PKI directory.
const (
	certFile = "ca.crt"
	keyFile  = "ca.key"
)

// DirForState returns the PKI directory that belongs to a state file.
//
// It sits next to the state file, so `--state` and `$TNT_CONFIG_DIR` move
// the platform's database and its authority together: two processes that
// serve the same state share the same CA.
func DirForState(statePath string) string {
	return filepath.Join(filepath.Dir(statePath), "pki")
}

// Authority is the certificate authority.
type Authority struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  []byte
}

// Issued is a certificate and its private key, PEM encoded.
type Issued struct {
	// Certificate is the PEM encoded certificate chain.
	Certificate []byte
	// PrivateKey is the PEM encoded private key.
	PrivateKey []byte
	// ExpiresAt is when the certificate stops being valid.
	ExpiresAt time.Time
}

// ClientConfig turns an issued certificate into a TLS configuration.
//
// The certificate is the client's identity: the peer asks for it during
// the handshake and checks it against the authority that signed it. The
// authority's own certificate comes with it, so the client can check the
// peer right back — mutual TLS, with both sides trusting one root.
//
// It is used by the tunnel and by the node channel alike: both are the
// same account talking to the same platform, and the certificate says who
// the account is either way.
func ClientConfig(certificatePEM, keyPEM, authorityPEM []byte) (*tls.Config, error) {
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

// Load returns the authority in dir, creating it on first use.
//
// Creating it is the bootstrap: the first process that needs a certificate
// makes the CA, and every process after that reads it. Half a CA — a
// certificate without its key, or the other way round — is an error rather
// than a reason to start over, because starting over would silently
// invalidate every certificate already handed out.
func Load(dir string) (*Authority, error) {
	certPath := filepath.Join(dir, certFile)
	keyPath := filepath.Join(dir, keyFile)

	certPEM, certErr := os.ReadFile(certPath)
	keyPEM, keyErr := os.ReadFile(keyPath)

	switch {
	case certErr == nil && keyErr == nil:
		return parse(certPEM, keyPEM)
	case certErr == nil || keyErr == nil:
		missing := keyPath
		if keyErr == nil {
			missing = certPath
		}
		return nil, fmt.Errorf("the authority in %s is incomplete — %s is missing", dir, missing)
	case !os.IsNotExist(certErr):
		return nil, fmt.Errorf("read the authority certificate: %w", certErr)
	case !os.IsNotExist(keyErr):
		return nil, fmt.Errorf("read the authority key: %w", keyErr)
	}

	return create(dir)
}

// PEM returns the authority's certificate in PEM form.
//
// This is what a client needs to verify the gateway: the same root, handed
// over with the certificate it just bought.
func (a *Authority) PEM() []byte {
	return a.pem
}

// Pool returns a pool holding the authority's certificate.
func (a *Authority) Pool() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(a.cert)
	return pool
}

// IssueClient issues a certificate that says who the account is.
//
// The account id is the common name, because that is what the gateway reads
// out of the certificate to decide which boxes the caller may reach.
func (a *Authority) IssueClient(accountID, login string, ttl time.Duration) (*Issued, error) {
	if accountID == "" {
		return nil, errors.New("the client certificate needs an account id")
	}
	return a.issue(&x509.Certificate{
		SerialNumber: serial(),
		Subject: pkix.Name{
			CommonName:   accountID,
			Organization: []string{login},
		},
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}, ttl)
}

// IssueServer issues a server certificate under the given common name.
//
// The names cover every box: a box is reached as `<box>.tnthub.app`, so one
// wildcard serves them all. The loopback names are there because the mock
// gateway and the node channel listen on 127.0.0.1.
func (a *Authority) IssueServer(commonName string, ttl time.Duration) (*Issued, error) {
	if commonName == "" {
		commonName = "tnt"
	}
	return a.issue(&x509.Certificate{
		SerialNumber: serial(),
		Subject:      pkix.Name{CommonName: commonName},
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"tnthub.app", "*.tnthub.app", "localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")},
	}, ttl)
}

// issue signs a template with the authority.
func (a *Authority) issue(tmpl *x509.Certificate, ttl time.Duration) (*Issued, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate key: %w", err)
	}

	now := time.Now()
	tmpl.NotBefore = now.Add(-time.Minute)
	tmpl.NotAfter = now.Add(ttl)
	tmpl.BasicConstraintsValid = true

	der, err := x509.CreateCertificate(rand.Reader, tmpl, a.cert, &key.PublicKey, a.key)
	if err != nil {
		return nil, fmt.Errorf("sign certificate: %w", err)
	}

	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("encode key: %w", err)
	}

	return &Issued{
		Certificate: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		PrivateKey:  pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}),
		ExpiresAt:   tmpl.NotAfter,
	}, nil
}

// create makes a new authority and writes it to dir.
func create(dir string) (*Authority, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate the authority key: %w", err)
	}

	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: serial(),
		Subject:      pkix.Name{CommonName: "tnt platform authority"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(CALifetime),
		KeyUsage: x509.KeyUsageDigitalSignature |
			x509.KeyUsageCertSign |
			x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("create the authority certificate: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("parse the authority certificate: %w", err)
	}

	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("encode the authority key: %w", err)
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create the pki directory: %w", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	if err := os.WriteFile(filepath.Join(dir, certFile), certPEM, 0o644); err != nil {
		return nil, fmt.Errorf("write the authority certificate: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, keyFile), keyPEM, 0o600); err != nil {
		return nil, fmt.Errorf("write the authority key: %w", err)
	}

	return &Authority{cert: cert, key: key, pem: certPEM}, nil
}

// parse reads an authority out of its PEM files.
func parse(certPEM, keyPEM []byte) (*Authority, error) {
	certBlock, _ := pem.Decode(certPEM)
	if certBlock == nil {
		return nil, errors.New("the authority certificate is not PEM")
	}
	cert, err := x509.ParseCertificate(certBlock.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse the authority certificate: %w", err)
	}

	keyBlock, _ := pem.Decode(keyPEM)
	if keyBlock == nil {
		return nil, errors.New("the authority key is not PEM")
	}
	key, err := x509.ParseECPrivateKey(keyBlock.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse the authority key: %w", err)
	}

	if !cert.IsCA {
		return nil, fmt.Errorf("the certificate in %s is not a CA", certFile)
	}
	return &Authority{cert: cert, key: key, pem: certPEM}, nil
}

// serial returns a fresh serial number.
func serial() *big.Int {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	n, err := rand.Int(rand.Reader, limit)
	if err != nil {
		// A random serial is a convenience, not a security boundary; the
		// clock is different enough for the certificates this mock issues.
		return big.NewInt(time.Now().UnixNano())
	}
	return n
}
