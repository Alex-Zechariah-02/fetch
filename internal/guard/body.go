// Request body checks before the handler: no body where none is declared,
// the size ceiling on declared and read length, exactly one JSON media type,
// a bounded unambiguous JSON document, and the operation's schema.

package guard

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Bounds of a decoded JSON document, as the gateway applies them, so a body
// either protected setup admits the other admits too.
const (
	maxDepth        = 16
	maxValues       = 4096
	maxNumberLength = 32
	maxExponent     = 3
	// MaxBody is the global ceiling, in bytes, over every operation's own:
	// the demo gateway's max_body_bytes.
	MaxBody = 16384
)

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
	if !JSONMedia(r.Header.Values("Content-Type")) {
		return &refusal{http.StatusUnsupportedMediaType, codeMediaType, "media_type", stageBody}
	}
	if !identityEncoding(r.Header.Values("Content-Encoding")) {
		return &refusal{http.StatusUnsupportedMediaType, codeMediaType, "content_encoding", stageBody}
	}
	document, reason := decodeJSON(body)
	if reason != "" {
		return &refusal{http.StatusBadRequest, codeBadRequest, reason, stageBody}
	}
	if rule.schema.Validate(document) != nil {
		return &refusal{http.StatusBadRequest, codeBadRequest, "schema_mismatch", stageValidation}
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	r.TransferEncoding = nil
	return nil
}

// JSONMedia accepts exactly one Content-Type field naming application/json,
// optionally with charset=utf-8.
// Two fields or another parameter would leave the body's media type ambiguous.
func JSONMedia(fields []string) bool {
	if len(fields) != 1 {
		return false
	}
	// The two spellings every client sends are accepted without parsing.
	if fields[0] == "application/json" || fields[0] == "application/json; charset=utf-8" {
		return true
	}
	media, parameters, err := mime.ParseMediaType(fields[0])
	if err != nil || media != "application/json" {
		return false
	}
	for name, value := range parameters {
		if name != "charset" || !strings.EqualFold(value, "utf-8") {
			return false
		}
	}
	return true
}

func identityEncoding(fields []string) bool {
	if len(fields) == 0 {
		return true
	}
	return len(fields) == 1 && strings.EqualFold(strings.TrimSpace(fields[0]), "identity")
}

// decodeJSON decodes exactly one JSON value into the form the schema library
// validates. It refuses invalid UTF-8, lone surrogate escapes, repeated
// member names, trailing data, nesting deeper than maxDepth, more than
// maxValues values and long number literals: encoding/json alone would keep
// the last repeated member and replace bad text, so the check and the
// handler could read different documents. It returns the refusal reason.
func decodeJSON(data []byte) (any, string) {
	if !utf8.Valid(data) || LoneSurrogate(data) {
		return nil, "invalid_encoding"
	}
	type containerKind int
	const (
		object containerKind = iota
		array
	)
	type containerPhase int
	const (
		expectName containerPhase = iota
		expectValue
	)
	type container struct {
		kind    containerKind
		phase   containerPhase
		members map[string]any
		items   []any
		name    string
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	stack := make([]container, 0, maxDepth)
	values := 0
	for {
		token, err := decoder.Token()
		if err != nil {
			return nil, "malformed_json"
		}
		var top *container
		if len(stack) > 0 {
			top = &stack[len(stack)-1]
		}
		if delim, isDelim := token.(json.Delim); top != nil && top.kind == object && top.phase == expectName && (!isDelim || delim != '}') {
			name, ok := token.(string)
			if !ok {
				return nil, "malformed_json"
			}
			if _, exists := top.members[name]; exists {
				return nil, "duplicate_member"
			}
			top.name, top.phase = name, expectValue
			continue
		}
		values++
		var value any
		switch t := token.(type) {
		case json.Delim:
			if t == '{' || t == '[' {
				if values > maxValues || len(stack) == maxDepth {
					return nil, "limit_exceeded"
				}
				opened := container{kind: array, phase: expectValue, items: []any{}}
				if t == '{' {
					opened.kind = object
					opened.phase = expectName
					opened.members = map[string]any{}
				}
				stack = append(stack, opened)
				continue
			}
			values-- // a closing delimiter is not a new value
			closed := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			switch closed.kind {
			case object:
				value = closed.members
			case array:
				value = closed.items
			}
		case json.Number:
			if values > maxValues {
				return nil, "limit_exceeded"
			}
			if !boundedNumber(t) {
				return nil, "number_not_comparable"
			}
			value = t
		default:
			if values > maxValues {
				return nil, "limit_exceeded"
			}
			value = t
		}
		if len(stack) == 0 {
			if _, err := decoder.Token(); err != io.EOF {
				return nil, "trailing_data"
			}
			return value, ""
		}
		parent := &stack[len(stack)-1]
		switch parent.kind {
		case object:
			parent.members[parent.name] = value
			parent.phase = expectName
		case array:
			parent.items = append(parent.items, value)
		}
	}
}

// boundedNumber accepts number literals the schema library compares cheaply.
func boundedNumber(number json.Number) bool {
	literal := string(number)
	if len(literal) > maxNumberLength {
		return false
	}
	_, exponent, found := strings.Cut(strings.ToLower(literal), "e")
	return !found || len(strings.TrimLeft(exponent, "+-")) <= maxExponent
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
