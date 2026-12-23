package store

import (
	"fmt"

	"github.com/google/uuid"
)

// RecordCallID is the id a call is recorded under: id as call IDs are stored
// when the caller supplied one, and otherwise a new UUIDv7. A supplied id
// that is not a UUID is an error, as the uuid column would refuse it as
// invalid input; SQLite refuses it the same way, so both drivers leave no
// row (design §6).
func RecordCallID(id string) (string, error) {
	if id != "" {
		canonical, ok := CanonicalCallID(id)

		if !ok {
			return "", fmt.Errorf("id %q is not a UUID", id)
		}

		return canonical, nil
	}

	u, err := uuid.NewV7()

	if err != nil {
		return "", fmt.Errorf("new id: %w", err)
	}

	return u.String(), nil
}

// CanonicalCallID is id as call IDs are stored, the canonical form of its UUID, so
// that a call is found under any spelling of its ID. ok is false for an id
// no call can have: RecordCall mints each as a UUIDv7, or keeps the
// caller's, which must be a UUID too (RecordCallID).
func CanonicalCallID(id string) (string, bool) {
	u, err := uuid.Parse(id)

	if err != nil {
		return "", false
	}

	return u.String(), true
}
