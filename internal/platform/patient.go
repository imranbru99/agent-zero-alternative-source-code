package platform

import (
	"io"
	"net/http"
	"time"
)

// Limits for the arrival of a request body. Without them a sender that stops
// halfway keeps its connection open for as long as it likes.
var (
	bodyPause = 30 * time.Second // without any progress
	bodyTotal = 5 * time.Minute  // for the whole body
)

// Patient closes the connection of senders that stall. Work that starts after
// the body has arrived is not limited.
func Patient(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil && r.Body != http.NoBody {
			b := &slowBody{ReadCloser: r.Body, rc: http.NewResponseController(w), end: time.Now().Add(bodyTotal)}
			b.wait() // also for handlers that answer without reading
			r.Body = b
		}
		next.ServeHTTP(w, r)
	})
}

type slowBody struct {
	io.ReadCloser
	rc  *http.ResponseController
	end time.Time
}

func (b *slowBody) wait() {
	t := time.Now().Add(bodyPause)
	if t.After(b.end) {
		t = b.end
	}
	_ = b.rc.SetReadDeadline(t)
}

func (b *slowBody) Read(p []byte) (int, error) {
	b.wait()
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF {
		_ = b.rc.SetReadDeadline(time.Time{})
	}
	return n, err
}
