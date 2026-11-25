package platform

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"gitea.com/tnthub/tnt/internal/sign"
	"gitea.com/tnthub/tnt/internal/store"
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
func issue(t *testing.T, base, statePath, project string) certificateResponse {
	t.Helper()

	p := loadTestProject(t, statePath, project)
	path := "/projects/" + p.id + "/certificates"
	req, err := http.NewRequest(http.MethodPost, base+path, nil)
	if err != nil {
		t.Fatalf("build the request: %v", err)
	}
	sig, err := sign.Sign(p.key, p.id, http.MethodPost, path, nil)
	if err != nil {
		t.Fatalf("sign the request: %v", err)
	}
	req.Header.Set("Authorization", sig.Header())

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
func revoke(t *testing.T, base, statePath, project string) int {
	t.Helper()

	p := loadTestProject(t, statePath, project)
	path := "/projects/" + p.id + "/certificates"
	req, err := http.NewRequest(http.MethodDelete, base+path, nil)
	if err != nil {
		t.Fatalf("build the request: %v", err)
	}
	sig, err := sign.Sign(p.key, p.id, http.MethodDelete, path, nil)
	if err != nil {
		t.Fatalf("sign the request: %v", err)
	}
	req.Header.Set("Authorization", sig.Header())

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

func TestIssueCertificate_IssuedAndRecorded(t *testing.T) {
	srv, ts, statePath := startHub(t)

	issued := issue(t, ts.URL, statePath, "tok_abc")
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

	user := newTestProject(t, store.NewStore(statePath), "tok_abc")
	certs := store.NewStore(statePath).Certificates(user.id)
	if len(certs) != 1 || certs[0].Serial != issued.Serial {
		t.Errorf("the account's certificates = %+v, want the one just issued", certs)
	}
}

func TestRevokeCertificates_StoppedWorkingAfterLogout(t *testing.T) {
	srv, ts, statePath := startHub(t)

	first := issue(t, ts.URL, statePath, "tok_abc")
	second := issue(t, ts.URL, statePath, "tok_abc")

	if got := revoke(t, ts.URL, statePath, "tok_abc"); got != 2 {
		t.Errorf("revoked = %d, want 2", got)
	}
	for _, serial := range []string{first.Serial, second.Serial} {
		known, revoked := srv.store.CertificateStatus(serial)
		if !known || !revoked {
			t.Errorf("%s: known = %v, revoked = %v, want both true", serial, known, revoked)
		}
	}

	// Logging out twice is not an error, and has nothing left to do.
	if got := revoke(t, ts.URL, statePath, "tok_abc"); got != 0 {
		t.Errorf("revoked = %d after the second logout, want 0", got)
	}
}

func TestRevokeCertificates_OthersAreUntouched(t *testing.T) {
	srv, ts, statePath := startHub(t)

	// A second account, with its own certificate.
	newTestProject(t, store.NewStore(statePath), "tok_other")
	mine := issue(t, ts.URL, statePath, "tok_abc")
	theirs := issue(t, ts.URL, statePath, "tok_other")

	if got := revoke(t, ts.URL, statePath, "tok_abc"); got != 1 {
		t.Errorf("revoked = %d, want 1", got)
	}
	if _, revoked := srv.store.CertificateStatus(mine.Serial); !revoked {
		t.Error("the account's own certificate is still valid")
	}
	if _, revoked := srv.store.CertificateStatus(theirs.Serial); revoked {
		t.Error("revoking one account revoked another project's certificate")
	}
}

func TestIssueCertificate_NeedsASignature(t *testing.T) {
	_, ts, statePath := startHub(t)

	p := loadTestProject(t, statePath, "tok_abc")
	resp, err := http.Post(ts.URL+"/projects/"+p.id+"/certificates", "application/json", nil)
	if err != nil {
		t.Fatalf("the request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", resp.StatusCode)
	}
}
