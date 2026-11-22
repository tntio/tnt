// Package sign signs the requests a project makes to the platform.
//
// A project is a key pair. The private key never leaves the machine that
// keeps it; the platform keeps the public key and nothing else. Every
// request carries a signature over the bytes it is made of, so the
// platform can tell two things apart: that the request really came from
// the project that claims it, and that nobody changed the request on the
// way.
//
// The scheme is deliberately small:
//
//	TNT-SIG-V1
//	<date>
//	<nonce>
//	<METHOD>
//	<path and query>
//	<sha256 of the body>
//
// What is signed is exactly what is sent — the path as it appears on the
// wire, the body as it was written. There is no canonicalisation step to
// get wrong, which is where the complicated schemes usually spend their
// bugs.
//
// The date and the nonce are what make a signature single use: the
// platform refuses a request that is too old, and one whose nonce it has
// already seen.
package sign

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Scheme is the name of this signing scheme.
//
// It goes into the Authorization header, so the platform can tell one
// scheme from another: a future scheme is a new name, not a new meaning
// for this one.
const Scheme = "Tnt-Sig-V1"

// CanonicalPrefix is the first line of everything that is signed.
//
// It is what makes a signature about this protocol and not about some
// other use of the same key.
const CanonicalPrefix = "TNT-SIG-V1"

// idPrefix is what a project id starts with.
const idPrefix = "prj_"

// idBytes is how many bytes of the key's hash the project id carries.
//
// Eight bytes are 64 bits: a collision needs a lot of projects, and the
// id is short enough to read out loud.
const idBytes = 8

// nonceBytes is how much randomness a nonce carries.
//
// Twelve bytes: it only has to be different from the last few thousand
// nonces of the same project, not unguessable on its own.
const nonceBytes = 12

// ClockSkew is how far a request's date may be from the platform's clock.
//
// The client and the server are different machines, and their clocks
// disagree a little. Five minutes is enough for that and short enough
// that a captured request cannot be replayed much later.
const ClockSkew = 5 * time.Minute

// base64url is how the binary parts travel: in a header, in a file, in a
// command line.
var base64url = base64.RawURLEncoding

// base32 is how the project id is written: it is read by people, and
// base32 has no characters that look like each other.
var base32id = base32.StdEncoding.WithPadding(base32.NoPadding)

// Keypair is a project's key.
//
// The private half signs; the public half is what the platform keeps.
type Keypair struct {
	// Public is the public key.
	Public ed25519.PublicKey
	// Private is the private key. It signs.
	Private ed25519.PrivateKey
}

// Generate makes a new key pair.
func Generate() (Keypair, error) {
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		return Keypair{}, fmt.Errorf("generate key: %w", err)
	}
	return FromSeed(seed), nil
}

// FromSeed makes a key pair from a seed.
//
// The seed is the whole private key: 32 bytes that everything else is
// derived from. It is what gets stored, and it is what a person copies
// into another machine.
func FromSeed(seed []byte) Keypair {
	return Keypair{
		Public:  ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey),
		Private: ed25519.NewKeyFromSeed(seed),
	}
}

// Seed returns the 32 bytes the key pair is made of.
//
// It is the private key in its shortest form: the public key and the
// signature are derived from it, so nothing else has to be kept.
func (k Keypair) Seed() []byte {
	return k.Private.Seed()
}

// PublicKeyBase64 returns the public key as text.
func (k Keypair) PublicKeyBase64() string {
	return base64url.EncodeToString(k.Public)
}

// ID is the project's id.
//
// It is derived from the public key, so the same key always names the
// same project — and nobody can claim an id that belongs to another key.
// It is short: the first eight bytes of the key's hash, in base32.
func (k Keypair) ID() string {
	return IDFor(k.Public)
}

// IDFor is the id of the project that owns a public key.
func IDFor(public ed25519.PublicKey) string {
	sum := sha256.Sum256(public)
	return idPrefix + base32id.EncodeToString(sum[:idBytes])
}

// IDForBase64 is the id of the project that owns a public key in text.
func IDForBase64(public string) (string, error) {
	raw, err := base64url.DecodeString(strings.TrimSpace(public))
	if err != nil {
		return "", fmt.Errorf("decode public key: %w", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		return "", fmt.Errorf("a public key is %d bytes, got %d", ed25519.PublicKeySize, len(raw))
	}
	return IDFor(ed25519.PublicKey(raw)), nil
}

// Signature is what a request carries.
type Signature struct {
	// Credential is the project the signature belongs to.
	Credential string
	// Date is when the request was made, in seconds since the epoch.
	Date int64
	// Nonce is a random string, different for every request.
	Nonce string
	// Value is the signature itself.
	Value string
}

// Sign signs a request as the project with that id.
//
// The path is the one that goes on the wire, query and all.
//
// The credential is the project's id, not something derived from the key
// on the spot: a project that has replaced its key keeps its id, and the
// platform has to be able to find it by that id.
func Sign(k Keypair, credential, method, path string, body []byte) (Signature, error) {
	nonce := make([]byte, nonceBytes)
	if _, err := rand.Read(nonce); err != nil {
		return Signature{}, fmt.Errorf("generate nonce: %w", err)
	}
	date := time.Now().Unix()
	nonceText := base64url.EncodeToString(nonce)

	sig := Signature{
		Credential: credential,
		Date:       date,
		Nonce:      nonceText,
	}
	canonical := Canonical(method, path, body, date, nonceText)
	sig.Value = base64url.EncodeToString(ed25519.Sign(k.Private, []byte(canonical)))
	return sig, nil
}

// Canonical is the bytes a signature is made over.
//
// It is written down here and nowhere else: the client and the platform
// must build exactly the same string, or every signature fails.
func Canonical(method, path string, body []byte, date int64, nonce string) string {
	sum := sha256.Sum256(body)
	var b strings.Builder
	b.WriteString(CanonicalPrefix)
	b.WriteByte('\n')
	b.WriteString(strconv.FormatInt(date, 10))
	b.WriteByte('\n')
	b.WriteString(nonce)
	b.WriteByte('\n')
	b.WriteString(strings.ToUpper(method))
	b.WriteByte('\n')
	b.WriteString(path)
	b.WriteByte('\n')
	b.WriteString(hex.EncodeToString(sum[:]))
	return b.String()
}

// Header is the Authorization header a signed request carries.
func (s Signature) Header() string {
	return fmt.Sprintf("%s Credential=%s, Date=%d, Nonce=%s, Signature=%s",
		Scheme, s.Credential, s.Date, s.Nonce, s.Value)
}

// Parse reads an Authorization header.
//
// It returns an error for anything that is not a signature of this
// scheme: the platform has one way to say "that is not how you ask me
// things".
func Parse(header string) (Signature, error) {
	raw := strings.TrimSpace(header)
	if raw == "" {
		return Signature{}, errors.New("the request carries no signature")
	}
	scheme, rest, ok := strings.Cut(raw, " ")
	if !ok {
		return Signature{}, fmt.Errorf("the request carries no signature")
	}
	if !strings.EqualFold(scheme, Scheme) {
		return Signature{}, fmt.Errorf("the request is signed with %q, not %q", scheme, Scheme)
	}

	var sig Signature
	for _, part := range strings.Split(rest, ",") {
		key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		switch strings.ToLower(key) {
		case "credential":
			sig.Credential = value
		case "date":
			date, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				return Signature{}, fmt.Errorf("the signature carries a date that is not a number: %q", value)
			}
			sig.Date = date
		case "nonce":
			sig.Nonce = value
		case "signature":
			sig.Value = value
		}
	}

	switch {
	case sig.Credential == "":
		return Signature{}, errors.New("the signature names no project")
	case sig.Nonce == "":
		return Signature{}, errors.New("the signature carries no nonce")
	case sig.Value == "":
		return Signature{}, errors.New("the signature carries no signature")
	}
	return sig, nil
}

// Verify checks a signature against a public key.
//
// It returns the reason it failed, because the platform's answer says
// which one it was: a stale date, a replayed nonce and a broken
// signature are different problems.
func Verify(public ed25519.PublicKey, method, path string, body []byte, sig Signature) error {
	raw, err := base64url.DecodeString(sig.Value)
	if err != nil {
		return fmt.Errorf("the signature is not text: %w", err)
	}
	if len(raw) != ed25519.SignatureSize {
		return fmt.Errorf("a signature is %d bytes, got %d", ed25519.SignatureSize, len(raw))
	}
	canonical := Canonical(method, path, body, sig.Date, sig.Nonce)
	if !ed25519.Verify(public, []byte(canonical), raw) {
		return errors.New("the signature does not match the request")
	}
	return nil
}
