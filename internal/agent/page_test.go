package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Some letters take more or fewer bytes in lower case. A page may hold any number of them before its body.
func TestPageWithLettersThatChangeLength(t *testing.T) {
	for _, l := range []string{"Ⱥ", "İ", "K", "ẞ", "\xff"} {
		for _, n := range []int{1, 60, 5000} {
			for _, tag := range []string{"<body>", "<BODY class=x>"} {
				got := Text("<title>T</title>" + strings.Repeat(l, n) + "before" + tag + "<p>inside</p></body>")
				if got != "T\ninside" {
					t.Fatalf("%d × %q: %.80q", n, l, got)
				}
			}
		}
	}
}

// Every request has its own client, so a connection that nobody uses any more has to close by itself.
func TestUnusedConnectionsClose(t *testing.T) {
	old := idleFor
	idleFor = 50 * time.Millisecond
	defer func() { idleFor = old }()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	defer s.Close()
	before := runtime.NumGoroutine()
	for i := 0; i < 40; i++ {
		if _, _, err := get(context.Background(), s.URL, true); err != nil {
			t.Fatal(err)
		}
	}
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if runtime.NumGoroutine() <= before+8 {
			return
		}
	}
	t.Fatalf("%d goroutines before, %d after", before, runtime.NumGoroutine())
}
