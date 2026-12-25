package platform

import (
	"crypto/pbkdf2"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/mail"
	"strings"
	"time"
)

const iterations = 600000

// HashPassword derives a salted password hash.
func HashPassword(p string) string {
	salt := Token(16)
	k, _ := pbkdf2.Key(sha256.New, p, []byte(salt), iterations, 32)
	return salt + "$" + hex.EncodeToString(k)
}

// CheckPassword compares a password with a stored hash.
func CheckPassword(stored, p string) bool {
	salt, want, ok := strings.Cut(stored, "$")
	k, err := pbkdf2.Key(sha256.New, p, []byte(salt), iterations, 32)
	return ok && err == nil && subtle.ConstantTimeCompare([]byte(hex.EncodeToString(k)), []byte(want)) == 1
}

var dummyHash = HashPassword("unused")

func validPassword(p string) error {
	if len(p) < 8 || len(p) > 200 {
		return UserError("Use a password of at least 8 characters.")
	}
	return nil
}

func cleanEmail(s string) (string, error) {
	ad, err := mail.ParseAddress(strings.ToLower(strings.TrimSpace(s)))
	if err != nil || len(ad.Address) > 200 {
		return "", UserError("Enter a valid email address.")
	}
	return ad.Address, nil
}

// CreateUser adds an account.
func (a *App) CreateUser(name, email, pass, platformRole string) (int64, error) {
	email, err := cleanEmail(email)
	if err != nil {
		return 0, err
	}
	if err = validPassword(pass); err != nil {
		return 0, err
	}
	if name = strings.TrimSpace(name); name == "" || len(name) > 100 {
		return 0, UserError("Enter your name.")
	}
	if a.DB.Int("SELECT COUNT(*) FROM users WHERE email=?", email) > 0 {
		return 0, UserError("An account with this email already exists.")
	}
	return a.DB.Insert("users", Row{"name": name, "email": email, "pass": HashPassword(pass), "platform_role": platformRole, "created_at": Now()})
}

// CreateWorkspace adds a workspace owned by a user.
func (a *App) CreateWorkspace(name string, owner int64) (int64, error) {
	id, err := a.DB.Insert("workspaces", Row{"name": Trunc(80, strings.TrimSpace(name)), "plan": a.Brand.Plans[0].Key, "created_at": Now()})
	if err != nil {
		return 0, err
	}
	if err := a.AddMember(id, owner, "owner"); err != nil || a.Starter == nil {
		return id, err
	}
	return id, a.Starter(id, owner)
}

// AddMember puts a user in a workspace.
func (a *App) AddMember(ws, user int64, role string) error {
	_, err := a.DB.Run("INSERT INTO members(workspace_id,user_id,role,created_at) VALUES(?,?,?,?) ON CONFLICT DO NOTHING", ws, user, role, Now())
	return err
}

func (c *Ctx) signIn(uid, ws int64) error {
	tok := Token(32)
	_, err := c.App.DB.Insert("sessions", Row{"token": Hash(tok), "user_id": uid, "workspace_id": ws, "ip": c.IP(), "agent": Trunc(180, c.R.UserAgent()), "created_at": Now(), "expires_at": Now() + 30*86400})
	if err != nil {
		return err
	}
	_, _ = c.App.DB.Run("UPDATE users SET last_login=? WHERE id=?", Now(), uid)
	http.SetCookie(c.W, &http.Cookie{Name: "sid", Value: tok, Path: "/", MaxAge: 30 * 86400, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: strings.HasPrefix(c.App.Cfg.BaseURL, "https://")})
	return nil
}

func safeNext(s string) string {
	if strings.HasPrefix(s, "/app") || strings.HasPrefix(s, "/admin") || strings.HasPrefix(s, "/invite/") {
		return s
	}
	return "/app"
}

func (a *App) authRoutes() {
	a.Public("GET /login", func(c *Ctx) error {
		if c.User != nil {
			return c.Go("/app", "")
		}
		return c.Render("login", Row{"Title": "Sign in", "Next": c.F("next"), "Demo": a.Cfg.Demo})
	})
	a.Public("POST /login", func(c *Ctx) error {
		email := strings.ToLower(c.F("email"))
		if !a.limit.allow("login:"+c.IP(), 20, 10*time.Minute) || !a.limit.allow("login:"+email, 10, 10*time.Minute) {
			return c.Fail("/login", "Too many attempts. Wait ten minutes and try again.")
		}
		u, err := a.DB.One("SELECT * FROM users WHERE email=?", email)
		if err != nil {
			return err
		}
		stored := dummyHash
		if u != nil {
			stored = u.S("pass")
		}
		if !CheckPassword(stored, c.R.FormValue("password")) || u == nil {
			return c.Fail("/login", "The email or password is incorrect.")
		}
		if u.S("status") != "active" {
			return c.Fail("/login", "This account is suspended. Contact support.")
		}
		if err := c.signIn(u.I("id"), 0); err != nil {
			return err
		}
		c.User = u
		c.Audit("login", "")
		return c.Go(safeNext(c.F("next")), "")
	})
	a.Public("GET /register", func(c *Ctx) error {
		return c.Render("register", Row{"Title": "Create your account", "Next": c.F("next"), "Closed": a.Setting("signups", "open") != "open"})
	})
	a.Public("POST /register", func(c *Ctx) error {
		if a.Setting("signups", "open") != "open" {
			return c.Fail("/register", "New accounts are closed at the moment.")
		}
		if !a.limit.allow("reg:"+c.IP(), 10, time.Hour) {
			return c.Fail("/register", "Too many new accounts from this address. Try again later.")
		}
		id, err := a.CreateUser(c.F("name"), c.F("email"), c.R.FormValue("password"), "user")
		if err != nil {
			return err
		}
		name := c.F("workspace")
		if name == "" {
			name = c.F("name") + "'s workspace"
		}
		ws, err := a.CreateWorkspace(name, id)
		if err != nil {
			return err
		}
		if err = c.signIn(id, ws); err != nil {
			return err
		}
		a.Mail(c.F("email"), "Welcome to "+a.Brand.Name, "Your workspace is ready: "+a.Cfg.BaseURL+"/app")
		return c.Go(safeNext(c.F("next")), "Welcome! Your workspace is ready.")
	})
	a.Public("POST /logout", func(c *Ctx) error {
		_, _ = a.DB.Run("DELETE FROM sessions WHERE token=?", c.sess)
		http.SetCookie(c.W, &http.Cookie{Name: "sid", Path: "/", MaxAge: -1})
		return c.Go("/", "")
	})
	a.Public("GET /forgot", func(c *Ctx) error { return c.Render("forgot", Row{"Title": "Reset your password"}) })
	a.Public("POST /forgot", func(c *Ctx) error {
		if !a.limit.allow("forgot:"+c.IP(), 5, 15*time.Minute) {
			return c.Fail("/forgot", "Too many requests. Try again later.")
		}
		u, _ := a.DB.One("SELECT * FROM users WHERE email=?", strings.ToLower(c.F("email")))
		if u != nil {
			t := Token(32)
			_, _ = a.DB.Insert("resets", Row{"token": Hash(t), "user_id": u.I("id"), "expires_at": Now() + 3600})
			a.Mail(u.S("email"), "Reset your password", "Open this link within one hour: "+a.Cfg.BaseURL+"/reset/"+t)
		}
		return c.Go("/forgot", "If that address has an account, a reset link is on its way.")
	})
	a.Public("GET /reset/{token}", func(c *Ctx) error {
		return c.Render("reset", Row{"Title": "Choose a new password", "Token": c.R.PathValue("token")})
	})
	a.Public("POST /reset/{token}", func(c *Ctx) error {
		h := Hash(c.R.PathValue("token"))
		t, _ := a.DB.One("SELECT * FROM resets WHERE token=? AND expires_at>?", h, Now())
		if t == nil {
			return c.Fail("/forgot", "This reset link has expired. Request a new one.")
		}
		if err := validPassword(c.R.FormValue("password")); err != nil {
			return err
		}
		_, _ = a.DB.Run("UPDATE users SET pass=? WHERE id=?", HashPassword(c.R.FormValue("password")), t.I("user_id"))
		_, _ = a.DB.Run("DELETE FROM resets WHERE user_id=?", t.I("user_id"))
		_, _ = a.DB.Run("DELETE FROM sessions WHERE user_id=?", t.I("user_id"))
		return c.Go("/login", "Password changed. Sign in with the new one.")
	})
	a.Public("GET /invite/{token}", func(c *Ctx) error {
		i, _ := a.DB.One("SELECT i.*, w.name AS workspace FROM invites i JOIN workspaces w ON w.id=i.workspace_id WHERE token=? AND accepted_at IS NULL AND i.created_at>?", c.R.PathValue("token"), Now()-14*86400)
		if i == nil {
			return ErrNotFound
		}
		return c.Render("invite", Row{"Title": "Join " + i.S("workspace"), "Invite": i})
	})
	a.Public("POST /invite/{token}", func(c *Ctx) error {
		if c.User == nil {
			return c.Go("/login?next=/invite/"+c.R.PathValue("token"), "")
		}
		i, _ := a.DB.One("SELECT * FROM invites WHERE token=? AND accepted_at IS NULL AND created_at>?", c.R.PathValue("token"), Now()-14*86400)
		if i == nil {
			return ErrNotFound
		}
		if !strings.EqualFold(i.S("email"), c.User.S("email")) {
			return UserError("This invitation was sent to a different email address.")
		}
		if err := a.AddMember(i.I("workspace_id"), c.UID(), i.S("role")); err != nil {
			return err
		}
		_, _ = a.DB.Run("UPDATE invites SET accepted_at=? WHERE id=?", Now(), i.I("id"))
		_, _ = a.DB.Run("UPDATE sessions SET workspace_id=? WHERE token=?", i.I("workspace_id"), c.sess)
		return c.Go("/app", "You joined the workspace.")
	})
}

// EnsureAdmin creates the first administrator from the environment.
func (a *App) EnsureAdmin(email, pass string) error {
	if email == "" || pass == "" || a.DB.Int("SELECT COUNT(*) FROM users WHERE email=?", strings.ToLower(email)) > 0 {
		return nil
	}
	id, err := a.CreateUser("Administrator", email, pass, "admin")
	if err != nil {
		return fmt.Errorf("create administrator: %w", err)
	}
	_, err = a.CreateWorkspace("Administration", id)
	return err
}
