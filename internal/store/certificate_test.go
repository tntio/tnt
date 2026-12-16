package store

import (
	"fmt"
	"gitea.com/tnthub/tnt/internal/testdb"
	"testing"
	"time"
)

// freshCertificate is a record that is alive now.
func freshCertificate(project, serial string, ttl time.Duration) Certificate {
	now := time.Now()
	return Certificate{
		Serial:    serial,
		Project:   project,
		IssuedAt:  now.UTC().Format(time.RFC3339),
		ExpiresAt: now.Add(ttl).UTC().Format(time.RFC3339),
	}
}

// newCertificateStore is a store with two projects in it.
//
// A certificate belongs to a project, and the database knows which
// projects there are: a certificate for a project that is not there
// cannot be written down.
func newCertificateStore(t *testing.T) (*Store, string, string) {
	t.Helper()
	s := NewStore(testdb.DSN(t))
	return s, ensureProject(t, s, "u_a").ID, ensureProject(t, s, "u_b").ID
}

func TestRecordCertificate_ItIsFoundAfterwards(t *testing.T) {
	s, a, _ := newCertificateStore(t)

	if err := s.RecordCertificate(freshCertificate(a, "abc123", 15*time.Minute)); err != nil {
		t.Fatalf("RecordCertificate failed: %v", err)
	}

	known, revoked := s.CertificateStatus("abc123")
	if !known {
		t.Fatal("the certificate the platform signed is not known")
	}
	if revoked {
		t.Error("a fresh certificate is already revoked")
	}

	known, _ = s.CertificateStatus("never-signed")
	if known {
		t.Error("a serial nobody signed is known")
	}
}

func TestRevokeCertificates_AllAreDeadAfterLogout(t *testing.T) {
	s, a, b := newCertificateStore(t)

	for i := 0; i < 2; i++ {
		if err := s.RecordCertificate(freshCertificate(a, fmt.Sprintf("serial-%d", i), 15*time.Minute)); err != nil {
			t.Fatalf("RecordCertificate failed: %v", err)
		}
	}
	// Somebody else's certificate is not caught by the sweep.
	if err := s.RecordCertificate(freshCertificate(b, "serial-b", 15*time.Minute)); err != nil {
		t.Fatalf("RecordCertificate failed: %v", err)
	}

	revoked, err := s.RevokeCertificates(a)
	if err != nil {
		t.Fatalf("RevokeCertificates failed: %v", err)
	}
	if revoked != 2 {
		t.Errorf("revoked = %d, want 2", revoked)
	}

	for _, serial := range []string{"serial-0", "serial-1"} {
		if _, revoked := s.CertificateStatus(serial); !revoked {
			t.Errorf("%s is still vouched for", serial)
		}
	}
	if _, revoked := s.CertificateStatus("serial-b"); revoked {
		t.Error("revoking one account's certificates revoked somebody else's")
	}

	// Nothing live is left, so a second logout has nothing to do.
	again, err := s.RevokeCertificates(a)
	if err != nil {
		t.Fatalf("RevokeCertificates failed: %v", err)
	}
	if again != 0 {
		t.Errorf("revoked = %d on the second sweep, want 0", again)
	}
}

func TestRevokeCertificates_ExpiredOnesDoNotCount(t *testing.T) {
	s, a, _ := newCertificateStore(t)

	expired := freshCertificate(a, "dead", 15*time.Minute)
	expired.ExpiresAt = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	if err := s.RecordCertificate(expired); err != nil {
		t.Fatalf("RecordCertificate failed: %v", err)
	}

	revoked, err := s.RevokeCertificates(a)
	if err != nil {
		t.Fatalf("RevokeCertificates failed: %v", err)
	}
	if revoked != 0 {
		t.Errorf("revoked = %d, want 0 — an expired certificate is already dead", revoked)
	}
}

func TestCertificates_KeptApartByAccount(t *testing.T) {
	s, a, b := newCertificateStore(t)

	if err := s.RecordCertificate(freshCertificate(a, "a", time.Minute)); err != nil {
		t.Fatalf("RecordCertificate failed: %v", err)
	}
	if err := s.RecordCertificate(freshCertificate(b, "b", time.Minute)); err != nil {
		t.Fatalf("RecordCertificate failed: %v", err)
	}

	mine := s.Certificates(a)
	if len(mine) != 1 || mine[0].Serial != "a" {
		t.Errorf("Certificates(u_a) = %+v, want only serial a", mine)
	}
	if all := s.Certificates(""); len(all) != 2 {
		t.Errorf("Certificates(all) has %d records, want 2", len(all))
	}
}

func TestRecordCertificate_OldRecordsAreCleanedUp(t *testing.T) {
	s, a, _ := newCertificateStore(t)

	old := freshCertificate(a, "old", 15*time.Minute)
	old.ExpiresAt = time.Now().Add(-7 * 24 * time.Hour).UTC().Format(time.RFC3339)
	if err := s.RecordCertificate(old); err != nil {
		t.Fatalf("RecordCertificate failed: %v", err)
	}
	fresh := freshCertificate(a, "fresh", 15*time.Minute)
	if err := s.RecordCertificate(fresh); err != nil {
		t.Fatalf("RecordCertificate failed: %v", err)
	}

	if known, _ := s.CertificateStatus("old"); known {
		t.Error("a record that expired a week ago is still in the file")
	}
	if known, _ := s.CertificateStatus("fresh"); !known {
		t.Error("the fresh record was pruned with the old one")
	}
}

func TestCertificateStatus_StillRecordedAfterRevocation(t *testing.T) {
	s, a, _ := newCertificateStore(t)

	if err := s.RecordCertificate(freshCertificate(a, "gone", time.Minute)); err != nil {
		t.Fatalf("RecordCertificate failed: %v", err)
	}
	if _, err := s.RevokeCertificates(a); err != nil {
		t.Fatalf("RevokeCertificates failed: %v", err)
	}

	// The gateway has to be able to tell "revoked" from "never seen": the
	// first is a refusal it can explain, the second is a refusal it can
	// only guess about.
	known, revoked := s.CertificateStatus("gone")
	if !known || !revoked {
		t.Errorf("CertificateStatus = (known=%v, revoked=%v), want (true, true)", known, revoked)
	}
}
