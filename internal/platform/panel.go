package platform

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

func (a *App) panelRoutes() {
	a.Member("GET /app", "viewer", func(c *Ctx) error {
		if a.Dashboard == nil {
			return c.Render("dashboard", Row{"Title": "Overview"})
		}
		name, d, err := a.Dashboard(c)
		if err != nil {
			return err
		}
		return c.Render(name, d)
	})
	a.Member("GET /app/live", "viewer", func(c *Ctx) error {
		a.Hub.Stream(c.W, c.R, fmt.Sprintf("user:%d", c.UID()), fmt.Sprintf("ws:%d", c.WSID()))
		return nil
	})
	a.Member("POST /app/switch", "viewer", func(c *Ctx) error {
		id := Row{"n": c.F("workspace")}.I("n")
		if a.DB.Int("SELECT COUNT(*) FROM members WHERE workspace_id=? AND user_id=?", id, c.UID()) == 0 {
			return ErrForbidden
		}
		_, _ = a.DB.Run("UPDATE sessions SET workspace_id=? WHERE token=?", id, c.sess)
		return c.Go("/app", "")
	})
	a.Member("GET /app/notifications", "viewer", func(c *Ctx) error {
		rs, err := a.DB.All("SELECT * FROM notifications WHERE user_id=? ORDER BY id DESC LIMIT 100", c.UID())
		if err != nil {
			return err
		}
		_, _ = a.DB.Run("UPDATE notifications SET read_at=? WHERE user_id=? AND read_at IS NULL", Now(), c.UID())
		return c.Render("notifications", Row{"Title": "Notifications", "Rows": rs})
	})
	a.Member("GET /app/team", "viewer", func(c *Ctx) error {
		ms, err := a.DB.All("SELECT u.id,u.name,u.email,u.last_login,m.role,m.created_at FROM members m JOIN users u ON u.id=m.user_id WHERE m.workspace_id=? ORDER BY m.created_at", c.WSID())
		if err != nil {
			return err
		}
		inv := []Row{}
		if c.Can("manager") {
			inv, _ = a.DB.All("SELECT * FROM invites WHERE workspace_id=? AND accepted_at IS NULL ORDER BY id DESC", c.WSID())
		}
		return c.Render("team", Row{"Title": "Team", "Members": ms, "Invites": inv, "Roles": Roles[:3], "Base": a.Cfg.BaseURL})
	})
	a.Member("POST /app/team/invite", "manager", func(c *Ctx) error {
		email, err := cleanEmail(c.F("email"))
		if err != nil {
			return err
		}
		role := c.F("role")
		if !slices.Contains(Roles[:3], role) {
			return UserError("Choose a valid role.")
		}
		if lim, ok := a.PlanOf(c.WS).Limits["seats"]; ok && lim >= 0 && a.DB.Int("SELECT (SELECT COUNT(*) FROM members WHERE workspace_id=?1)+(SELECT COUNT(*) FROM invites WHERE workspace_id=?1 AND accepted_at IS NULL)", c.WSID()) >= lim {
			return UserError(fmt.Sprintf("Your plan includes %d seats. Upgrade to invite more people.", lim))
		}
		t := Token(20)
		if _, err := a.DB.Insert("invites", Row{"workspace_id": c.WSID(), "email": email, "role": role, "token": t, "created_at": Now()}); err != nil {
			return err
		}
		a.Mail(email, "Join "+c.WS.S("name")+" on "+a.Brand.Name, c.User.S("name")+" invited you. Accept here: "+a.Cfg.BaseURL+"/invite/"+t)
		c.Audit("team.invite", email+" as "+role)
		return c.Go("/app/team", "Invitation created. Copy the link below if email is not configured.")
	})
	a.Member("POST /app/team/invite/{id}/cancel", "manager", func(c *Ctx) error {
		_, err := a.DB.Run("DELETE FROM invites WHERE id=? AND workspace_id=?", c.ID("id"), c.WSID())
		if err != nil {
			return err
		}
		return c.Go("/app/team", "Invitation cancelled.")
	})
	a.Member("POST /app/team/{id}", "manager", func(c *Ctx) error {
		m, _ := a.DB.One("SELECT * FROM members WHERE workspace_id=? AND user_id=?", c.WSID(), c.ID("id"))
		if m == nil {
			return ErrNotFound
		}
		if m.S("role") == "owner" {
			return UserError("The workspace owner cannot be changed here.")
		}
		if c.F("do") == "remove" {
			_, _ = a.DB.Run("DELETE FROM members WHERE workspace_id=? AND user_id=?", c.WSID(), c.ID("id"))
			c.Audit("team.remove", c.R.PathValue("id"))
			return c.Go("/app/team", "Member removed.")
		}
		if !slices.Contains(Roles[:3], c.F("role")) {
			return UserError("Choose a valid role.")
		}
		_, _ = a.DB.Run("UPDATE members SET role=? WHERE workspace_id=? AND user_id=?", c.F("role"), c.WSID(), c.ID("id"))
		c.Audit("team.role", c.R.PathValue("id")+" to "+c.F("role"))
		return c.Go("/app/team", "Role updated.")
	})
	a.Member("GET /app/api-keys", "manager", func(c *Ctx) error {
		ks, err := a.DB.All("SELECT * FROM api_keys WHERE workspace_id=? ORDER BY id DESC", c.WSID())
		if err != nil {
			return err
		}
		return c.Render("apikeys", Row{"Title": "API keys", "Rows": ks, "Base": a.Cfg.BaseURL, "Resources": a.Resources})
	})
	a.Member("POST /app/api-keys", "manager", func(c *Ctx) error {
		role := c.F("role")
		if role != "viewer" && role != "editor" {
			return UserError("Choose a valid scope.")
		}
		if c.F("name") == "" {
			return UserError("Name the key so you can recognise it later.")
		}
		t := "sk_" + Token(24)
		if _, err := a.DB.Insert("api_keys", Row{"workspace_id": c.WSID(), "name": Trunc(60, c.F("name")), "prefix": t[:10], "hash": Hash(t), "role": role, "created_by": c.UID(), "created_at": Now()}); err != nil {
			return err
		}
		c.Audit("apikey.create", c.F("name"))
		ks, _ := a.DB.All("SELECT * FROM api_keys WHERE workspace_id=? ORDER BY id DESC", c.WSID())
		return c.Render("apikeys", Row{"Title": "API keys", "Rows": ks, "Secret": t, "Base": a.Cfg.BaseURL, "Resources": a.Resources})
	})
	a.Member("POST /app/api-keys/{id}/revoke", "manager", func(c *Ctx) error {
		_, _ = a.DB.Run("DELETE FROM api_keys WHERE id=? AND workspace_id=?", c.ID("id"), c.WSID())
		c.Audit("apikey.revoke", c.R.PathValue("id"))
		return c.Go("/app/api-keys", "Key revoked.")
	})
	a.Member("GET /app/settings", "viewer", func(c *Ctx) error {
		ss, _ := a.DB.All("SELECT rowid AS id, ip, agent, created_at, token=? AS current FROM sessions WHERE user_id=? AND expires_at>? ORDER BY created_at DESC", c.sess, c.UID(), Now())
		return c.Render("settings", Row{"Title": "Settings", "Sessions": ss, "HasKey": c.WS.S("llm_key") != "", "EnvModel": a.Cfg.LLMModel})
	})
	a.Member("POST /app/settings/profile", "viewer", func(c *Ctx) error {
		if c.F("name") == "" {
			return UserError("Enter your name.")
		}
		zone := c.F("timezone")
		if zone == "" {
			zone = c.User.S("timezone")
		}
		if _, err := time.LoadLocation(zone); err != nil || zone == "" || zone == "Local" {
			return UserError("Enter a time zone such as Asia/Dhaka.")
		}
		_, err := a.DB.Run("UPDATE users SET name=?,timezone=? WHERE id=?", Trunc(100, c.F("name")), zone, c.UID())
		if err != nil {
			return err
		}
		return c.Go("/app/settings", "Profile saved.")
	})
	a.Member("POST /app/settings/password", "viewer", func(c *Ctx) error {
		if !CheckPassword(c.User.S("pass"), c.R.FormValue("current")) {
			return UserError("The current password is incorrect.")
		}
		if err := validPassword(c.R.FormValue("password")); err != nil {
			return err
		}
		_, _ = a.DB.Run("UPDATE users SET pass=? WHERE id=?", HashPassword(c.R.FormValue("password")), c.UID())
		_, _ = a.DB.Run("DELETE FROM sessions WHERE user_id=? AND token<>?", c.UID(), c.sess)
		c.Audit("password.change", "")
		return c.Go("/app/settings", "Password changed. Other devices were signed out.")
	})
	a.Member("POST /app/settings/sessions", "viewer", func(c *Ctx) error {
		_, _ = a.DB.Run("DELETE FROM sessions WHERE user_id=? AND token<>?", c.UID(), c.sess)
		return c.Go("/app/settings", "Other devices were signed out.")
	})
	a.Member("POST /app/settings/workspace", "manager", func(c *Ctx) error {
		if c.F("name") == "" {
			return UserError("Enter a workspace name.")
		}
		_, _ = a.DB.Run("UPDATE workspaces SET name=? WHERE id=?", Trunc(80, c.F("name")), c.WSID())
		return c.Go("/app/settings", "Workspace saved.")
	})
	a.Member("POST /app/settings/model", "manager", func(c *Ctx) error {
		base := strings.TrimRight(c.F("llm_base"), "/")
		if base != "" && !strings.HasPrefix(base, "https://") && !strings.HasPrefix(base, "http://") {
			return UserError("The model endpoint must start with http:// or https://.")
		}
		key := c.WS.S("llm_key")
		if base != c.WS.S("llm_base") {
			key = "" // never send a stored key to a different host
		}
		if v := c.F("llm_key"); v != "" {
			key = a.Seal(v)
		}
		if c.F("clear") == "1" {
			key = ""
		}
		_, err := a.DB.Run("UPDATE workspaces SET llm_base=?,llm_model=?,llm_key=? WHERE id=?", base, c.F("llm_model"), key, c.WSID())
		if err != nil {
			return err
		}
		c.Audit("model.settings", base+" "+c.F("llm_model"))
		return c.Go("/app/settings", "Model connection saved.")
	})
	a.Member("GET /app/activity", "manager", func(c *Ctx) error {
		rs, err := a.DB.All("SELECT a.*,u.name FROM audit a LEFT JOIN users u ON u.id=a.user_id WHERE workspace_id=? ORDER BY a.id DESC LIMIT 200", c.WSID())
		if err != nil {
			return err
		}
		return c.Render("activity", Row{"Title": "Activity log", "Rows": rs})
	})
	a.Member("GET /app/tickets", "viewer", func(c *Ctx) error {
		rs, err := a.DB.All("SELECT t.*,u.name FROM tickets t JOIN users u ON u.id=t.user_id WHERE t.workspace_id=? AND (t.user_id=? OR ?) ORDER BY t.updated_at DESC", c.WSID(), c.UID(), c.Can("manager"))
		if err != nil {
			return err
		}
		return c.Render("tickets", Row{"Title": "Support", "Rows": rs})
	})
	a.Member("POST /app/tickets", "viewer", func(c *Ctx) error {
		p := c.F("priority")
		if !slices.Contains([]string{"low", "normal", "high"}, p) || c.F("subject") == "" || c.F("body") == "" {
			return UserError("Add a subject and a description.")
		}
		id, err := a.DB.Insert("tickets", Row{"workspace_id": c.WSID(), "user_id": c.UID(), "subject": Trunc(140, c.F("subject")), "priority": p, "created_at": Now(), "updated_at": Now()})
		if err != nil {
			return err
		}
		_, _ = a.DB.Insert("ticket_messages", Row{"ticket_id": id, "user_id": c.UID(), "body": Trunc(8000, c.F("body")), "created_at": Now()})
		st, _ := a.DB.All("SELECT id FROM users WHERE platform_role IN('admin','support')")
		for _, s := range st {
			a.Notify(s.I("id"), "New ticket: "+Trunc(60, c.F("subject")), fmt.Sprintf("/admin/tickets/%d", id))
		}
		return c.Go(fmt.Sprintf("/app/tickets/%d", id), "Ticket opened.")
	})
	a.Member("GET /app/tickets/{id}", "viewer", func(c *Ctx) error {
		t, _ := a.DB.One("SELECT * FROM tickets WHERE id=? AND workspace_id=? AND (user_id=? OR ?)", c.ID("id"), c.WSID(), c.UID(), c.Can("manager"))
		return c.ticketPage(t, false)
	})
	a.Member("POST /app/tickets/{id}", "viewer", func(c *Ctx) error {
		t, _ := a.DB.One("SELECT * FROM tickets WHERE id=? AND workspace_id=? AND (user_id=? OR ?)", c.ID("id"), c.WSID(), c.UID(), c.Can("manager"))
		return c.ticketReply(t, false)
	})
}

func (c *Ctx) ticketPage(t Row, staff bool) error {
	if t == nil {
		return ErrNotFound
	}
	ms, err := c.App.DB.All("SELECT m.*,u.name FROM ticket_messages m JOIN users u ON u.id=m.user_id WHERE ticket_id=? ORDER BY m.id", t.I("id"))
	if err != nil {
		return err
	}
	return c.Render("ticket", Row{"Title": t.S("subject"), "T": t, "Messages": ms, "Staff": staff})
}

func (c *Ctx) ticketReply(t Row, staff bool) error {
	if t == nil {
		return ErrNotFound
	}
	base := fmt.Sprintf("/app/tickets/%d", t.I("id"))
	if staff {
		base = fmt.Sprintf("/admin/tickets/%d", t.I("id"))
	}
	status := "open"
	if staff {
		status = "answered"
	}
	if c.F("do") == "close" {
		status = "closed"
	} else if c.F("body") == "" {
		return UserError("Write a reply first.")
	}
	if c.F("body") != "" {
		if _, err := c.App.DB.Insert("ticket_messages", Row{"ticket_id": t.I("id"), "user_id": c.UID(), "staff": staff, "body": Trunc(8000, c.F("body")), "created_at": Now()}); err != nil {
			return err
		}
	}
	_, _ = c.App.DB.Run("UPDATE tickets SET status=?,updated_at=? WHERE id=?", status, Now(), t.I("id"))
	if staff {
		c.App.Notify(t.I("user_id"), "Support replied: "+Trunc(60, t.S("subject")), fmt.Sprintf("/app/tickets/%d", t.I("id")))
	}
	return c.Go(base, "Saved.")
}
