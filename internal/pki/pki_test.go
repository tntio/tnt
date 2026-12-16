package pki

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestLoad_TheSameAuthority(t *testing.T) {
	dir := t.TempDir()

	first, err := Load(dir)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	second, err := Load(dir)
	if err != nil {
		t.Fatalf("the second Load failed: %v", err)
	}

	// The same directory is the same authority: a certificate issued by
	// one has to work for the other, or the platform and the gateway would
	// disagree about who is who.
	if !bytes.Equal(first.PEM(), second.PEM()) {
		t.Error("two loads of the same directory returned different authorities")
	}

	// The key is private; the certificate is not.
	certInfo, err := os.Stat(filepath.Join(dir, certFile))
	if err != nil {
		t.Fatalf("stat the certificate: %v", err)
	}
	if perm := certInfo.Mode().Perm(); perm != 0o644 {
		t.Errorf("certificate mode = %04o, want 0644", perm)
	}
	keyInfo, err := os.Stat(filepath.Join(dir, keyFile))
	if err != nil {
		t.Fatalf("stat the key: %v", err)
	}
	if perm := keyInfo.Mode().Perm(); perm != 0o600 {
		t.Errorf("key mode = %04o, want 0600", perm)
	}
}

func TestLoad_HalfAnAuthorityIsAnError(t *testing.T) {
	dir := t.TempDir()
	if _, err := Load(dir); err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	// A certificate without its key cannot sign anything. Starting over
	// would silently invalidate every certificate already handed out, so
	// it is an error.
	if err := os.Remove(filepath.Join(dir, keyFile)); err != nil {
		t.Fatalf("remove the key: %v", err)
	}
	if _, err := Load(dir); err == nil {
		t.Fatal("half an authority should have been an error")
	}
}

// TestLoad_OnlyOneAuthorityAtATime is the race that breaks the gateway.
//
// The platform server and the gateway share one directory, and both may
// want an authority at the same moment. Two authorities would not trust
// each other: the client would be handed one and the gateway would serve
// a certificate signed by the other.
func TestLoad_OnlyOneAuthorityAtATime(t *testing.T) {
	dir := t.TempDir()

	const workers = 8
	var wg sync.WaitGroup
	results := make([]*Authority, workers)
	errs := make([]error, workers)

	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i], errs[i] = Load(dir)
		}(i)
	}
	close(start)
	wg.Wait()

	for i := range results {
		if errs[i] != nil {
			t.Fatalf("worker %d failed: %v", i, errs[i])
		}
	}

	for i := 1; i < workers; i++ {
		if !bytes.Equal(results[0].PEM(), results[i].PEM()) {
			t.Fatalf("worker %d got a different authority than worker 0", i)
		}
	}

	// And the files on disk are the ones everybody agreed on.
	onDisk, err := os.ReadFile(filepath.Join(dir, certFile))
	if err != nil {
		t.Fatalf("read the certificate: %v", err)
	}
	if !bytes.Equal(results[0].PEM(), onDisk) {
		t.Error("the authority in memory is not the one on disk")
	}
}

func TestIssueClient_TheAuthorityVerifiesIt(t *testing.T) {
	authority, err := Load(t.TempDir())
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	issued, err := authority.IssueClient("u_1234", time.Hour)
	if err != nil {
		t.Fatalf("IssueClient failed: %v", err)
	}

	cert, err := tls.X509KeyPair(issued.Certificate, issued.PrivateKey)
	if err != nil {
		t.Fatalf("the issued key pair does not load: %v", err)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatalf("parse the certificate: %v", err)
	}

	if leaf.Subject.CommonName != "u_1234" {
		t.Errorf("CommonName = %q, want the account id", leaf.Subject.CommonName)
	}

	// The gateway verifies client certificates with the CA and the
	// client-auth usage; that is the check that has to pass.
	if _, err := leaf.Verify(x509.VerifyOptions{
		Roots:     authority.Pool(),
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err != nil {
		t.Fatalf("the client certificate does not verify: %v", err)
	}

	// And it must not pass as a server certificate.
	if _, err := leaf.Verify(x509.VerifyOptions{
		Roots:     authority.Pool(),
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}); err == nil {
		t.Error("a client certificate should not verify as a server certificate")
	}
}

func TestIssueServer_CoversEveryBox(t *testing.T) {
	authority, err := Load(t.TempDir())
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	issued, err := authority.IssueServer("tnt gateway", time.Hour)
	if err != nil {
		t.Fatalf("IssueServer failed: %v", err)
	}
	cert, err := tls.X509KeyPair(issued.Certificate, issued.PrivateKey)
	if err != nil {
		t.Fatalf("the issued key pair does not load: %v", err)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatalf("parse the certificate: %v", err)
	}

	// A box is reached as <box>.tnthub.app, so every box name has to be
	// covered by one certificate.
	for _, name := range []string{"web.tnthub.app", "api-2.tnthub.app", "tnthub.app"} {
		if err := leaf.VerifyHostname(name); err != nil {
			t.Errorf("the gateway certificate does not cover %q: %v", name, err)
		}
	}
	if err := leaf.VerifyHostname("example.com"); err == nil {
		t.Error("the gateway certificate should not cover example.com")
	}
}

func TestDefaultDir_LivesInTheConfigDirectory(t *testing.T) {
	t.Setenv("TNT_CONFIG_DIR", "/tmp/tnt-test-config")
	got := DefaultDir()
	want := "/tmp/tnt-test-config/pki"
	if got != want {
		t.Errorf("DefaultDir = %q, want %q", got, want)
	}
}

func TestIssueClient_TheSerialAndTheValidity(t *testing.T) {
	authority, err := Load(t.TempDir())
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	before := time.Now()
	issued, err := authority.IssueClient("u_1234", ClientLifetime)
	if err != nil {
		t.Fatalf("IssueClient failed: %v", err)
	}

	// The serial is the handle revocation uses, so it has to be the serial
	// that is actually in the certificate.
	cert, err := tls.X509KeyPair(issued.Certificate, issued.PrivateKey)
	if err != nil {
		t.Fatalf("the issued key pair does not load: %v", err)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatalf("parse the certificate: %v", err)
	}
	if got := leaf.SerialNumber.Text(16); got != issued.Serial {
		t.Errorf("Issued.Serial = %q, the certificate says %q", issued.Serial, got)
	}
	if issued.Serial == "" {
		t.Error("the issued certificate has no serial")
	}

	// Short-lived: minutes, so a leaked certificate is not good for long.
	if life := issued.ExpiresAt.Sub(before); life > ClientLifetime+time.Minute {
		t.Errorf("the certificate lives %s, want at most %s", life, ClientLifetime)
	}
	if ClientLifetime > time.Hour {
		t.Errorf("ClientLifetime = %s, want minutes, not hours", ClientLifetime)
	}
}
