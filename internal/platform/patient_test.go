package platform

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestStalledBodies(t *testing.T) {
	p, all := bodyPause, bodyTotal
	bodyPause, bodyTotal = 300*time.Millisecond, 1200*time.Millisecond
	defer func() { bodyPause, bodyTotal = p, all }()
	srv := httptest.NewServer(Patient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/unread" {
			return
		}
		b, err := io.ReadAll(r.Body)
		if err == nil { // slow work after a complete body is fine
			select {
			case <-r.Context().Done():
				err = r.Context().Err()
			case <-time.After(1500 * time.Millisecond):
			}
		}
		_, _ = fmt.Fprintf(w, "%d %v", len(b), err == nil)
	})))
	defer srv.Close()
	// send writes n pieces with pauses, promises size bytes and returns the answer and the time until the connection closes.
	send := func(path string, size, n int, pause time.Duration) (string, time.Duration) {
		c, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(8 * time.Second))
		at := time.Now()
		_, _ = fmt.Fprintf(c, "POST %s HTTP/1.1\r\nHost: x\r\nConnection: close\r\nContent-Length: %d\r\n\r\n", path, size)
		go func() {
			for range n {
				if _, err := c.Write([]byte("ab")); err != nil {
					return
				}
				time.Sleep(pause)
			}
		}()
		b, _ := io.ReadAll(bufio.NewReader(c))
		return string(b), time.Since(at)
	}
	if s, _ := send("/", 6, 3, 200*time.Millisecond); !strings.HasSuffix(s, "6 true") {
		t.Errorf("slow but steady: %q", s)
	}
	if s, d := send("/", 6, 1, 0); strings.HasSuffix(s, "true") || d > time.Second {
		t.Errorf("stalled: %q after %s", s, d)
	}
	if s, d := send("/", 1000, 100, 100*time.Millisecond); strings.HasSuffix(s, "true") || d > 3*time.Second {
		t.Errorf("one drop at a time: %q after %s", s, d)
	}
	if _, d := send("/unread", 6, 1, 0); d > 2*time.Second {
		t.Errorf("unread body kept the connection for %s", d)
	}
}
