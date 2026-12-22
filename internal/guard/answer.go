// Refusal answers in the services' error form, {"error", "message"}, with
// the gateway's codes and the same security headers as every service answer.
// Each body is encoded once at start, so a refusal costs one write.

package guard

import (
	"encoding/json"
	"net/http"
)

// Refusal is a refusal code with the message that explains it to the person
// using the shop.
type Refusal struct{ Code, Message string }

// The refusals that the guard and the services both give, with one text
// whichever of them refuses.
var (
	NotFound        = Refusal{"not_found", "That resource was not found."}
	Unauthenticated = Refusal{"unauthenticated", "A valid signed-in account is required."}
	TooLarge        = Refusal{"payload_too_large", "The request body is too large."}
	MediaType       = Refusal{"unsupported_media_type", "Send a JSON request body."}
)

// code is one refusal code and its answer body, encoded once at start. The
// codes below are the whole set, so no refusal can be sent without a body.
type code struct {
	name string
	body []byte
}

func newCode(r Refusal) code {
	data, err := json.Marshal(map[string]string{"error": r.Code, "message": r.Message})
	if err != nil {
		panic(err) // two strings always encode
	}
	return code{r.Code, append(data, '\n')}
}

// Each code with the message that explains it to the person using the shop.
var (
	codeBadRequest      = newCode(Refusal{"bad_request", "The request is not valid for this operation."})
	codeNotFound        = newCode(NotFound)
	codeMethod          = newCode(Refusal{"method_not_allowed", "This method is not allowed here."})
	codeUnauthenticated = newCode(Unauthenticated)
	codeForbidden       = newCode(Refusal{"forbidden", "Your account may not use this operation."})
	codeBlocked         = newCode(Refusal{"account_blocked", "This account is blocked."})
	codeRateLimited     = newCode(Refusal{"rate_limited", "Too many requests. Wait a moment and try again."})
	codeTooLarge        = newCode(TooLarge)
	codeMediaType       = newCode(MediaType)
	codeUnavailable     = newCode(Refusal{"gateway_unavailable", "The service cannot take this request right now. Try again later."})
	codeOverloaded      = newCode(Refusal{"overloaded", "The service is busy. Try again in a moment."})
)

// JSONHeaders sets the headers of every JSON answer, refusal or service
// answer: the media type, no caching and no content sniffing.
func JSONHeaders(header http.Header) {
	header.Set("Content-Type", "application/json")
	header.Set("Cache-Control", "no-store")
	header.Set("X-Content-Type-Options", "nosniff")
}

// answer writes the refusal of code. A 503 tells the client when to try
// again (RFC 9110 section 10.2.3), unless the caller set a longer wait.
func answer(w http.ResponseWriter, status int, c code) {
	header := w.Header()
	JSONHeaders(header)
	if status == http.StatusServiceUnavailable && header.Get("Retry-After") == "" {
		header.Set("Retry-After", "1")
	}
	w.WriteHeader(status)
	if _, err := w.Write(c.body); err != nil {
		panic(http.ErrAbortHandler)
	}
}
