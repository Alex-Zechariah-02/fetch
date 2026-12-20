// Request body checks before the handler: no body where none is declared,
// the size ceiling on declared and read length, exactly one JSON media type,
// a bounded unambiguous JSON document, and the operation's schema.

package guard

import (
	"bytes"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/Alex-Zechariah-02/apiward/policy"
)

// MaxBody is the global ceiling, in bytes, over every operation's own:
// the demo gateway's max_body_bytes.
const MaxBody = 16384

// refusal is a request refused by a body check: status, code and the reason
// the security log keeps.
type refusal struct {
	status int
	code   code
	reason string
	stage  stage // the stage of a refusal after the body was read
}

// bufferBody reads a declared request body within the global ceiling,
// before an in-flight slot is taken; readBody gives the handler the bytes.
// It returns nil when no body was declared.
func bufferBody(r *http.Request) ([]byte, *refusal) {
	if r.ContentLength == 0 && len(r.TransferEncoding) == 0 {
		return nil, nil
	}
	tooLarge := &refusal{http.StatusRequestEntityTooLarge, codeTooLarge, "too_large", stageBody}
	if r.ContentLength > MaxBody {
		return nil, tooLarge
	}
	if r.Body == nil {
		return nil, &refusal{http.StatusBadRequest, codeBadRequest, "read_failed", stageBody}
	}
	// A declared length sizes the buffer once; an undeclared one grows to the limit at most.
	const initialBody = 512
	buffer := bytes.NewBuffer(make([]byte, 0, max(r.ContentLength, initialBody)))
	if _, err := buffer.ReadFrom(io.LimitReader(r.Body, MaxBody+1)); err != nil {
		return nil, &refusal{http.StatusBadRequest, codeBadRequest, "read_failed", stageBody}
	}
	body := buffer.Bytes()
	if int64(len(body)) > MaxBody {
		return nil, tooLarge
	}
	if body == nil {
		body = []byte{}
	}
	return body, nil
}

// readBody enforces the rule's body declaration on the bytes bufferBody read
// and replaces the request body with them, so the handler reads exactly what
// was checked.
func readBody(r *http.Request, body []byte, rule *rule) *refusal {
	if rule.Schema == nil {
		// No schema is declared, so a body would reach the handler unchecked.
		if body != nil {
			return &refusal{http.StatusBadRequest, codeBadRequest, "unexpected_body", stageBody}
		}
		return nil
	}
	// An operation's own cap never widens the global body ceiling.
	limit := int64(min(rule.MaxBytes, MaxBody))
	if int64(len(body)) > limit {
		return &refusal{http.StatusRequestEntityTooLarge, codeTooLarge, "too_large", stageBody}
	}
	if !policy.IsJSONMedia(r.Header.Values("Content-Type")) {
		return &refusal{http.StatusUnsupportedMediaType, codeMediaType, "media_type", stageBody}
	}
	if !identityEncoding(r.Header.Values("Content-Encoding")) {
		return &refusal{http.StatusUnsupportedMediaType, codeMediaType, "content_encoding", stageBody}
	}
	document, reason := policy.DecodeJSON(body)
	if reason != "" {
		return &refusal{http.StatusBadRequest, codeBadRequest, reason, stageBody}
	}
	// The gateway refuses a checked field named in Connection, and Fetch declares no header schemas.
	if policy.Nominated(r.Header, nil, true) {
		return &refusal{http.StatusBadRequest, codeBadRequest, "connection_nominated", stageValidation}
	}
	if rule.schema.Validate(document) != nil {
		return &refusal{http.StatusBadRequest, codeBadRequest, "schema_mismatch", stageValidation}
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	r.TransferEncoding = nil
	return nil
}

func identityEncoding(fields []string) bool {
	if len(fields) == 0 {
		return true
	}
	return len(fields) == 1 && strings.EqualFold(strings.TrimSpace(fields[0]), "identity")
}

// LoneSurrogate reports a \u escape of a UTF-16 surrogate that is not part of
// a high-low pair: valid JSON syntax that encodes no character, which
// decoders replace, keep or refuse differently.
func LoneSurrogate(data []byte) bool {
	surrogate := func(i int) (rune, bool) {
		if i+6 > len(data) || data[i] != '\\' || data[i+1] != 'u' {
			return 0, false
		}
		code, err := strconv.ParseUint(string(data[i+2:i+6]), 16, 16)
		return rune(code), err == nil && code >= 0xd800 && code <= 0xdfff
	}
	for i := 0; i < len(data); i++ {
		if data[i] != '\\' {
			continue
		}
		code, found := surrogate(i)
		switch {
		case !found:
			i++ // skip the escaped character, which may be a backslash
		case code >= 0xdc00:
			return true
		default:
			low, ok := surrogate(i + 6)
			if !ok || low < 0xdc00 {
				return true
			}
			i += 11
		}
	}
	return false
}
