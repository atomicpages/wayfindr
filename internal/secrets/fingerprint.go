package secrets

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
)

// FingerprintSize is the length of a Fingerprint in bytes.
const FingerprintSize = 16

// fingerprintInfo is the HKDF info that binds the fingerprint key to its one
// use, so it shares nothing with any other key derived from the master key.
const fingerprintInfo = "wayfindr/v1/fingerprint"

// Fingerprint returns a keyed digest of data, scoped to parts. The call log
// digests a call's canonical arguments with parts naming what and where they
// went (the scope, the user, and the qualified tool name), and its result the
// same way, so a fingerprint only ever matches within the same scope.
//
// The digest is HMAC-SHA-256 under a key derived from the master key rather
// than a plain hash, because the store that holds fingerprints is a lesser
// secret than the master key itself: someone holding a copy of the store
// alone must not be able to confirm a guess at an argument such as
// {"id": 123} by hashing it. Under one master key the digest is stable, so
// the same call running twice shows up as two equal fingerprints, across a
// restart too; another master key never reproduces it.
//
// Not the approval gate's digest of a call's arguments (gateway.argsDigest in
// internal/gateway/input.go): that one is unkeyed, base64-encoded, and guards
// request-state round trips. The two digests serve different purposes and
// must not be confused.
func (s *Sealer) Fingerprint(parts []string, data []byte) [FingerprintSize]byte {
	size := len(data)

	for _, part := range parts {
		size += 8 + len(part)
	}

	// Each part carries its byte length as an 8-byte big-endian prefix, so
	// {"ab", "c"} and {"a", "bc"} — the same bytes overall — can never build
	// the same message.
	msg := make([]byte, 0, size)

	for _, part := range parts {
		msg = binary.BigEndian.AppendUint64(msg, uint64(len(part)))
		msg = append(msg, part...)
	}

	msg = append(msg, data...)

	mac := hmac.New(sha256.New, s.fingerprintKey[:])
	mac.Write(msg)
	sum := mac.Sum(nil)

	var fp [FingerprintSize]byte
	copy(fp[:], sum)

	return fp
}
