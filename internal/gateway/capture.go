package gateway

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/secrets"
	"github.com/atomicpages/wayfindr/internal/store"
)

// The fields a payload is sealed for (ADR 0026): which of a row's two
// payloads a blob is, and the last part of its AAD, so a blob fails to open
// in the other field of its own row.
const (
	// PayloadArgs is a call's arguments as sent (store.Call.ArgsSealed).
	PayloadArgs = "args"
	// PayloadResult is the result the agent got back (store.Call.ResultSealed).
	PayloadResult = "result"
)

// OpenPayload opens sealed, the PayloadArgs or PayloadResult payload of the
// call userID made, whose row is id. The gateway sealed it under the master
// key, bound to that user, that row, and that field, so a blob copied into
// another row, into the other field of its own row, or under another user
// fails to open, with an error wrapping secrets.ErrOpen. Only the admin API
// opens payloads, through a function the daemon passes it, since admin must
// not import secrets: the AAD's layout is written here and nowhere else.
func OpenPayload(s *secrets.Sealer, userID, id, field string, sealed []byte) ([]byte, error) {
	return s.Open(sealed, payloadAAD(userID, id, field))
}

// OpenPayload opens sealed, the field payload (PayloadArgs or
// PayloadResult) of the call c, with the gateway's own Sealer and for its
// own user: the inverse of what the gateway sealed when it recorded c. See
// the package-level OpenPayload.
func (g *Gateway) OpenPayload(c store.Call, field string, sealed []byte) ([]byte, error) {
	return OpenPayload(g.sealer, g.userID, c.ID, field, sealed)
}

// payloadAAD binds a call's payload to its user, its row, and its field.
func payloadAAD(userID, id, field string) []byte {
	return secrets.AAD("calls", userID, id, field)
}

// sealCapture seals onto row what its captured call sent and got back
// (ADR 0026), under the master key and bound to the row's id and to each
// field. The arguments are args as sent, empty for none, so a captured call
// that sent none is told from one whose payloads are gone. The result res
// is sealed only when one came back, ok or tool_error: a refusal, a
// failure, and a question have none to keep. Each payload is kept up to
// maxBytes, zero or less being config.DefaultCaptureMaxBytes: whole when it
// fits, else its longest prefix that ends on a UTF-8 boundary within the
// cap, which may be invalid JSON, with the row's cut flag set. row must
// have its id, which each payload is bound to, and takes Captured and its
// payloads. Only ciphertext goes on the row: the plaintext stays in the
// request's memory, and reaches no log line, error, or metric.
func (g *Gateway) sealCapture(row *store.Call, args json.RawMessage, res *mcp.CallToolResult, maxBytes int) {
	if maxBytes <= 0 {
		maxBytes = config.DefaultCaptureMaxBytes
	}

	row.Captured = true
	row.ArgsSealed, row.ArgsCut = g.sealPayload(args, row.ID, PayloadArgs, maxBytes)

	if row.Result != store.CallOK && row.Result != store.CallToolError {
		return
	}

	kept, err := capturedResult(res)

	if err != nil {
		// resultBytes already encoded res once, for result_bytes, and the
		// SDK encodes it for the client after this handler returns, so
		// this is unexpected. JSON errors can quote payloads, so only
		// the operation and Go type survive in the error below.
		g.log.Warn().Err(err).Str("call_id", row.ID).Msg("encode the captured result; recording the call without it")

		return
	}

	row.ResultSealed, row.ResultCut = g.sealPayload(kept, row.ID, PayloadResult, maxBytes)
}

// sealPayload seals plaintext as the row's field payload, through the
// gateway's Sealer, bound to its user, the row's id, and the field. A
// plaintext longer than maxBytes is kept as its longest prefix that ends on
// a UTF-8 boundary within maxBytes, and truncated is true (ADR 0026).
func (g *Gateway) sealPayload(plaintext []byte, id, field string, maxBytes int) (sealed []byte, truncated bool) {
	if len(plaintext) > maxBytes {
		plaintext, truncated = cut(plaintext, maxBytes), true
	}

	return g.sealer.Seal(plaintext, payloadAAD(g.userID, id, field)), truncated
}

// capturedResult is the JSON encoding of a separate copy of res, as capture
// keeps it (ADR 0026): every content block that is not text is replaced by a
// text block naming the block's type and its size in bytes, the length of
// the block's JSON encoding, so the bytes of an image, a sound, or an
// embedded resource are not copied into the store. Everything else is as
// the agent got it. res itself is never touched: what the client receives
// is not capture's to change.
func capturedResult(res *mcp.CallToolResult) ([]byte, error) {
	cp := *res
	cp.Content = slices.Clone(res.Content)

	for i, c := range res.Content {
		if _, ok := c.(*mcp.TextContent); ok {
			continue
		}

		b, err := json.Marshal(c)

		if err != nil {
			return nil, fmt.Errorf("encode a %T content block", c)
		}

		var block struct {
			Type string `json:"type"`
		}

		if err := json.Unmarshal(b, &block); err != nil {
			return nil, fmt.Errorf("read the type of a %T content block", c)
		}

		cp.Content[i] = &mcp.TextContent{Text: fmt.Sprintf("[%s content block, %d bytes]", block.Type, len(b))}
	}

	b, err := json.Marshal(&cp)

	if err != nil {
		return nil, fmt.Errorf("encode the result of type %T", res)
	}

	return b, nil
}
