package platform

import (
	"fmt"
	"io/fs"
	"net/http"
	"strings"
	"time"
)

func (a *App) publicRoutes() {
	st, _ := fs.Sub(a.web, "static")
	files := http.StripPrefix("/static/", http.FileServerFS(st))
	a.Mux.HandleFunc("GET /static/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=3600")
		files.ServeHTTP(w, r)
	})
	page := func(p, t, title string) {
		a.Public("GET "+p, func(c *Ctx) error { return c.Render(t, Row{"Title": title}) })
	}
	page("/{$}", "home", "")
	page("/features", "features", "Features")
	page("/pricing", "pricing", "Pricing")
	page("/about", "about", "About")
	page("/faq", "faq", "Questions")
	page("/terms", "terms", "Terms of service")
	page("/privacy", "privacy", "Privacy policy")
	page("/contact", "contact", "Contact")
	a.Public("GET /", func(c *Ctx) error { return ErrNotFound })
	a.Public("GET /docs", func(c *Ctx) error {
		return c.Render("docs", Row{"Title": "Documentation", "Resources": a.Resources, "Base": a.Cfg.BaseURL})
	})
	a.Public("GET /status", func(c *Ctx) error {
		return c.Render("status", Row{"Title": "System status", "DB": a.DB.Ping() == nil, "Uptime": time.Since(a.started).Round(time.Second).String(), "Mail": a.Cfg.SMTPHost != "", "Model": a.Cfg.LLMBase != ""})
	})
	a.Public("GET /blog", func(c *Ctx) error {
		rs, err := a.DB.All("SELECT * FROM posts WHERE published=1 ORDER BY created_at DESC,id DESC")
		if err != nil {
			return err
		}
		return c.Render("blog", Row{"Title": "Blog", "Rows": rs})
	})
	a.Public("GET /blog/{slug}", func(c *Ctx) error {
		p, _ := a.DB.One("SELECT * FROM posts WHERE slug=? AND published=1", c.R.PathValue("slug"))
		if p == nil {
			return ErrNotFound
		}
		return c.Render("post", Row{"Title": p.S("title"), "Post": p})
	})
	a.Public("POST /contact", func(c *Ctx) error {
		if c.F("website") != "" {
			return c.Go("/contact", "Thank you. Your message was received.")
		}
		if !a.limit.allow("contact:"+c.IP(), 5, time.Hour) {
			return c.Fail("/contact", "Too many messages. Try again later.")
		}
		email, err := cleanEmail(c.F("email"))
		if err != nil {
			return err
		}
		if c.F("name") == "" || c.F("body") == "" {
			return UserError("Add your name and a message.")
		}
		_, err = a.DB.Insert("contacts", Row{"name": Trunc(100, c.F("name")), "email": email, "subject": Trunc(140, c.F("subject")), "body": Trunc(6000, c.F("body")), "created_at": Now()})
		if err != nil {
			return err
		}
		return c.Go("/contact", "Thank you. Your message was received.")
	})
	a.Mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if a.DB.Ping() != nil {
			http.Error(w, "database unavailable", 503)
			return
		}
		fmt.Fprint(w, "ok")
	})
	a.Mux.HandleFunc("GET /robots.txt", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "User-agent: *\nDisallow: /app\nDisallow: /admin\nSitemap: %s/sitemap.xml\n", a.Cfg.BaseURL)
	})
	a.Mux.HandleFunc("GET /sitemap.xml", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		urls := []string{"/", "/features", "/pricing", "/about", "/faq", "/docs", "/blog", "/contact", "/terms", "/privacy"}
		ps, _ := a.DB.All("SELECT slug FROM posts WHERE published=1")
		for _, p := range ps {
			urls = append(urls, "/blog/"+p.S("slug"))
		}
		var b strings.Builder
		for _, u := range urls {
			b.WriteString("<url><loc>" + a.Cfg.BaseURL + u + "</loc></url>")
		}
		fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`+b.String()+`</urlset>`)
	})
}
