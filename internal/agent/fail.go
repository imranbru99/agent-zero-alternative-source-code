package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"regexp"
)

// Failure is a problem with the model service. Its text can be shown to people:
// it never contains the address of the service or what the service answered.
type Failure struct {
	Status int
	text   string
	cause  error
}

func (f *Failure) Error() string { return f.text }

// Unwrap gives access to the cause, for example a cancelled request.
func (f *Failure) Unwrap() error { return f.cause }

// Passing reports whether the same request may work a little later.
func (f *Failure) Passing() bool {
	return f.Status == 429 || f.Status >= 500 || f.Status == 0 && !errors.Is(f.cause, errPrivate) && !errors.Is(f.cause, context.Canceled)
}

var errPrivate = errors.New("private and local addresses are blocked")

// unreachable describes a request that got no answer. The details go to the server log only.
func unreachable(err error) error {
	text := "the model service could not be reached"
	var ne net.Error
	switch {
	case errors.Is(err, context.Canceled):
		text = "the model request was stopped"
	case errors.Is(err, errPrivate):
		text = "the address of the model service is private, and this server does not allow private addresses"
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &ne) && ne.Timeout():
		text = "the model service did not answer in time"
	}
	if !errors.Is(err, context.Canceled) {
		slog.Warn("model request failed", "err", err)
	}
	return &Failure{text: text, cause: err}
}

// refused describes an answer that is not a success.
func refused(status int, body []byte) error {
	slog.Warn("model service refused the request", "status", status, "kind", kind(body))
	text := fmt.Sprintf("model returned %d", status)
	switch status {
	case 401, 403:
		text += ": the service refused the key"
	case 404:
		text += ": check the address and the model name"
	case 429:
		text += ": too many requests or no credit left"
	}
	return &Failure{Status: status, text: text}
}

// unreadable describes a success whose content does not have the expected form.
func unreadable() error {
	return &Failure{text: "the model returned an unreadable answer"}
}

// kind finds the short error type in a refused answer, for example "invalid_api_key".
// The rest of the answer is dropped, because some services repeat the key or the question in it.
func kind(body []byte) string {
	var a struct {
		Error struct{ Type, Code any }
	}
	if json.Unmarshal(body, &a) == nil {
		for _, v := range []any{a.Error.Code, a.Error.Type} {
			if s, ok := v.(string); ok && kindForm.MatchString(s) {
				return s
			}
		}
	}
	return "unknown"
}

var kindForm = regexp.MustCompile(`^[a-z]+(_[a-z]+){0,5}$`)
