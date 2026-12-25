package platform

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/smtp"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Config is read from the environment.
type Config struct {
	Addr, DataDir, BaseURL, Secret           string
	SMTPHost, SMTPPort, SMTPUser, SMTPPass   string
	MailFrom, StripeKey, StripeWebhookSecret string
	LLMBase, LLMKey, LLMModel                string
	AllowPrivateNet, TrustProxy, Demo        bool
}

// LoadConfig reads the environment and creates a persistent secret when none is set.
func LoadConfig() (Config, error) {
	env := func(k, d string) string {
		if v := os.Getenv(k); v != "" {
			return v
		}
		return d
	}
	c := Config{
		Addr: env("ADDR", "127.0.0.1:8080"), DataDir: env("DATA_DIR", "data"), Secret: os.Getenv("SECRET_KEY"),
		SMTPHost: os.Getenv("SMTP_HOST"), SMTPPort: env("SMTP_PORT", "587"), SMTPUser: os.Getenv("SMTP_USER"), SMTPPass: os.Getenv("SMTP_PASS"),
		MailFrom: env("MAIL_FROM", "noreply@localhost"), StripeKey: os.Getenv("STRIPE_SECRET_KEY"), StripeWebhookSecret: os.Getenv("STRIPE_WEBHOOK_SECRET"),
		LLMBase: os.Getenv("LLM_BASE_URL"), LLMKey: os.Getenv("LLM_API_KEY"), LLMModel: os.Getenv("LLM_MODEL"),
		AllowPrivateNet: os.Getenv("ALLOW_PRIVATE_NETWORK") == "true", TrustProxy: os.Getenv("TRUST_PROXY") == "true",
	}
	c.BaseURL = strings.TrimRight(env("BASE_URL", "http://"+c.Addr), "/")
	if err := os.MkdirAll(c.DataDir, 0o700); err != nil {
		return c, err
	}
	if c.Secret == "" {
		p := filepath.Join(c.DataDir, "secret.key")
		b, err := os.ReadFile(p)
		if errors.Is(err, os.ErrNotExist) {
			b = []byte(Token(32))
			err = os.WriteFile(p, b, 0o600)
		}
		if err != nil {
			return c, err
		}
		c.Secret = string(b)
	}
	return c, nil
}

// Feature is one capability shown on the public site.
type Feature struct{ Icon, Title, Text string }

// QA is one question and answer pair.
type QA struct{ Q, A string }

// Plan is a price tier. A limit of -1 means unlimited.
type Plan struct {
	Key, Name, Blurb string
	Price            int64
	Limits           map[string]int64
	Perks            []string
}

// NavItem is a link in the user panel.
type NavItem struct{ Href, Label, Icon, Min string }

// Brand describes the product to the shared pages.
type Brand struct {
	Name, Tagline, Description, Repo, Mark string
	Features                               []Feature
	FAQ                                    []QA
	Plans                                  []Plan
	Nav                                    []NavItem
	Metrics                                map[string]string // metered metric -> label
	About                                  []string
	DocsIntro                              string
	Post                                   Post // the first entry of the demo blog
}

// Post is a blog entry. Its paragraphs are separated by empty lines.
type Post struct{ Title, Summary, Body string }

// App is the running server.
type App struct {
	Cfg       Config
	DB        *DB
	Brand     Brand
	Mux       *http.ServeMux
	Hub       *Hub
	Resources []*Resource
	// Dashboard renders the first page of the panel.
	Dashboard func(*Ctx) (string, Row, error)
	// Starter adds the first records to a new workspace.
	Starter func(ws, owner int64) error
	tmpl    map[string]*template.Template
	web     fs.FS
	limit   *limiter
	started time.Time
}

// New builds the server and its shared routes.
func New(cfg Config, brand Brand, web fs.FS) (*App, error) {
	db, err := OpenDB(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	if _, err = db.Exec(schema); err != nil {
		return nil, err
	}
	a := &App{Cfg: cfg, DB: db, Brand: brand, Mux: http.NewServeMux(), Hub: newHub(), web: web, limit: &limiter{m: map[string][]time.Time{}}, started: time.Now()}
	if err = a.loadTemplates(); err != nil {
		return nil, err
	}
	a.publicRoutes()
	a.authRoutes()
	a.panelRoutes()
	a.billingRoutes()
	a.adminRoutes()
	return a, nil
}

// Handler returns the full middleware chain.
func (a *App) Handler() http.Handler {
	cop := http.NewCrossOriginProtection()
	cop.AddInsecureBypassPattern("POST /webhooks/")
	cop.AddInsecureBypassPattern("/api/v1/")
	return Patient(a.recoverer(headers(cop.Handler(http.MaxBytesHandler(a.Mux, 6<<20)))))
}

func headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'self' https://checkout.stripe.com")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		next.ServeHTTP(w, r)
	})
}

func (a *App) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				slog.Error("panic", "path", r.URL.Path, "value", v)
				http.Error(w, "Something went wrong.", 500)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// Every runs fn on an interval until ctx ends.
func (a *App) Every(ctx context.Context, d time.Duration, fn func(context.Context)) {
	go func() {
		t := time.NewTicker(d)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				func() {
					defer func() {
						if v := recover(); v != nil {
							slog.Error("background task", "value", v)
						}
					}()
					fn(ctx)
				}()
			}
		}
	}()
}

// Token returns n random bytes as hex.
func Token(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Hash returns the sha256 of s as hex.
func Hash(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

func (a *App) gcm() cipher.AEAD {
	k := sha256.Sum256([]byte("seal:" + a.Cfg.Secret))
	b, _ := aes.NewCipher(k[:])
	g, _ := cipher.NewGCM(b)
	return g
}

// Seal encrypts a secret for storage.
func (a *App) Seal(s string) string {
	if s == "" {
		return ""
	}
	g := a.gcm()
	n := make([]byte, g.NonceSize())
	_, _ = rand.Read(n)
	return base64.StdEncoding.EncodeToString(g.Seal(n, n, []byte(s), nil))
}

// Open decrypts a sealed secret.
func (a *App) Open(s string) string {
	b, err := base64.StdEncoding.DecodeString(s)
	g := a.gcm()
	if err != nil || len(b) < g.NonceSize() {
		return ""
	}
	p, err := g.Open(nil, b[:g.NonceSize()], b[g.NonceSize():], nil)
	if err != nil {
		return ""
	}
	return string(p)
}

// Setting reads a platform setting.
func (a *App) Setting(k, def string) string {
	r, _ := a.DB.One("SELECT v FROM settings WHERE k=?", k)
	if r == nil {
		return def
	}
	return r.S("v")
}

// SetSetting stores a platform setting.
func (a *App) SetSetting(k, v string) error {
	_, err := a.DB.Run("INSERT INTO settings(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v", k, v)
	return err
}

// Mail records a message and sends it when SMTP is configured.
func (a *App) Mail(to, subject, body string) {
	status := "stored"
	if a.Cfg.SMTPHost != "" {
		status = "sending"
	}
	id, err := a.DB.Insert("emails", Row{"recipient": to, "subject": subject, "body": body, "status": status, "created_at": Now()})
	if err != nil || a.Cfg.SMTPHost == "" {
		return
	}
	go func() {
		clean := strings.NewReplacer("\r", "", "\n", "")
		var auth smtp.Auth
		if a.Cfg.SMTPUser != "" {
			auth = smtp.PlainAuth("", a.Cfg.SMTPUser, a.Cfg.SMTPPass, a.Cfg.SMTPHost)
		}
		text := strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\n", "\r\n")
		msg := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n%s", a.Cfg.MailFrom, clean.Replace(to), mime.QEncoding.Encode("utf-8", clean.Replace(subject)), time.Now().Format(time.RFC1123Z), text)
		st, e := "sent", ""
		done := make(chan error, 1)
		go func() {
			done <- smtp.SendMail(net.JoinHostPort(a.Cfg.SMTPHost, a.Cfg.SMTPPort), auth, a.Cfg.MailFrom, []string{clean.Replace(to)}, []byte(msg))
		}()
		select {
		case err := <-done:
			if err != nil {
				st, e = "failed", err.Error()
			}
		case <-time.After(time.Minute):
			st, e = "failed", "the mail server did not finish within a minute"
		}
		_, _ = a.DB.Run("UPDATE emails SET status=?,error=? WHERE id=?", st, e, id)
	}()
}

// Notify adds an in-app notification and pushes it live.
func (a *App) Notify(userID int64, title, href string) {
	_, _ = a.DB.Insert("notifications", Row{"user_id": userID, "title": title, "href": href, "created_at": Now()})
	a.Hub.Publish(fmt.Sprintf("user:%d", userID), "notification", Row{"title": title, "href": href})
}

// NotifyWorkspace notifies the members of a workspace who hold at least the given role.
func (a *App) NotifyWorkspace(ws int64, min, title, href string) {
	rs, _ := a.DB.All("SELECT user_id,role FROM members WHERE workspace_id=?", ws)
	for _, r := range rs {
		if rank[r.S("role")] >= rank[min] {
			a.Notify(r.I("user_id"), title, href)
		}
	}
}

// PlanOf returns the active plan of a workspace.
func (a *App) PlanOf(ws Row) Plan {
	key := ws.S("plan")
	if u := ws.I("plan_until"); u > 0 && u < Now() {
		key = a.Brand.Plans[0].Key
	}
	for _, p := range a.Brand.Plans {
		if p.Key == key {
			return p
		}
	}
	return a.Brand.Plans[0]
}

func month() string { return time.Now().UTC().Format("2006-01") }

// Meter adds to a monthly counter.
func (a *App) Meter(ws int64, metric string, n int64) {
	_, _ = a.DB.Run("INSERT INTO usage(workspace_id,metric,month,n) VALUES(?,?,?,?) ON CONFLICT(workspace_id,metric,month) DO UPDATE SET n=n+excluded.n", ws, metric, month(), n)
}

// Used returns this month's counter.
func (a *App) Used(ws int64, metric string) int64 {
	return a.DB.Int("SELECT n FROM usage WHERE workspace_id=? AND metric=? AND month=?", ws, metric, month())
}

// CheckQuota fails when the monthly allowance is spent.
func (a *App) CheckQuota(ws int64, metric string) error {
	w, err := a.DB.One("SELECT * FROM workspaces WHERE id=?", ws)
	if err != nil || w == nil {
		return errors.New("workspace not found")
	}
	if w.S("status") != "active" {
		return UserError("This workspace is suspended.")
	}
	lim, ok := a.PlanOf(w).Limits[metric]
	if ok && lim >= 0 && a.Used(ws, metric) >= lim {
		return UserError(fmt.Sprintf("Your plan includes %d %s per month and they are used up. Upgrade to continue.", lim, a.Brand.Metrics[metric]))
	}
	return nil
}

// Spend checks the monthly allowance and counts n in one statement, so that a burst cannot exceed the plan.
func (a *App) Spend(ws int64, metric string, n int64) error {
	if err := a.CheckQuota(ws, metric); err != nil {
		return err
	}
	w, err := a.DB.One("SELECT * FROM workspaces WHERE id=?", ws)
	if err != nil {
		return err
	}
	lim, ok := a.PlanOf(w).Limits[metric]
	if !ok || lim < 0 {
		a.Meter(ws, metric, n)
		return nil
	}
	done, err := a.DB.Changed("INSERT INTO usage(workspace_id,metric,month,n) SELECT ?1,?2,?3,?4 WHERE ?4<=?5 ON CONFLICT(workspace_id,metric,month) DO UPDATE SET n=n+excluded.n WHERE n+excluded.n<=?5", ws, metric, month(), n, lim)
	if err == nil && done == 0 {
		err = UserError(fmt.Sprintf("Your plan includes %d %s per month and they are used up. Upgrade to continue.", lim, a.Brand.Metrics[metric]))
	}
	return err
}

// UserError is safe to show to the person using the app.
type UserError string

func (e UserError) Error() string { return string(e) }

// Hub fans live events out to open browser tabs.
type Hub struct {
	mu   sync.RWMutex
	subs map[string]map[chan []byte]bool
}

func newHub() *Hub { return &Hub{subs: map[string]map[chan []byte]bool{}} }

// Publish sends an event to every subscriber of a topic.
func (h *Hub) Publish(topic, event string, data any) {
	b, err := json.Marshal(data)
	if err != nil {
		return
	}
	msg := []byte("event: " + event + "\ndata: " + string(b) + "\n\n")
	h.mu.RLock()
	defer h.mu.RUnlock()
	for ch := range h.subs[topic] {
		select {
		case ch <- msg:
		default:
		}
	}
}

// Stream holds an event-stream response open for a set of topics.
func (h *Hub) Stream(w http.ResponseWriter, r *http.Request, topics ...string) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", 500)
		return
	}
	ch := make(chan []byte, 64)
	h.mu.Lock()
	for _, t := range topics {
		if h.subs[t] == nil {
			h.subs[t] = map[chan []byte]bool{}
		}
		h.subs[t][ch] = true
	}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		for _, t := range topics {
			delete(h.subs[t], ch)
			if len(h.subs[t]) == 0 {
				delete(h.subs, t)
			}
		}
		h.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	_, _ = w.Write([]byte(": open\n\n"))
	fl.Flush()
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case m := <-ch:
			if _, err := w.Write(m); err != nil {
				return
			}
			fl.Flush()
		case <-ping.C:
			_, _ = w.Write([]byte(": ping\n\n"))
			fl.Flush()
		}
	}
}

type limiter struct {
	mu sync.Mutex
	m  map[string][]time.Time
}

func (l *limiter) allow(key string, n int, per time.Duration) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.m) > 20000 {
		l.m = map[string][]time.Time{}
	}
	cut, keep := time.Now().Add(-per), []time.Time{}
	for _, t := range l.m[key] {
		if t.After(cut) {
			keep = append(keep, t)
		}
	}
	if len(keep) >= n {
		l.m[key] = keep
		return false
	}
	l.m[key] = append(keep, time.Now())
	return true
}

// Allow counts a request under key and reports whether it stays within n per period.
func (a *App) Allow(key string, n int, per time.Duration) bool { return a.limit.allow(key, n, per) }
