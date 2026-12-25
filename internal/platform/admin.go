package platform

import (
	"fmt"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
)

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

// Slug converts a title to a URL segment.
func Slug(s string) string {
	return strings.Trim(slugRe.ReplaceAllString(strings.ToLower(s), "-"), "-")
}

func (a *App) adminRoutes() {
	list := func(pattern, role, tmpl, title, q string) {
		a.Staff(pattern, role, func(c *Ctx) error {
			like := "%" + c.F("q") + "%"
			args := []any{}
			for range strings.Count(q, "?") {
				args = append(args, like)
			}
			rs, err := a.DB.All(q, args...)
			if err != nil {
				return err
			}
			return c.Render(tmpl, Row{"Title": title, "Rows": rs, "Q": c.F("q"), "Plans": a.Brand.Plans})
		})
	}
	a.Staff("GET /admin", "support", func(c *Ctx) error {
		n := func(q string) int64 { return a.DB.Int(q) }
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		tk, _ := a.DB.All("SELECT t.*,w.name AS workspace FROM tickets t JOIN workspaces w ON w.id=t.workspace_id WHERE t.status<>'closed' ORDER BY t.updated_at DESC LIMIT 6")
		au, _ := a.DB.All("SELECT a.*,u.name FROM audit a LEFT JOIN users u ON u.id=a.user_id ORDER BY a.id DESC LIMIT 8")
		return c.Render("admin_home", Row{"Title": "Administration", "Users": n("SELECT COUNT(*) FROM users"), "Workspaces": n("SELECT COUNT(*) FROM workspaces"),
			"Paid":    n("SELECT COUNT(*) FROM workspaces WHERE plan_until>unixepoch()"),
			"Revenue": n("SELECT COALESCE(SUM(amount),0) FROM invoices WHERE status='paid' AND paid_at>unixepoch('now','-30 days')"), "Open": n("SELECT COUNT(*) FROM tickets WHERE status<>'closed'"), "Pending": n("SELECT COUNT(*) FROM invoices WHERE status='pending'"),
			"Tickets": tk, "Audit": au, "Signups": a.Daily("users", "created_at>?", 14, Now()-14*86400), "Mem": ms.Alloc >> 20, "Uptime": time.Since(a.started).Round(time.Second).String(), "Go": runtime.Version()})
	})
	list("GET /admin/users", "support", "admin_users", "Users", "SELECT u.*,(SELECT COUNT(*) FROM members m WHERE m.user_id=u.id) AS spaces FROM users u WHERE u.name LIKE ? OR u.email LIKE ? ORDER BY u.id DESC LIMIT 200")
	list("GET /admin/workspaces", "support", "admin_workspaces", "Workspaces", "SELECT w.id,w.name,w.plan,w.plan_until,w.status,w.created_at,(SELECT COUNT(*) FROM members m WHERE m.workspace_id=w.id) AS seats FROM workspaces w WHERE w.name LIKE ? ORDER BY w.id DESC LIMIT 200")
	list("GET /admin/invoices", "admin", "admin_invoices", "Invoices", "SELECT i.*,w.name AS workspace FROM invoices i JOIN workspaces w ON w.id=i.workspace_id WHERE w.name LIKE ? OR i.reference LIKE ? ORDER BY i.id DESC LIMIT 200")
	list("GET /admin/tickets", "support", "admin_tickets", "Support desk", "SELECT t.*,w.name AS workspace,u.name FROM tickets t JOIN workspaces w ON w.id=t.workspace_id JOIN users u ON u.id=t.user_id WHERE t.subject LIKE ? OR w.name LIKE ? ORDER BY t.status='closed', t.updated_at DESC LIMIT 200")
	list("GET /admin/messages", "support", "admin_messages", "Contact messages", "SELECT * FROM contacts WHERE name LIKE ? OR subject LIKE ? ORDER BY id DESC LIMIT 200")
	list("GET /admin/posts", "admin", "admin_posts", "Blog", "SELECT * FROM posts WHERE title LIKE ? ORDER BY id DESC")
	list("GET /admin/emails", "admin", "admin_emails", "Outgoing email", "SELECT * FROM emails WHERE recipient LIKE ? OR subject LIKE ? ORDER BY id DESC LIMIT 200")
	list("GET /admin/audit", "admin", "admin_audit", "Audit log", "SELECT a.*,u.name,w.name AS workspace FROM audit a LEFT JOIN users u ON u.id=a.user_id LEFT JOIN workspaces w ON w.id=a.workspace_id WHERE a.action LIKE ? OR u.name LIKE ? ORDER BY a.id DESC LIMIT 300")

	a.Staff("POST /admin/users/{id}", "admin", func(c *Ctx) error {
		id, role, st := c.ID("id"), c.F("platform_role"), c.F("status")
		if id == c.UID() {
			return UserError("You cannot change your own administrator account.")
		}
		if !slices.Contains([]string{"user", "support", "admin"}, role) || !slices.Contains([]string{"active", "suspended"}, st) {
			return UserError("Choose a valid role and status.")
		}
		_, _ = a.DB.Run("UPDATE users SET platform_role=?,status=? WHERE id=?", role, st, id)
		if st != "active" {
			_, _ = a.DB.Run("DELETE FROM sessions WHERE user_id=?", id)
		}
		c.Audit("admin.user", fmt.Sprintf("%d: %s, %s", id, role, st))
		return c.Go("/admin/users", "User updated.")
	})
	a.Staff("POST /admin/workspaces/{id}", "admin", func(c *Ctx) error {
		p, ok := a.plan(c.F("plan"))
		if !ok || !slices.Contains([]string{"active", "suspended"}, c.F("status")) {
			return UserError("Choose a valid plan and status.")
		}
		w, _ := a.DB.One("SELECT * FROM workspaces WHERE id=?", c.ID("id"))
		if w == nil {
			return ErrNotFound
		}
		var until any = w["plan_until"]
		if p.Key != w.S("plan") {
			until = nil
			if p.Price > 0 {
				until = time.Now().AddDate(0, 1, 0).Unix()
			}
		}
		_, _ = a.DB.Run("UPDATE workspaces SET plan=?,plan_until=?,status=? WHERE id=?", p.Key, until, c.F("status"), c.ID("id"))
		c.Audit("admin.workspace", fmt.Sprintf("%d: %s, %s", c.ID("id"), p.Key, c.F("status")))
		return c.Go("/admin/workspaces", "Workspace updated.")
	})
	a.Staff("POST /admin/invoices/{id}", "admin", func(c *Ctx) error {
		if c.F("do") == "void" {
			_, _ = a.DB.Run("UPDATE invoices SET status='void' WHERE id=? AND status='pending'", c.ID("id"))
		} else if err := a.MarkPaid(c.ID("id"), ""); err != nil {
			return err
		}
		c.Audit("admin.invoice", c.R.PathValue("id")+" "+c.F("do"))
		return c.Go("/admin/invoices", "Invoice updated.")
	})
	a.Staff("GET /admin/tickets/{id}", "support", func(c *Ctx) error {
		t, _ := a.DB.One("SELECT * FROM tickets WHERE id=?", c.ID("id"))
		return c.ticketPage(t, true)
	})
	a.Staff("POST /admin/tickets/{id}", "support", func(c *Ctx) error {
		t, _ := a.DB.One("SELECT * FROM tickets WHERE id=?", c.ID("id"))
		return c.ticketReply(t, true)
	})
	a.Staff("POST /admin/messages/{id}", "support", func(c *Ctx) error {
		_, _ = a.DB.Run("UPDATE contacts SET status='handled' WHERE id=?", c.ID("id"))
		return c.Go("/admin/messages", "Marked as handled.")
	})
	a.Staff("POST /admin/posts", "admin", func(c *Ctx) error {
		if c.F("title") == "" || c.F("body") == "" {
			return UserError("Add a title and body.")
		}
		s := Slug(c.F("title"))
		if s == "" || a.DB.Int("SELECT COUNT(*) FROM posts WHERE slug=?", s) > 0 {
			s = strings.Trim(s+"-"+Token(3), "-")
		}
		_, err := a.DB.Insert("posts", Row{"slug": s, "title": c.F("title"), "summary": c.F("summary"), "body": c.F("body"), "created_at": Now()})
		if err != nil {
			return err
		}
		return c.Go("/admin/posts", "Post published.")
	})
	a.Staff("POST /admin/posts/{id}", "admin", func(c *Ctx) error {
		if c.F("do") == "delete" {
			_, _ = a.DB.Run("DELETE FROM posts WHERE id=?", c.ID("id"))
		} else {
			_, _ = a.DB.Run("UPDATE posts SET published=1-published WHERE id=?", c.ID("id"))
		}
		return c.Go("/admin/posts", "Post updated.")
	})
	a.Staff("GET /admin/settings", "admin", func(c *Ctx) error {
		return c.Render("admin_settings", Row{"Title": "Platform settings", "Signups": a.Setting("signups", "open"), "Instructions": a.Setting("payment_instructions", ""), "Banner": a.Setting("banner", ""), "SMTP": a.Cfg.SMTPHost != "", "Stripe": a.Cfg.StripeKey != "", "Model": a.Cfg.LLMModel})
	})
	a.Staff("POST /admin/settings", "admin", func(c *Ctx) error {
		s := "open"
		if c.F("signups") != "open" {
			s = "closed"
		}
		for k, v := range map[string]string{"signups": s, "payment_instructions": c.F("payment_instructions"), "banner": c.F("banner")} {
			if v == "" {
				_, _ = a.DB.Run("DELETE FROM settings WHERE k=?", k)
			} else if err := a.SetSetting(k, v); err != nil {
				return err
			}
		}
		c.Audit("admin.settings", "signups "+s)
		return c.Go("/admin/settings", "Settings saved.")
	})
}

// Banner is the announcement shown on every page.
func (c *Ctx) Banner() string { return c.App.Setting("banner", "") }

// Workspaces lists the workspaces of the current user.
func (c *Ctx) Workspaces() []Row {
	rs, _ := c.App.DB.All("SELECT w.id,w.name FROM members m JOIN workspaces w ON w.id=m.workspace_id WHERE m.user_id=? ORDER BY w.name", c.UID())
	return rs
}

// Plan is the active plan of the current workspace.
func (c *Ctx) Plan() Plan { return c.App.PlanOf(c.WS) }

// IsStaff reports whether the user belongs to the platform team.
func (c *Ctx) IsStaff() bool { return c.User != nil && c.User.S("platform_role") != "user" }

// IsAdmin reports whether the user administers the platform.
func (c *Ctx) IsAdmin() bool { return c.User != nil && c.User.S("platform_role") == "admin" }
