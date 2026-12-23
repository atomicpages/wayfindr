package secrets_test

import (
	"encoding/hex"
	"sync"
	"testing"

	"github.com/atomicpages/wayfindr/internal/secrets"
)

// fingerprintParts is the scope the call log will fingerprint arguments
// under: what is digested, the user, and the qualified tool name.
func fingerprintParts() []string {
	return []string{"args", "user-1", "linear.create_issue"}
}

func TestFingerprintIsStableForEqualPartsAndData(t *testing.T) {
	s := newSealer(t)
	data := []byte(`{"id":123}`)

	a := s.Fingerprint(fingerprintParts(), data)
	b := s.Fingerprint(fingerprintParts(), data)

	if a != b {
		t.Errorf("equal parts and data gave fingerprints %x and %x", a, b)
	}
}

func TestFingerprintDiffersByPart(t *testing.T) {
	s := newSealer(t)
	data := []byte(`{"id":123}`)
	base := s.Fingerprint(fingerprintParts(), data)

	tests := []struct {
		name  string
		parts []string
	}{
		{"another tool", []string{"args", "user-1", "linear.update_issue"}},
		{"another connector", []string{"args", "user-1", "github.create_issue"}},
		{"another scope", []string{"result", "user-1", "linear.create_issue"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := s.Fingerprint(tt.parts, data); got == base {
				t.Errorf("fingerprint with parts %q equals the base fingerprint", tt.parts)
			}
		})
	}
}

func TestFingerprintDiffersByKey(t *testing.T) {
	s := newSealer(t)
	otherKey := testKey()
	otherKey[0] ^= 0xff
	other, err := secrets.NewSealer(otherKey)

	if err != nil {
		t.Fatalf("NewSealer: %v", err)
	}

	data := []byte(`{"id":123}`)

	if s.Fingerprint(fingerprintParts(), data) == other.Fingerprint(fingerprintParts(), data) {
		t.Error("the same input under another master key gave the same fingerprint")
	}
}

func TestFingerprintSurvivesARestart(t *testing.T) {
	// Two Sealers built separately from the same master key, as a daemon
	// restarted between two calls would hold.
	first := newSealer(t)
	second, err := secrets.NewSealer(testKey())

	if err != nil {
		t.Fatalf("NewSealer: %v", err)
	}

	data := []byte(`{"id":123}`)

	if first.Fingerprint(fingerprintParts(), data) != second.Fingerprint(fingerprintParts(), data) {
		t.Error("the same input under the same master key gave different fingerprints across restarts")
	}
}

func TestFingerprintIs16Bytes(t *testing.T) {
	s := newSealer(t)

	fp := s.Fingerprint(fingerprintParts(), []byte(`{"id":123}`))

	if len(fp) != secrets.FingerprintSize {
		t.Fatalf("len(fingerprint) = %d, want %d", len(fp), secrets.FingerprintSize)
	}

	if fp == [secrets.FingerprintSize]byte{} {
		t.Error("fingerprint is all zero bytes")
	}
}

// The known-answer test below asserts a literal 16-byte digest, so
// FingerprintSize is pinned here at compile time: changing the constant
// breaks the build instead of silently re-pinning the test.
var _ [16]struct{} = [secrets.FingerprintSize]struct{}{}

// TestFingerprintKnownAnswer pins the whole construction — the HKDF
// derivation of the fingerprint key, the 8-byte length-prefixed parts, and
// the first 16 bytes of the HMAC-SHA-256 — against a digest computed with an
// independent implementation of HKDF (RFC 5869) and HMAC, never by running
// Fingerprint. A refactor that changes any of those would silently stop new
// fingerprints matching stored ones, so it must fail here instead.
func TestFingerprintKnownAnswer(t *testing.T) {
	master, err := hex.DecodeString("000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f")

	if err != nil {
		t.Fatalf("decode master key: %v", err)
	}

	s, err := secrets.NewSealer(master)

	if err != nil {
		t.Fatalf("NewSealer: %v", err)
	}

	parts := []string{"args", "9f1c2e7a-0000-7000-8000-000000000001", "linear", "create_issue"}
	data := []byte(`{"title":"x"}`)
	const want = "d63201b02ac802dba5eb3522b8b0d43c"

	fp := s.Fingerprint(parts, data)

	if got := hex.EncodeToString(fp[:]); got != want {
		t.Errorf("Fingerprint = %s, want %s", got, want)
	}
}

func TestFingerprintPartsAreNotConcatenated(t *testing.T) {
	s := newSealer(t)
	data := []byte(`{"id":123}`)

	if s.Fingerprint([]string{"ab", "c"}, data) == s.Fingerprint([]string{"a", "bc"}, data) {
		t.Error(`parts {"ab","c"} and {"a","bc"} built the same message`)
	}
}

func TestFingerprintTreatsNilPartsAsEmpty(t *testing.T) {
	s := newSealer(t)

	if s.Fingerprint(nil, nil) != s.Fingerprint([]string{}, nil) {
		t.Error("nil parts and an empty parts slice gave different fingerprints")
	}
}

func TestFingerprintConcurrentUse(t *testing.T) {
	s := newSealer(t)
	want := s.Fingerprint(fingerprintParts(), []byte(`{"id":123}`))
	var wg sync.WaitGroup

	for range 16 {
		wg.Go(func() {
			if got := s.Fingerprint(fingerprintParts(), []byte(`{"id":123}`)); got != want {
				t.Errorf("concurrent Fingerprint gave %x, want %x", got, want)
			}
		})
	}

	wg.Wait()
}
