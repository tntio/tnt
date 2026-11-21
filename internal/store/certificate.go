package store

import (
	"sort"
	"time"
)

// Certificate is a client certificate the platform issued.
//
// The certificate itself is a bearer credential: once it is out, whoever
// holds it is the account, whatever the token says. So the platform keeps
// a record of every one it signs — the serial number is the handle — and a
// gateway asks this record whether the certificate it was shown is still
// allowed. Revoking one is writing a timestamp.
//
// The record is *not* the certificate's private key or its contents: the
// gateway already has the certificate from the handshake, and only needs to
// know whether this platform still vouches for it.
type Certificate struct {
	// Serial is the certificate's serial number in hex. The gateway reads
	// the same value out of the certificate it was presented.
	Serial string `json:"serial"`
	// Account is the account the certificate names.
	Account string `json:"account"`
	// Login is the account's login, kept for an operator reading the file.
	Login string `json:"login"`
	// IssuedAt is when the platform signed it.
	IssuedAt string `json:"issued_at"`
	// ExpiresAt is when the certificate stops being valid. TLS refuses an
	// expired one by itself; the record is kept a little longer so a
	// revocation of it still means something while it is alive.
	ExpiresAt string `json:"expires_at"`
	// RevokedAt is when the platform stopped vouching for it. Empty means
	// it is still valid, until ExpiresAt.
	RevokedAt string `json:"revoked_at,omitempty"`
}

// Revoked reports whether the certificate is no longer valid.
func (c Certificate) Revoked() bool {
	return c.RevokedAt != ""
}

// Expired reports whether the certificate is past its expiry at now.
func (c Certificate) Expired(now time.Time) bool {
	expires, err := time.Parse(time.RFC3339, c.ExpiresAt)
	if err != nil {
		// A record whose time cannot be read is treated as expired: the
		// certificate is not one this platform can vouch for.
		return true
	}
	return !now.Before(expires)
}

// certificateRetention is how long an expired record is kept.
//
// An expired certificate cannot pass a TLS handshake, so there is nothing
// left to revoke; the record is dropped once it has been dead for a day.
// Keeping it a little longer than its life leaves a short trail for anyone
// looking at the file afterwards.
const certificateRetention = 24 * time.Hour

// RecordCertificate writes down a certificate the platform just signed.
//
// It is the issuer's half of revocation: a certificate nobody recorded
// cannot be revoked, so signing and recording happen together.
func (s *Store) RecordCertificate(c Certificate) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	now := time.Now()
	s.pruneCertificatesLocked(now)

	for i, existing := range s.data.Certificates {
		if existing.Serial == c.Serial {
			// Signing is never idempotent in a useful way — the same
			// serial cannot mean two certificates — but re-recording
			// one is harmless, and it keeps the caller simple.
			s.data.Certificates[i] = c
			return s.save()
		}
	}
	s.data.Certificates = append(s.data.Certificates, c)
	return s.save()
}

// Certificates returns the certificates recorded for an account, newest
// first.
//
// An empty account returns every record: that is the operator's view of the
// file, not a client's.
func (s *Store) Certificates(account string) []Certificate {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	out := []Certificate{}
	for _, c := range s.data.Certificates {
		if account != "" && c.Account != account {
			continue
		}
		out = append(out, c)
	}
	// Newest first: the certificate somebody is asking about is almost
	// always the one just issued.
	sort.Slice(out, func(i, j int) bool { return out[i].IssuedAt > out[j].IssuedAt })
	return out
}

// RevokeCertificates revokes every certificate the account still holds.
//
// It is what `tnt auth logout` does: logging out is giving up the
// credential, and a certificate that outlives the logout is a credential
// the machine no longer has any use for but somebody else might.
//
// It returns how many certificates were still live and are now revoked.
// Ones that had expired, or were already revoked, are left alone.
func (s *Store) RevokeCertificates(account string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	now := time.Now()
	revoked := 0
	for i := range s.data.Certificates {
		c := &s.data.Certificates[i]
		if c.Account != account || c.Revoked() || c.Expired(now) {
			continue
		}
		c.RevokedAt = now.UTC().Format(time.RFC3339)
		revoked++
	}
	if revoked == 0 {
		return 0, nil
	}
	return revoked, s.save()
}

// CertificateStatus reports what the platform knows about a serial number.
//
// known is false for a certificate this platform never signed — the
// gateway treats that as a refusal too, because a certificate from the
// right CA that is not in the record is a certificate the platform cannot
// account for.
func (s *Store) CertificateStatus(serial string) (known, revoked bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadLocked()

	for _, c := range s.data.Certificates {
		if c.Serial == serial {
			return true, c.Revoked()
		}
	}
	return false, false
}

// pruneCertificatesLocked drops records that are long dead.
//
// The caller must hold the lock.
func (s *Store) pruneCertificatesLocked(now time.Time) {
	kept := s.data.Certificates[:0]
	for _, c := range s.data.Certificates {
		expires, err := time.Parse(time.RFC3339, c.ExpiresAt)
		if err == nil && now.After(expires.Add(certificateRetention)) {
			continue
		}
		kept = append(kept, c)
	}
	s.data.Certificates = kept
}
