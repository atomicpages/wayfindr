package daemon

import (
	"errors"
	"fmt"

	"github.com/atomicpages/wayfindr/internal/admin"
	"github.com/atomicpages/wayfindr/internal/gateway"
	"github.com/atomicpages/wayfindr/internal/secrets"
	"github.com/atomicpages/wayfindr/internal/store"
)

// openPayloads adapts the gateway's OpenPayload to admin.Options.OpenPayloads
// (ADR 0026): the one way a captured call's payloads are opened, with the
// master key, which admin must not hold (design §2). It opens each payload
// the row holds under its own field, and returns nil for one the row holds
// none of. A blob that fails to open, as one copied from another row or
// into the other field does, is a *admin.PayloadOpenError: it says why,
// from admin's closed set, and the admin API answers a fixed 500 whose log
// line carries that reason, never the error's text. That text is left free
// to name the field and the id, and never a payload.
func openPayloads(gw *gateway.Gateway) func(store.Call) ([]byte, []byte, error) {
	open := func(c store.Call, field string, sealed []byte) ([]byte, error) {
		if sealed == nil {
			return nil, nil
		}

		plain, err := gw.OpenPayload(c, field, sealed)

		if err != nil {
			return nil, &admin.PayloadOpenError{
				Reason: payloadOpenReason(err),
				Err:    fmt.Errorf("open the %s payload of call %s: %w", field, c.ID, err),
			}
		}

		return plain, nil
	}

	return func(c store.Call) (arguments, result []byte, err error) {
		if arguments, err = open(c, gateway.PayloadArgs, c.ArgsSealed); err != nil {
			return nil, nil, err
		}

		if result, err = open(c, gateway.PayloadResult, c.ResultSealed); err != nil {
			return nil, nil, err
		}

		return arguments, result, nil
	}
}

// payloadOpenReason is why opening a payload failed, in admin's vocabulary,
// read off what secrets.Sealer.Open wrapped. A blob that failed to
// authenticate, as one altered, truncated, copied from another row or
// field, or sealed under another master key does, is tampered; one whose
// version byte this build can't open is unknown_format; anything else is
// open_failed. The daemon log carries this alone, never the error (ADR
// 0026).
func payloadOpenReason(err error) admin.PayloadOpenReason {
	switch {
	case errors.Is(err, secrets.ErrOpen):
		return admin.PayloadOpenTampered
	case errors.Is(err, secrets.ErrUnknownVersion):
		return admin.PayloadOpenUnknownFormat
	default:
		return admin.PayloadOpenFailed
	}
}
