// Package pki issues the certificates the gateway and its clients use.
//
// The platform is the authority: it keeps one CA next to its state file and
// signs two kinds of certificate with it.
//
//   - A **client** certificate, issued to an account when it presents its
//     project. That is the exchange that replaces putting a credential on
//     the wire: the project buys a certificate, and the certificate is what the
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
// credential, so it is short-lived compared with the CA. Fifteen minutes is
// short enough that a leaked certificate is not worth much, and long enough
// that a tunnel opened just before a refresh is not cut off by it.
//
// Expiry does not interrupt a connection that is already up — TLS checks
// the certificate once, in the handshake — so short lifetimes and
// long-running tunnels coexist. What does have to refresh is every *new*
// connection, which is why the machine and the client fetch a certificate
// again once a third of its life is left.
const (
	// CALifetime is how long the authority's own certificate lasts.
	CALifetime = 10 * 365 * 24 * time.Hour
	// ClientLifetime is how long a client certificate lasts.
	ClientLifetime = 15 * time.Minute
	// ServerLifetime is how long the gateway's certificate lasts.
	ServerLifetime = 30 * 24 * time.Hour
)

// RefreshAt is how much of a certificate's life must be left before it is
// replaced. A certificate is fetched again when less than this remains, so
// a connection opened at any moment uses one that outlives the handshake
// comfortably.
const RefreshAt = ClientLifetime / 3

// File names inside the PKI directory.
const (
	certFile = "ca.crt"
	keyFile  = "ca.key"
	// lockFile claims the directory while an authority is being created.
	lockFile = "ca.lock"
)

// How long a process waits for the authority to settle.
//
// The authority is created once, and more than one process may want it at
// the same moment: the platform server issues the client certificates, the
// gateway serves its own, and both read the same directory. So the first
// one in creates it and the others wait for it to appear.
const (
	// createAttempts is how many times a process looks before it gives up.
	createAttempts = 250
	// createWait is how long a process waits between two looks.
	createWait = 20 * time.Millisecond
	// settleAttempts is how many times a process waits for the other half
	// of an authority that is being written right now.
	settleAttempts = 50
	// staleLock is how long a claim on the directory may live before it
	// is treated as abandoned.
	staleLock = 30 * time.Second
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
	// Serial is the certificate's serial number, in hex. It is what the
	// platform records at issuance and what a gateway looks up when it
	// asks whether a certificate has been revoked.
	Serial string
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
// It is what the publisher uses, on every connection it opens to the
// gateway: the certificate says which account the machine is acting for.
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
// certificate without its key, or the other way round — is not a reason to
// start over, because starting over would silently invalidate every
// certificate already handed out. It is a reason to wait: the other half is
// probably being written right now.
func Load(dir string) (*Authority, error) {
	half := 0
	for attempt := 0; attempt < createAttempts; attempt++ {
		certPEM, keyPEM, err := readPair(dir)
		switch {
		case err == nil:
			return parse(certPEM, keyPEM)
		case errors.Is(err, errIncomplete):
			// Somebody is halfway through writing it. Wait for them —
			// but not forever: a half authority that stays half is broken.
			half++
			if half > settleAttempts {
				return nil, incompleteAuthority(dir)
			}
			time.Sleep(createWait)
			continue
		case !errors.Is(err, os.ErrNotExist):
			return nil, err
		}

		// Nothing there yet. Try to create it — but only one process may.
		authority, err := create(dir)
		if err != nil {
			return nil, err
		}
		if authority != nil {
			return authority, nil
		}
		// Somebody else holds the claim: wait for them to finish.
		time.Sleep(createWait)
	}

	return nil, fmt.Errorf("the authority in %s did not settle", dir)
}

// incompleteAuthority says which half of the authority is missing.
func incompleteAuthority(dir string) error {
	certPath := filepath.Join(dir, certFile)
	keyPath := filepath.Join(dir, keyFile)
	if _, err := os.Stat(certPath); err == nil {
		return fmt.Errorf("the authority in %s is incomplete — %s is missing", dir, keyPath)
	}
	if _, err := os.Stat(keyPath); err == nil {
		return fmt.Errorf("the authority in %s is incomplete — %s is missing", dir, certPath)
	}
	return fmt.Errorf("the authority in %s is incomplete", dir)
}

// errIncomplete means the directory holds half an authority: one of the
// two files is there and the other is not.
var errIncomplete = errors.New("the authority is incomplete")

// readPair reads the certificate and the key out of dir.
//
// A missing file is os.ErrNotExist, so the caller can tell "nobody has
// created it yet" from "it is broken".
func readPair(dir string) ([]byte, []byte, error) {
	certPEM, certErr := os.ReadFile(filepath.Join(dir, certFile))
	keyPEM, keyErr := os.ReadFile(filepath.Join(dir, keyFile))

	switch {
	case certErr == nil && keyErr == nil:
		return certPEM, keyPEM, nil
	case certErr == nil || keyErr == nil:
		return nil, nil, errIncomplete
	case !os.IsNotExist(certErr):
		return nil, nil, fmt.Errorf("read the authority certificate: %w", certErr)
	case !os.IsNotExist(keyErr):
		return nil, nil, fmt.Errorf("read the authority key: %w", keyErr)
	}
	return nil, nil, os.ErrNotExist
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
// gateway listens on 127.0.0.1.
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
		Serial:      tmpl.SerialNumber.Text(16),
		ExpiresAt:   tmpl.NotAfter,
	}, nil
}

// create makes a new authority and writes it to dir.
//
// Creating it is a race, and a lost race is a broken system: the platform
// hands the client one authority while the gateway serves a certificate
// signed by the other, and the client stops trusting the gateway. So the
// directory is claimed with a lock file — the first process in creates the
// authority, the others wait for it and read it. Nobody writes over
// anybody.
//
// A nil authority without an error means the claim was taken: the caller
// looks again.
func create(dir string) (*Authority, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create the pki directory: %w", err)
	}

	lockPath := filepath.Join(dir, lockFile)
	lock, err := os.OpenFile(lockPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if !os.IsExist(err) {
			return nil, fmt.Errorf("claim the authority directory: %w", err)
		}
		// Somebody holds the claim. If they died holding it, the lock
		// file is old — take it over, or nobody would ever get an
		// authority again.
		if info, statErr := os.Stat(lockPath); statErr == nil && time.Since(info.ModTime()) > staleLock {
			os.Remove(lockPath)
		}
		return nil, nil
	}
	lock.Close()
	defer os.Remove(lockPath)

	// The claim is ours. Somebody may have finished while we were taking
	// it, so look before making a new one.
	if certPEM, keyPEM, err := readPair(dir); err == nil {
		return parse(certPEM, keyPEM)
	}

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

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	// The files are written to a temporary name and moved into place, so
	// a reader never sees a half-written certificate.
	if err := writeAtomic(filepath.Join(dir, certFile), certPEM, 0o644); err != nil {
		return nil, err
	}
	if err := writeAtomic(filepath.Join(dir, keyFile), keyPEM, 0o600); err != nil {
		return nil, err
	}

	return &Authority{cert: cert, key: key, pem: certPEM}, nil
}

// writeAtomic writes a file through a temporary name and a rename.
//
// The rename is atomic, so a reader sees either the old file or the whole
// new one — never half of it.
func writeAtomic(path string, data []byte, perm os.FileMode) error {
	tmp := fmt.Sprintf("%s.tmp%d", path, os.Getpid())
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	return nil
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
