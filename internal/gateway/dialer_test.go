package gateway

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"
)

// testCert returns a self-signed certificate for *.tnthub.app, plus a pool
// that trusts it.
//
// The pool matters: the client verifies the chain for real, so the test
// exercises the same path production does.
func testCert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}

	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:              []string{"*.tnthub.app", "tnthub.app"},
		IsCA:                  true,
		BasicConstraintsValid: true,
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}

	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse certificate: %v", err)
	}

	pool := x509.NewCertPool()
	pool.AddCert(leaf)

	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, pool
}

// startTLSServer starts a TLS server that records the SNI it was given and
// then writes a fixed greeting.
func startTLSServer(t *testing.T, cert tls.Certificate) (addr string, sniCh <-chan string) {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })

	ch := make(chan string, 1)

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				tlsConn := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{cert}})
				if err := tlsConn.Handshake(); err != nil {
					return
				}
				select {
				case ch <- tlsConn.ConnectionState().ServerName:
				default:
				}
				tlsConn.Write([]byte("hello from the gateway\n"))
			}(conn)
		}
	}()

	return ln.Addr().String(), ch
}

func TestDial_SNI带box名字(t *testing.T) {
	cert, pool := testCert(t)
	addr, sniCh := startTLSServer(t, cert)

	d := &Dialer{
		Addr: addr,
		TLSConfig: &tls.Config{
			RootCAs: pool,
		},
	}

	conn, err := d.Dial(context.Background(), "mybox")
	if err != nil {
		t.Fatalf("Dial failed: %v", err)
	}
	defer conn.Close()

	select {
	case sni := <-sniCh:
		if sni != "mybox.tnthub.app" {
			t.Errorf("SNI = %q, want %q", sni, "mybox.tnthub.app")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the server never reported an SNI")
	}
}

func TestDial_不同的box用不同的SNI(t *testing.T) {
	cert, pool := testCert(t)
	addr, sniCh := startTLSServer(t, cert)

	d := &Dialer{Addr: addr, TLSConfig: &tls.Config{RootCAs: pool}}

	for _, box := range []string{"alpha", "beta"} {
		conn, err := d.Dial(context.Background(), box)
		if err != nil {
			t.Fatalf("Dial(%s) failed: %v", box, err)
		}
		conn.Close()

		select {
		case sni := <-sniCh:
			want := box + ".tnthub.app"
			if sni != want {
				t.Errorf("SNI = %q, want %q", sni, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("the server never reported an SNI for %s", box)
		}
	}
}

func TestDial_非法box名不发起连接(t *testing.T) {
	d := &Dialer{
		Addr: "127.0.0.1:1", // nothing is listening here
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return nil, errors.New("should not be called")
		},
	}

	for _, name := range []string{"", "MyBox", "my_box", "-box", "box-", "a.b"} {
		if _, err := d.Dial(context.Background(), name); err == nil {
			t.Errorf("Dial(%q) should have failed", name)
		}
	}
}

func TestPublishHost(t *testing.T) {
	if got := PublishHost("pub-1a2b3c"); got != "pub-1a2b3c.tnthub.app" {
		t.Errorf("PublishHost = %q, want %q", got, "pub-1a2b3c.tnthub.app")
	}
}

func TestPublishIDFromSNI(t *testing.T) {
	id, err := PublishIDFromSNI("pub-1a2b3c.tnthub.app")
	if err != nil {
		t.Fatalf("PublishIDFromSNI failed: %v", err)
	}
	if id != "pub-1a2b3c" {
		t.Errorf("id = %q, want %q", id, "pub-1a2b3c")
	}

	if _, err := PublishIDFromSNI("pub-1a2b3c.example.com"); err == nil {
		t.Error("a non-tnthub server name should be rejected")
	}
}

func TestValidateBoxName(t *testing.T) {
	valid := []string{"web", "my-box", "box1", "a"}
	for _, n := range valid {
		if err := ValidateBoxName(n); err != nil {
			t.Errorf("ValidateBoxName(%q) = %v, want nil", n, err)
		}
	}

	invalid := []string{"", "Web", "my_box", "-box", "box-", "box.name", "box name", strings.Repeat("a", 64)}
	for _, n := range invalid {
		if err := ValidateBoxName(n); err == nil {
			t.Errorf("ValidateBoxName(%q) should have failed", n)
		}
	}
}
