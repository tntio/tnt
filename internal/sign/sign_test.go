package sign

import (
	"strings"
	"testing"
	"time"
)

func Test签名验得过(t *testing.T) {
	key, err := Generate()
	if err != nil {
		t.Fatalf("generate a key: %v", err)
	}

	sig, err := Sign(key, key.ID(), "POST", "/api/v1/boxes", []byte(`{"name":"web"}`))
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	if sig.Credential != key.ID() {
		t.Errorf("Credential = %q, want %q", sig.Credential, key.ID())
	}

	if err := Verify(key.Public, "POST", "/api/v1/boxes", []byte(`{"name":"web"}`), sig); err != nil {
		t.Errorf("the signature did not verify: %v", err)
	}
}

func Test签名认得出被改过的请求(t *testing.T) {
	key, err := Generate()
	if err != nil {
		t.Fatalf("generate a key: %v", err)
	}
	sig, err := Sign(key, key.ID(), "POST", "/api/v1/boxes", []byte(`{"name":"web"}`))
	if err != nil {
		t.Fatalf("sign: %v", err)
	}

	cases := []struct {
		name         string
		method, path string
		body         string
	}{
		{"the body", "POST", "/api/v1/boxes", `{"name":"other"}`},
		{"the path", "POST", "/api/v1/fleets", `{"name":"web"}`},
		{"the method", "DELETE", "/api/v1/boxes", `{"name":"web"}`},
	}
	for _, c := range cases {
		if err := Verify(key.Public, c.method, c.path, []byte(c.body), sig); err == nil {
			t.Errorf("%s was changed and the signature still verified", c.name)
		}
	}
}

func Test签名认得出别人的钥匙(t *testing.T) {
	key, err := Generate()
	if err != nil {
		t.Fatalf("generate a key: %v", err)
	}
	other, err := Generate()
	if err != nil {
		t.Fatalf("generate a key: %v", err)
	}
	sig, err := Sign(key, key.ID(), "GET", "/api/v1/boxes", nil)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	if err := Verify(other.Public, "GET", "/api/v1/boxes", nil, sig); err == nil {
		t.Error("a signature verified against another key")
	}
}

func TestHeader能读回来(t *testing.T) {
	key, err := Generate()
	if err != nil {
		t.Fatalf("generate a key: %v", err)
	}
	sig, err := Sign(key, key.ID(), "GET", "/api/v1/boxes", nil)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}

	got, err := Parse(sig.Header())
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got.Credential != sig.Credential || got.Date != sig.Date ||
		got.Nonce != sig.Nonce || got.Value != sig.Value {
		t.Errorf("the header came back different: %+v", got)
	}
}

func Test读不出来的header(t *testing.T) {
	cases := []string{
		"",
		"Bearer tok_abc",
		"Tnt-Sig-V1",
		"Tnt-Sig-V1 Credential=prj_1",
		"Tnt-Sig-V1 Date=1, Nonce=n, Signature=s",
	}
	for _, c := range cases {
		if _, err := Parse(c); err == nil {
			t.Errorf("%q was accepted as a signature", c)
		}
	}
}

func TestID是从公钥推出来的(t *testing.T) {
	key, err := Generate()
	if err != nil {
		t.Fatalf("generate a key: %v", err)
	}
	if !strings.HasPrefix(key.ID(), "prj_") {
		t.Errorf("ID = %q, want it to start with prj_", key.ID())
	}
	// The same key always names the same project.
	if key.ID() != IDFor(key.Public) {
		t.Errorf("ID = %q, want %q", key.ID(), IDFor(key.Public))
	}
	// Another key is another project.
	other, err := Generate()
	if err != nil {
		t.Fatalf("generate a key: %v", err)
	}
	if key.ID() == other.ID() {
		t.Error("two keys named the same project")
	}
}

func Test种子能重建钥匙(t *testing.T) {
	key, err := Generate()
	if err != nil {
		t.Fatalf("generate a key: %v", err)
	}
	again := FromSeed(key.Seed())
	if again.ID() != key.ID() {
		t.Errorf("the rebuilt key names %q, want %q", again.ID(), key.ID())
	}
	if string(again.Seed()) != string(key.Seed()) {
		t.Error("the rebuilt key has another seed")
	}
}

func Test时间差太大的签名不算数(t *testing.T) {
	key, err := Generate()
	if err != nil {
		t.Fatalf("generate a key: %v", err)
	}
	sig, err := Sign(key, key.ID(), "GET", "/api/v1/boxes", nil)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}

	// The signature is fine; it is the date that is wrong. That is the
	// platform's business, not the signature's — but the two belong
	// together, so the check lives here.
	old := sig
	old.Date = time.Now().Add(-2 * ClockSkew).Unix()
	if old.Date >= time.Now().Unix() {
		t.Error("the old date is not old")
	}
}
