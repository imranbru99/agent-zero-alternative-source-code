package platform

import (
	"bufio"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A small mail server that keeps one message.
func mailServer(t *testing.T) (host, port string, got chan string) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	got = make(chan string, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		say := func(s string) { _, _ = c.Write([]byte(s + "\r\n")) }
		say("220 test")
		r, data, in := bufio.NewReader(c), "", false
		for {
			s, err := r.ReadString('\n')
			if err != nil {
				return
			}
			switch {
			case in && s == ".\r\n":
				in = false
				got <- data
				say("250 ok")
			case in:
				data += s
			case strings.HasPrefix(s, "DATA"):
				in = true
				say("354 go")
			case strings.HasPrefix(s, "QUIT"):
				say("221 bye")
				return
			default:
				say("250 ok")
			}
		}
	}()
	host, port, _ = net.SplitHostPort(l.Addr().String())
	return host, port, got
}

func TestMailHeaders(t *testing.T) {
	d, err := OpenDB(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec("CREATE TABLE IF NOT EXISTS emails(id INTEGER PRIMARY KEY, recipient TEXT, subject TEXT, body TEXT, status TEXT, error TEXT, created_at INTEGER)"); err != nil {
		t.Fatal(err)
	}
	host, port, got := mailServer(t)
	a := &App{DB: d, Cfg: Config{SMTPHost: host, SMTPPort: port, MailFrom: "app@example.com"}}
	a.Mail("ana@example.com", "Grüße aus Zürich\r\nBcc: other@example.com", "one\ntwo")
	select {
	case m := <-got:
		head, body, _ := strings.Cut(m, "\r\n\r\n")
		if !strings.Contains(head, "Subject: =?utf-8?q?") || strings.Contains(head, "\r\nBcc:") || !strings.Contains(head, "\r\nDate: ") || !strings.HasPrefix(body, "one\r\ntwo") {
			t.Errorf("%q", m)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("nothing arrived")
	}
}

// A key is never worth more than the person who created it.
func TestKeyFollowsItsCreator(t *testing.T) {
	d, err := OpenDB(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"CREATE TABLE IF NOT EXISTS users(id INTEGER PRIMARY KEY, status TEXT)", "CREATE TABLE IF NOT EXISTS workspaces(id INTEGER PRIMARY KEY, status TEXT)",
		"CREATE TABLE IF NOT EXISTS members(workspace_id INTEGER, user_id INTEGER, role TEXT)", "CREATE TABLE IF NOT EXISTS api_keys(id INTEGER PRIMARY KEY, workspace_id INTEGER, hash TEXT, role TEXT, created_by INTEGER, last_used INTEGER)",
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	run := func(q string, args ...any) {
		t.Helper()
		if _, err := d.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	run("PRAGMA foreign_keys=OFF")
	run("INSERT INTO users(id,status) VALUES(1,'active')")
	run("INSERT INTO workspaces(id,status) VALUES(1,'active')")
	run("INSERT INTO members(workspace_id,user_id,role) VALUES(1,1,'manager')")
	run("INSERT INTO api_keys(id,workspace_id,hash,role,created_by) VALUES(1,1,?,'editor',1)", Hash("k"))
	a := &App{DB: d, Mux: http.NewServeMux(), limit: &limiter{m: map[string][]time.Time{}}}
	a.API("GET /x", "viewer", func(c *Ctx) error { return c.JSON(200, Row{}) })
	try := func(name string, want int) {
		t.Helper()
		w, r := httptest.NewRecorder(), httptest.NewRequest("GET", "/x", nil)
		r.Header.Set("Authorization", "Bearer k")
		a.Mux.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("%s: %d, want %d", name, w.Code, want)
		}
	}
	try("manager", 200)
	run("UPDATE members SET role='viewer'")
	try("demoted", 401)
	run("UPDATE members SET role='editor'")
	try("editor", 200)
	run("UPDATE users SET status='suspended'")
	try("suspended", 401)
	run("UPDATE users SET status='active'")
	run("DELETE FROM members")
	try("removed", 401)
}
