package platform

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"testing"
	"time"
)

func TestPassword(t *testing.T) {
	h := HashPassword("correct horse")
	if !CheckPassword(h, "correct horse") || CheckPassword(h, "wrong") || CheckPassword("", "") {
		t.Fatal("password check is wrong")
	}
}

func TestSeal(t *testing.T) {
	a := &App{Cfg: Config{Secret: "one"}}
	s := a.Seal("token")
	if s == "token" || a.Open(s) != "token" {
		t.Fatal("round trip failed")
	}
	if (&App{Cfg: Config{Secret: "two"}}).Open(s) != "" {
		t.Fatal("opened with another key")
	}
}

func TestStripeSignature(t *testing.T) {
	now, body := time.Now(), []byte(`{"a":1}`)
	sign := func(at time.Time) string {
		m := hmac.New(sha256.New, []byte("s"))
		fmt.Fprintf(m, "%d.%s", at.Unix(), body)
		return fmt.Sprintf("t=%d,v1=%s", at.Unix(), hex.EncodeToString(m.Sum(nil)))
	}
	if !validStripeSignature("s", sign(now), body, now) {
		t.Error("valid signature refused")
	}
	if validStripeSignature("s", sign(now.Add(-time.Hour)), body, now) || validStripeSignature("x", sign(now), body, now) || validStripeSignature("", sign(now), body, now) {
		t.Error("invalid signature accepted")
	}
}

func TestCSVSafe(t *testing.T) {
	if csvSafe("=1+1") != "'=1+1" || csvSafe("-5") != "-5" || csvSafe(" =1+1") != "' =1+1" || csvSafe("＝1+1") != "'＝1+1" || csvSafe("text") != "text" {
		t.Error("formula escaping is wrong")
	}
}

func TestMarkdown(t *testing.T) {
	for in, want := range map[string]string{
		"## Hi\n- **a**":               "<h4>Hi</h4><ul><li><b>a</b></li></ul>",
		"<script>x</script>":           "<p>&lt;script&gt;x&lt;/script&gt;</p>",
		"[a](javascript:x)":            "<p>[a](javascript:x)</p>",
		`[a](https://x.co/"onclick=1)`: `<p><a href="https://x.co/&#34;onclick=1" rel="noopener nofollow">a</a></p>`,
		"Source: https://x.co/a.":      `<p>Source: <a href="https://x.co/a" rel="noopener nofollow">https://x.co/a</a>.</p>`,
	} {
		if got := string(Markdown(in)); got != want {
			t.Errorf("%q\n got %s\nwant %s", in, got, want)
		}
	}
}

func TestHostChanged(t *testing.T) {
	rs := &Resource{Fields: []Field{{Name: "name", Type: "text"}, {Name: "base", Type: "url"}}}
	old := Row{"name": "a", "base": "https://one.test"}
	if rs.hostChanged(nil, Row{"base": "https://two.test"}) || rs.hostChanged(old, Row{"name": "b", "base": "https://one.test"}) || !rs.hostChanged(old, Row{"name": "a", "base": "https://two.test"}) {
		t.Error("address changes are not detected")
	}
}

func TestPublic(t *testing.T) {
	rs := &Resource{Fields: []Field{{Name: "name"}, {Name: "auth", Type: "secret"}}}
	r := rs.Public(Row{"id": int64(1), "name": "a", "auth": "sealed", "token": "x", "workspace_id": int64(1)})
	if r["token"] != nil || r["workspace_id"] != nil || r["auth"] != "stored" || r["name"] != "a" || r["id"] != int64(1) {
		t.Error(r)
	}
}

func TestChanged(t *testing.T) {
	d, err := OpenDB(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec("CREATE TABLE things(id INTEGER PRIMARY KEY, mark TEXT NOT NULL DEFAULT '')"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Insert("things", Row{"id": 7}); err != nil {
		t.Fatal(err)
	}
	for i, want := range []int64{1, 0} { // the second run must find nothing to do
		if n, err := d.Changed("UPDATE things SET mark='a' WHERE id=7 AND mark<>'a'"); err != nil || n != want {
			t.Errorf("run %d: %d, %v", i+1, n, err)
		}
	}
}

func TestSpend(t *testing.T) {
	d, err := OpenDB(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec("CREATE TABLE workspaces(id INTEGER PRIMARY KEY, plan TEXT, plan_until INTEGER, status TEXT); CREATE TABLE usage(workspace_id INTEGER, metric TEXT, month TEXT, n INTEGER, PRIMARY KEY(workspace_id,metric,month)); INSERT INTO workspaces VALUES(1,'free',0,'active')"); err != nil {
		t.Fatal(err)
	}
	a := &App{DB: d, Brand: Brand{Plans: []Plan{{Key: "free", Limits: map[string]int64{"runs": 5}}}, Metrics: map[string]string{"runs": "runs"}}}
	res := make(chan error, 40)
	for range 40 {
		go func() { res <- a.Spend(1, "runs", 1) }()
	}
	ok := 0
	for range 40 {
		if <-res == nil {
			ok++
		}
	}
	if ok != 5 || a.Used(1, "runs") != 5 {
		t.Errorf("%d accepted, %d counted", ok, a.Used(1, "runs"))
	}
}
