package agent

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFailuresKeepDetailsPrivate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(401)
		_, _ = w.Write([]byte(`{"error":"key sk-secret of org-internal is not valid"}`))
	}))
	base := srv.URL
	host := strings.TrimPrefix(base, "http://")
	check := func(name string, err error, want string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", name, err)
			return
		}
		for _, s := range []string{"secret", "org-internal", host, "127.0.0.1"} {
			if strings.Contains(err.Error(), s) {
				t.Errorf("%s shows %q: %v", name, s, err)
			}
		}
	}
	try := func(name string, ctx context.Context, m Model, want string) error {
		t.Helper()
		_, _, err := m.Chat(ctx, []Message{{Role: "user", Content: "x"}}, nil)
		check(name, err, want)
		return err
	}
	m := Model{Base: base, Name: "m", Key: "k", AllowPrivate: true}
	var f *Failure
	if err := try("refused", context.Background(), m, "model returned 401"); !errors.As(err, &f) || f.Status != 401 {
		t.Error("the status is missing")
	} else if f.Passing() || !(&Failure{Status: 503}).Passing() {
		t.Error("a refused key does not pass, an overload does")
	}
	if err := try("private", context.Background(), Model{Base: base, Name: "m"}, "private"); !errors.As(err, &f) || f.Passing() {
		t.Error("a private address stays blocked")
	}
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	if err := try("stopped", stopped, m, "stopped"); !errors.Is(err, context.Canceled) {
		t.Error("the cause is lost")
	}
	srv.Close()
	if err := try("closed", context.Background(), m, "could not be reached"); !errors.As(err, &f) || !f.Passing() {
		t.Error("a missing connection may come back")
	}
}

func TestUnreadableAnswers(t *testing.T) {
	answer := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(answer)) }))
	defer srv.Close()
	m := Model{Base: srv.URL, Name: "x", AllowPrivate: true}
	for _, answer = range []string{"<html>secret page</html>", "{}", `{"choices":[]}`} {
		_, _, one := m.Chat(context.Background(), []Message{{Role: "user", Content: "hi"}}, nil)
		_, two := m.Stream(context.Background(), []Message{{Role: "user", Content: "hi"}}, func(string) {})
		for _, err := range []error{one, two} {
			var f *Failure
			if !errors.As(err, &f) || !f.Passing() || strings.Contains(err.Error(), "secret") {
				t.Errorf("%q: %v", answer, err)
			}
		}
	}
}
