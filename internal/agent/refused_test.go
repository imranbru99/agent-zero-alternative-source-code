package agent

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

// Some services repeat the key or the question in their error text.
func TestRefusedAnswerStaysPrivate(t *testing.T) {
	var log bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(old)
	for body, want := range map[string]string{
		`{"error":{"message":"Incorrect key sk-secret-1 for: my private question","type":"invalid_request_error","code":"invalid_api_key"}}`: "invalid_api_key",
		`{"error":{"message":"sk-secret-1","type":"server_error","code":null}}`:                                                              "server_error",
		`{"error":{"code":"sk-secret-1"}}`: "unknown",
		`{"error":"sk-secret-1"}`:          "unknown",
		`<h1>sk-secret-1 private</h1>`:     "unknown",
		``:                                 "unknown",
	} {
		log.Reset()
		err := refused(401, []byte(body))
		all := err.Error() + log.String()
		if strings.Contains(all, "secret") || strings.Contains(all, "private") || !strings.Contains(err.Error(), "model returned 401") {
			t.Errorf("%s became %q", body, all)
		}
		if kind([]byte(body)) != want || !strings.Contains(all, want) {
			t.Errorf("%s: the type %q is missing in %q", body, want, all)
		}
	}
}
