package platform

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"tnthub.com/tnt/internal/store"
)

// certificateResponse is the shape of POST /auth/certificates.
type certificateResponse struct {
	Certificate string `json:"certificate"`
	PrivateKey  string `json:"private_key"`
	CA          string `json:"ca"`
	Serial      string `json:"serial"`
	ExpiresAt   string `json:"expires_at"`
}

// issue asks the platform for a client certificate with the token.
func issue(t *testing.T, base, token string) certificateResponse {
	t.Helper()

	req, err := http.NewRequest(http.MethodPost, base+"/auth/certificates", nil)
	if err != nil {
		t.Fatalf("build the request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("the request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("status = %d, want 201", resp.StatusCode)
	}

	var out certificateResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("parse the answer: %v", err)
	}
	return out
}

// revoke asks the platform to revoke the account's certificates.
func revoke(t *testing.T, base, token string) int {
	t.Helper()

	req, err := http.NewRequest(http.MethodDelete, base+"/auth/certificates", nil)
	if err != nil {
		t.Fatalf("build the request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("the request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	var out struct {
		Revoked int `json:"revoked"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("parse the answer: %v", err)
	}
	return out.Revoked
}

func TestIssueCertificate_签了也记下了(t *testing.T) {
	srv, ts, statePath := startHub(t)

	issued := issue(t, ts.URL, "tok_abc")
	if issued.Certificate == "" || issued.PrivateKey == "" || issued.CA == "" {
		t.Fatal("the platform did not return a whole certificate")
	}
	if issued.Serial == "" {
		t.Fatal("the platform did not say which certificate it signed")
	}
	// Short-lived: the point of a short lifetime is that a leaked
	// certificate is not good for long.
	if !strings.Contains(issued.ExpiresAt, "T") {
		t.Errorf("expires_at = %q, want a timestamp", issued.ExpiresAt)
	}

	known, revoked := srv.store.CertificateStatus(issued.Serial)
	if !known {
		t.Fatal("the certificate the platform just signed is not recorded")
	}
	if revoked {
		t.Error("a freshly issued certificate is already revoked")
	}

	user, err := store.NewStore(statePath).EnsureUserForToken("tok_abc")
	if err != nil {
		t.Fatalf("EnsureUserForToken failed: %v", err)
	}
	certs := store.NewStore(statePath).Certificates(user.ID)
	if len(certs) != 1 || certs[0].Serial != issued.Serial {
		t.Errorf("the account's certificates = %+v, want the one just issued", certs)
	}
}

func TestRevokeCertificates_登出之后不再作数(t *testing.T) {
	srv, ts, _ := startHub(t)

	first := issue(t, ts.URL, "tok_abc")
	second := issue(t, ts.URL, "tok_abc")

	if got := revoke(t, ts.URL, "tok_abc"); got != 2 {
		t.Errorf("revoked = %d, want 2", got)
	}
	for _, serial := range []string{first.Serial, second.Serial} {
		known, revoked := srv.store.CertificateStatus(serial)
		if !known || !revoked {
			t.Errorf("%s: known = %v, revoked = %v, want both true", serial, known, revoked)
		}
	}

	// Logging out twice is not an error, and has nothing left to do.
	if got := revoke(t, ts.URL, "tok_abc"); got != 0 {
		t.Errorf("revoked = %d after the second logout, want 0", got)
	}
}

func TestRevokeCertificates_别人的证书不受影响(t *testing.T) {
	srv, ts, statePath := startHub(t)

	// A second account, with its own certificate.
	if _, err := store.NewStore(statePath).EnsureUserForToken("tok_other"); err != nil {
		t.Fatalf("EnsureUserForToken failed: %v", err)
	}
	mine := issue(t, ts.URL, "tok_abc")
	theirs := issue(t, ts.URL, "tok_other")

	if got := revoke(t, ts.URL, "tok_abc"); got != 1 {
		t.Errorf("revoked = %d, want 1", got)
	}
	if _, revoked := srv.store.CertificateStatus(mine.Serial); !revoked {
		t.Error("the account's own certificate is still valid")
	}
	if _, revoked := srv.store.CertificateStatus(theirs.Serial); revoked {
		t.Error("revoking one account revoked another account's certificate")
	}
}

func TestIssueCertificate_需要token(t *testing.T) {
	_, ts, _ := startHub(t)

	resp, err := http.Post(ts.URL+"/auth/certificates", "application/json", nil)
	if err != nil {
		t.Fatalf("the request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", resp.StatusCode)
	}
}
