package platform

import (
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

// Ctx is one request with its signed-in user and workspace.
type Ctx struct {
	W    http.ResponseWriter
	R    *http.Request
	App  *App
	User Row
	WS   Row
	Role string
	sess string
}

var rank = map[string]int{"": 0, "viewer": 1, "editor": 2, "manager": 3, "owner": 4}

// Roles lists workspace roles from the least to the most powerful.
var Roles = []string{"viewer", "editor", "manager", "owner"}

// Can reports whether the current role is at least min.
func (c *Ctx) Can(min string) bool { return rank[c.Role] >= rank[min] }

// WSID is the current workspace id.
func (c *Ctx) WSID() int64 { return c.WS.I("id") }

// UID is the current user id.
func (c *Ctx) UID() int64 { return c.User.I("id") }

// F reads a trimmed form value.
func (c *Ctx) F(k string) string { return strings.TrimSpace(c.R.FormValue(k)) }

// ID reads a numeric path value.
func (c *Ctx) ID(k string) int64 { n, _ := strconv.ParseInt(c.R.PathValue(k), 10, 64); return n }

// IP returns the client address.
func (c *Ctx) IP() string {
	if c.App.Cfg.TrustProxy {
		if p := strings.Split(c.R.Header.Get("X-Forwarded-For"), ","); strings.TrimSpace(p[len(p)-1]) != "" {
			return strings.TrimSpace(p[len(p)-1])
		}
	}
	h, _, err := net.SplitHostPort(c.R.RemoteAddr)
	if err != nil {
		return c.R.RemoteAddr
	}
	return h
}

// Audit records an action.
func (c *Ctx) Audit(action, detail string) {
	_, _ = c.App.DB.Insert("audit", Row{"workspace_id": c.WS.I("id"), "user_id": c.User.I("id"), "action": action, "detail": detail, "ip": c.IP(), "created_at": Now()})
}

// Go redirects with an optional message.
func (c *Ctx) Go(to, msg string) error { return c.flash(to, "ok", msg) }

// Fail redirects with an error message.
func (c *Ctx) Fail(to, msg string) error { return c.flash(to, "bad", msg) }

func (c *Ctx) flash(to, kind, msg string) error {
	if msg != "" {
		http.SetCookie(c.W, &http.Cookie{Name: "flash", Value: url.QueryEscape(kind + "|" + msg), Path: "/", MaxAge: 30, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	}
	http.Redirect(c.W, c.R, to, http.StatusSeeOther)
	return nil
}

// JSON writes a JSON response.
func (c *Ctx) JSON(code int, v any) error {
	c.W.Header().Set("Content-Type", "application/json; charset=utf-8")
	c.W.WriteHeader(code)
	return json.NewEncoder(c.W).Encode(v)
}

// ErrNotFound renders the 404 page.
var ErrNotFound = errors.New("not found")

// ErrForbidden renders the 403 page.
var ErrForbidden = errors.New("forbidden")

// Handler is a request handler that may fail.
type Handler func(*Ctx) error

func (a *App) ctx(w http.ResponseWriter, r *http.Request) *Ctx {
	c := &Ctx{W: w, R: r, App: a}
	ck, err := r.Cookie("sid")
	if err != nil {
		return c
	}
	s, _ := a.DB.One("SELECT s.workspace_id AS cur, u.* FROM sessions s JOIN users u ON u.id=s.user_id WHERE s.token=? AND s.expires_at>? AND u.status='active'", Hash(ck.Value), Now())
	if s == nil {
		return c
	}
	c.User, c.sess = s, Hash(ck.Value)
	m, _ := a.DB.One("SELECT m.role, w.* FROM members m JOIN workspaces w ON w.id=m.workspace_id WHERE m.user_id=? ORDER BY w.id=? DESC, w.id LIMIT 1", s.I("id"), s.I("cur"))
	if m != nil {
		c.Role, c.WS = m.S("role"), m
	}
	return c
}

func (a *App) serve(c *Ctx, h Handler) {
	err := h(c)
	if err == nil {
		return
	}
	var ue UserError
	switch {
	case errors.Is(err, ErrNotFound):
		c.errorPage(404, "Page not found", "The page or record does not exist, or it belongs to another workspace.")
	case errors.Is(err, ErrForbidden):
		c.errorPage(403, "Not allowed", "Your role does not include this action. Ask a workspace owner for access.")
	case errors.As(err, &ue):
		back := "/app"
		if u, e := url.Parse(c.R.Referer()); e == nil && u.Host == c.R.Host && u.Path != "" && c.R.Method == "POST" {
			back = u.Path
		} else if c.R.Method == "GET" {
			c.errorPage(422, "Unable to continue", ue.Error())
			return
		}
		_ = c.Fail(back, ue.Error())
	default:
		slog.Error("request failed", "method", c.R.Method, "path", c.R.URL.Path, "err", err)
		c.errorPage(500, "Something went wrong", "The error was logged. Please try again.")
	}
}

func (c *Ctx) errorPage(code int, title, text string) {
	c.W.WriteHeader(code)
	_ = c.Render("error", Row{"Title": title, "Text": text, "Code": code})
}

// Public registers a route that needs no sign-in.
func (a *App) Public(pattern string, h Handler) {
	a.Mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) { a.serve(a.ctx(w, r), h) })
}

// Member registers a panel route that needs at least the given workspace role.
func (a *App) Member(pattern, min string, h Handler) {
	a.Public(pattern, func(c *Ctx) error {
		if c.User == nil {
			http.Redirect(c.W, c.R, "/login?next="+url.QueryEscape(c.R.URL.Path), http.StatusSeeOther)
			return nil
		}
		if c.WS == nil {
			return c.errorNoWorkspace()
		}
		if !c.Can(min) {
			return ErrForbidden
		}
		if c.WS.S("status") != "active" && c.R.Method != "GET" && !strings.HasPrefix(c.R.URL.Path, "/app/tickets") {
			return UserError("This workspace is suspended. Open a support ticket to restore it.")
		}
		return h(c)
	})
}

func (c *Ctx) errorNoWorkspace() error {
	id, err := c.App.CreateWorkspace(c.User.S("name")+"'s workspace", c.UID())
	if err != nil {
		return err
	}
	_, _ = c.App.DB.Run("UPDATE sessions SET workspace_id=? WHERE token=?", id, c.sess)
	return c.Go("/app", "A new workspace was created for you.")
}

// Staff registers an administration route. role is "support" or "admin".
func (a *App) Staff(pattern, role string, h Handler) {
	a.Public(pattern, func(c *Ctx) error {
		if c.User == nil {
			http.Redirect(c.W, c.R, "/login?next="+url.QueryEscape(c.R.URL.Path), http.StatusSeeOther)
			return nil
		}
		pr := c.User.S("platform_role")
		if pr != "admin" && !(role == "support" && pr == "support") {
			return ErrForbidden
		}
		return h(c)
	})
}

func (a *App) loadTemplates() error {
	funcs := template.FuncMap{
		"icon": Icon, "md": Markdown, "money": Money, "ago": Ago, "date": func(n any) string { return stamp(n, "2 Jan 2006") }, "big": func(n any) string { v, _ := strconv.ParseInt(fmt.Sprint(n), 10, 64); return Big(v) }, "datetime": func(n any) string { return stamp(n, "2 Jan 2006 15:04") },
		"planname": func(key string) string {
			if p, ok := a.plan(key); ok {
				return p.Name
			}
			return key
		},
		"dict": func(kv ...any) map[string]any {
			m := map[string]any{}
			for i := 0; i+1 < len(kv); i += 2 {
				m[fmt.Sprint(kv[i])] = kv[i+1]
			}
			return m
		},
		"lines": func(s string) []string { return strings.Split(strings.ReplaceAll(s, "\r", ""), "\n") },
		"paras": func(s string) []string { return strings.Split(strings.ReplaceAll(s, "\r", ""), "\n\n") },
		"trunc": Trunc, "initials": initials, "lower": strings.ToLower, "upper": strings.ToUpper,
		"title": func(s string) string {
			s = strings.ReplaceAll(s, "_", " ")
			if s == "" {
				return s
			}
			return strings.ToUpper(s[:1]) + s[1:]
		},
		"pct": func(a, b int64) int64 {
			if b <= 0 {
				return 0
			}
			return min(100, a*100/b)
		},
		"bars": Bars, "json": func(v any) string { b, _ := json.Marshal(v); return string(b) },
		"get": func(r Row, k string) string { return r.S(k) }, "add": func(a, b int) int { return a + b }, "has": strings.Contains, "hasprefix": strings.HasPrefix, "split": strings.Split,
	}
	a.tmpl = map[string]*template.Template{}
	base, err := template.New("").Funcs(funcs).ParseFS(a.web, "templates/_*.html")
	if err != nil {
		return err
	}
	files, err := fs.Glob(a.web, "templates/[a-z]*.html")
	if err != nil {
		return err
	}
	for _, f := range files {
		t, err := template.Must(base.Clone()).ParseFS(a.web, f)
		if err != nil {
			return fmt.Errorf("%s: %w", f, err)
		}
		a.tmpl[strings.TrimSuffix(path.Base(f), ".html")] = t
	}
	return nil
}

// Render writes a page. The template chooses its own layout.
func (c *Ctx) Render(name string, data Row) error {
	t := c.App.tmpl[name]
	if t == nil {
		return fmt.Errorf("template %q missing", name)
	}
	if data == nil {
		data = Row{}
	}
	data["C"], data["Brand"], data["Path"], data["Year"] = c, c.App.Brand, c.R.URL.Path, time.Now().Year()
	if ck, err := c.R.Cookie("flash"); err == nil {
		if v, e := url.QueryUnescape(ck.Value); e == nil {
			if k, m, ok := strings.Cut(v, "|"); ok {
				data["FlashKind"], data["Flash"] = k, m
			}
		}
		http.SetCookie(c.W, &http.Cookie{Name: "flash", Path: "/", MaxAge: -1})
	}
	if c.User != nil {
		data["Unread"] = c.App.DB.Int("SELECT COUNT(*) FROM notifications WHERE user_id=? AND read_at IS NULL", c.UID())
	}
	var sb strings.Builder
	if err := t.ExecuteTemplate(&sb, "page", data); err != nil {
		return err
	}
	c.W.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, err := c.W.Write([]byte(sb.String()))
	return err
}

// Money formats cents.
func Money(n any) string {
	v := Row{"n": n}.I("n")
	return fmt.Sprintf("$%d.%02d", v/100, v%100)
}

func stamp(n any, f string) string {
	v := Row{"n": n}.I("n")
	if v == 0 {
		return "–"
	}
	return time.Unix(v, 0).UTC().Format(f)
}

// Ago formats a unix time relative to now.
func Ago(n any) string {
	v := Row{"n": n}.I("n")
	if v == 0 {
		return "never"
	}
	d := time.Since(time.Unix(v, 0))
	suffix := " ago"
	if d < 0 {
		d, suffix = -d, " from now"
	}
	switch {
	case d < time.Minute:
		if suffix == " ago" {
			return "just now"
		}
		return "in under a minute"
	case d < time.Hour:
		return fmt.Sprintf("%d min%s", int(d.Minutes()), suffix)
	case d < 24*time.Hour:
		return fmt.Sprintf("%d h%s", int(d.Hours()), suffix)
	case d < 60*24*time.Hour:
		return fmt.Sprintf("%d d%s", int(d.Hours()/24), suffix)
	}
	return stamp(v, "2 Jan 2006")
}

// Trunc shortens text to n characters.
func Trunc(n int, s string) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return strings.TrimSpace(string(r[:n])) + "…"
}

func initials(s string) string {
	out := ""
	for _, w := range strings.Fields(s) {
		out += strings.ToUpper(string([]rune(w)[:1]))
		if len([]rune(out)) == 2 {
			break
		}
	}
	return out
}

// Point is one bar in a chart.
type Point struct {
	Label string
	N     int64
}

// Big writes a number with separators.
func Big(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0 && s[i-1] != '-'; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// Bars draws a small bar chart.
func Bars(ps []Point) template.HTML {
	if len(ps) == 0 {
		return ""
	}
	mx := int64(1)
	for _, p := range ps {
		mx = max(mx, p.N)
	}
	w := 700.0 / float64(len(ps))
	var b strings.Builder
	b.WriteString(`<svg class="bars" viewBox="0 0 700 190" role="img" aria-label="Activity chart">`)
	step := max(1, len(ps)/7)
	for i, p := range ps {
		h := float64(p.N) / float64(mx) * 140
		if h < 2 {
			h = 2
		}
		x := float64(i) * w
		fmt.Fprintf(&b, `<g><title>%s: %d</title><rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="3"/>`, template.HTMLEscapeString(p.Label), p.N, x+w*.14, 158-h, w*.72, h)
		if p.N > 0 {
			fmt.Fprintf(&b, `<text class="v" x="%.1f" y="%.1f">%d</text>`, x+w/2, 152-h, p.N)
		}
		if i%step == 0 {
			fmt.Fprintf(&b, `<text x="%.1f" y="180">%s</text>`, x+w/2, template.HTMLEscapeString(p.Label))
		}
		b.WriteString(`</g>`)
	}
	b.WriteString(`</svg>`)
	return template.HTML(b.String())
}

// Daily counts records per day for the last n days. table and where come from code.
func (a *App) Daily(table, where string, n int, args ...any) []Point {
	rs, _ := a.DB.All("SELECT date(created_at,'unixepoch') d, COUNT(*) n FROM "+table+" WHERE "+where+" GROUP BY d", args...)
	m := map[string]int64{}
	for _, r := range rs {
		m[r.S("d")] = r.I("n")
	}
	out := []Point{}
	for i := n - 1; i >= 0; i-- {
		t := time.Now().UTC().AddDate(0, 0, -i)
		out = append(out, Point{t.Format("2 Jan"), m[t.Format("2006-01-02")]})
	}
	return out
}

var icons = map[string]string{
	"code": "M8 7l-5 5 5 5M16 7l5 5-5 5M14 4l-4 16",
	"mic":  "M12 3a3 3 0 0 0-3 3v6a3 3 0 0 0 6 0V6a3 3 0 0 0-3-3zM5 11a7 7 0 0 0 14 0M12 18v3",
	"home": "M3 11l9-8 9 8v10h-6v-6H9v6H3z", "bolt": "M13 2L4 14h7l-1 8 9-12h-7z", "chat": "M4 4h16v12H9l-5 4z", "brain": "M9 4a3 3 0 0 0-3 3 3 3 0 0 0-2 5 3 3 0 0 0 2 5 3 3 0 0 0 6 2V5a3 3 0 0 0-3-1zM15 4a3 3 0 0 1 3 3 3 3 0 0 1 2 5 3 3 0 0 1-2 5 3 3 0 0 1-6 2",
	"clock": "M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18zM12 7v5l4 2", "plug": "M9 2v6M15 2v6M6 8h12v4a6 6 0 0 1-12 0zM12 18v4", "book": "M4 4h6a2 2 0 0 1 2 2v14a2 2 0 0 0-2-2H4zM20 4h-6a2 2 0 0 0-2 2v14a2 2 0 0 1 2-2h6z",
	"users": "M9 11a4 4 0 1 0 0-8 4 4 0 0 0 0 8zM2 21a7 7 0 0 1 14 0M16 3.5a4 4 0 0 1 0 7M18 14a7 7 0 0 1 4 7", "card": "M3 5h18v14H3zM3 10h18", "key": "M8 20a5 5 0 1 0 0-10 5 5 0 0 0 0 10zM12 12l9-9M17 7l3 3", "gear": "M12 9a3 3 0 1 0 0 6 3 3 0 0 0 0-6zM12 2v3M12 19v3M2 12h3M19 12h3M5 5l2 2M17 17l2 2M19 5l-2 2M7 17l-2 2",
	"bell": "M6 16V10a6 6 0 0 1 12 0v6l2 2H4zM10 21h4", "help": "M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18zM9.5 9.5a2.5 2.5 0 1 1 3.5 2.3c-.7.3-1 .8-1 1.7M12 17v.1", "shield": "M12 2l8 3v6c0 5-3.5 9-8 11-4.5-2-8-6-8-11V5z", "file": "M6 2h8l5 5v15H6zM14 2v6h5", "chart": "M4 20V10M10 20V4M16 20v-7M21 20H2",
	"globe": "M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18zM3 12h18M12 3c3 3 3 15 0 18M12 3c-3 3-3 15 0 18", "list": "M8 6h13M8 12h13M8 18h13M3 6h.1M3 12h.1M3 18h.1", "check": "M4 12l5 5L20 6", "mail": "M3 5h18v14H3zM3 6l9 7 9-7", "play": "M6 4l14 8-14 8z", "cpu": "M6 6h12v12H6zM10 10h4v4h-4zM9 2v4M15 2v4M9 18v4M15 18v4M2 9h4M2 15h4M18 9h4M18 15h4", "layers": "M12 2l10 5-10 5L2 7zM2 12l10 5 10-5M2 17l10 5 10-5", "share": "M18 8a3 3 0 1 0 0-6 3 3 0 0 0 0 6zM6 15a3 3 0 1 0 0-6 3 3 0 0 0 0 6zM18 22a3 3 0 1 0 0-6 3 3 0 0 0 0 6zM8.6 13.5l6.8 4M15.4 6.5l-6.8 4", "out": "M9 4H4v16h5M15 8l5 4-5 4M20 12H9", "menu": "M3 6h18M3 12h18M3 18h18", "search": "M10 17a7 7 0 1 0 0-14 7 7 0 0 0 0 14zM15 15l6 6", "folder": "M3 5h6l2 3h10v12H3z",
}

// Icon returns an inline line icon.
func Icon(n string) template.HTML {
	return template.HTML(`<svg class="i" viewBox="0 0 24 24" aria-hidden="true"><path d="` + icons[n] + `"/></svg>`)
}
