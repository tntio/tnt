package cli

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/pki"
	"gitea.com/tnthub/tnt/internal/sign"
)

func TestCertificateSource_ReplacesOnlyNearExpiry(t *testing.T) {
	dir := t.TempDir()
	authority, err := pki.Load(filepath.Join(dir, "pki"))
	if err != nil {
		t.Fatalf("pki.Load failed: %v", err)
	}

	var (
		mu      sync.Mutex
		calls   int
		expires = time.Now().Add(pki.ClientLifetime)
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		issued, err := authority.IssueClient("u_test", pki.ClientLifetime)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		mu.Lock()
		calls++
		until := expires
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"certificate":%q,"private_key":%q,"ca":%q,"serial":%q,"expires_at":%q}`,
			issued.Certificate, issued.PrivateKey, authority.PEM(), issued.Serial,
			until.UTC().Format(time.RFC3339))
	}))
	defer server.Close()

	count := func() int {
		mu.Lock()
		defer mu.Unlock()
		return calls
	}

	src := newCertificateSource(signedClient(server.URL))
	now := time.Now()
	src.now = func() time.Time { return now }

	first, err := src.TLSConfig(context.Background())
	if err != nil {
		t.Fatalf("TLSConfig failed: %v", err)
	}
	if got := count(); got != 1 {
		t.Fatalf("the platform was asked %d times, want 1", got)
	}

	// The same certificate is reused while it has a comfortable amount of
	// life left: a port-forward must not buy one per connection.
	second, err := src.TLSConfig(context.Background())
	if err != nil {
		t.Fatalf("TLSConfig failed: %v", err)
	}
	if got := count(); got != 1 {
		t.Errorf("the platform was asked %d times, want 1 — the certificate was still good", got)
	}
	if first != second {
		t.Error("the cached configuration was not returned")
	}

	// Walk the clock forward to the point where less than pki.RefreshAt is
	// left. The next connection has to be the one that fetches a new
	// certificate.
	now = now.Add(pki.ClientLifetime - pki.RefreshAt + time.Second)
	third, err := src.TLSConfig(context.Background())
	if err != nil {
		t.Fatalf("TLSConfig failed: %v", err)
	}
	if got := count(); got != 2 {
		t.Errorf("the platform was asked %d times, want 2 — the certificate was nearly expired", got)
	}
	if third == first {
		t.Error("the nearly expired certificate was reused")
	}
}

func TestCertificateSource_SaysWhyThePlatformRefused(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":{"code":"invalid_token","message":"the token was rejected by the platform"}}`)
	}))
	defer server.Close()

	src := newCertificateSource(signedClient(server.URL))
	if _, err := src.TLSConfig(context.Background()); err == nil {
		t.Fatal("a refused certificate should have been an error")
	}

	// And nothing is cached from the failure: a later call tries again.
	_, err := src.TLSConfig(context.Background())
	if err == nil {
		t.Fatal("the second attempt should have failed too")
	}
}

// signedClient returns a client that signs its requests, the way the real
// one does.
func signedClient(endpoint string) *api.Client {
	key, err := sign.Generate()
	if err != nil {
		panic(err)
	}
	return &api.Client{Endpoint: endpoint, Project: key.ID(), Key: &key}
}
