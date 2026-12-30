package platform

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Field describes one column of a Resource.
type Field struct {
	Name, Label, Type string // text, textarea, select, number, money, bool, date, url, ref
	Options           []string
	Required, List    bool
	Help, Default     string
	Ref               string // resource key for Type "ref"
	Internal          bool   // written by the system, never by a form
	Min               string // lowest role that sees the value; empty means everyone
}

// Action is a button on a record.
type Action struct {
	Name, Label, Min string
	Do               func(*Ctx, Row) (string, error)
}

// Resource is a workspace module with pages, CSV export and a REST API.
type Resource struct {
	Key, Title, Singular, Desc, Icon, Write string
	Fields                                  []Field
	Actions                                 []Action
	Limit                                   string // plan limit for the number of records
	Check                                   func(*Ctx, Row) error
	Saved                                   func(*Ctx, int64, bool)
	NoCreate                                bool
	Show                                    func(*Ctx, Row) error // replaces the default record page
	Order                                   string
}

// hide removes values that the current role may not see.
func (rs *Resource) hide(c *Ctx, rows ...Row) {
	for _, f := range rs.Fields {
		if f.Min != "" && !c.Can(f.Min) {
			for _, r := range rows {
				r[f.Name] = ""
			}
		}
	}
}

// NameField is the column used as the record title.
func (rs *Resource) NameField() string { return rs.Fields[0].Name }

func (rs *Resource) isSecret(k string) bool {
	return slices.ContainsFunc(rs.Fields, func(f Field) bool { return f.Name == k && f.Type == "secret" })
}

// Mask hides sealed values before records leave the server.
func (rs *Resource) Mask(rows ...Row) {
	for _, r := range rows {
		for _, f := range rs.Fields {
			if f.Type == "secret" && r.S(f.Name) != "" {
				r[f.Name] = "stored"
			}
		}
	}
}

// Public returns the columns the REST API may show: declared fields and record metadata.
func (rs *Resource) Public(r Row) Row {
	rs.Mask(r)
	out := Row{}
	for _, k := range []string{"id", "created_by", "created_at", "updated_at"} {
		if v, ok := r[k]; ok {
			out[k] = v
		}
	}
	for _, f := range rs.Fields {
		out[f.Name] = r[f.Name]
	}
	return out
}

// hostChanged reports whether an existing record now points to another address.
func (rs *Resource) hostChanged(old, rec Row) bool {
	return old != nil && slices.ContainsFunc(rs.Fields, func(f Field) bool { return f.Type == "url" && !f.Internal && old.S(f.Name) != rec.S(f.Name) })
}

// Listed returns the fields shown in tables.
func (rs *Resource) Listed() []Field {
	out := []Field{}
	for _, f := range rs.Fields {
		if f.List {
			out = append(out, f)
		}
	}
	return out
}

// Editable returns the fields shown in forms.
func (rs *Resource) Editable() []Field {
	out := []Field{}
	for _, f := range rs.Fields {
		if !f.Internal {
			out = append(out, f)
		}
	}
	return out
}

func (a *App) resource(key string) *Resource {
	for _, r := range a.Resources {
		if r.Key == key {
			return r
		}
	}
	return nil
}

// AddResource creates the table, pages and API of a module.
func (a *App) AddResource(rs *Resource) error {
	if rs.Write == "" {
		rs.Write = "editor"
	}
	if rs.Order == "" {
		rs.Order = "id DESC"
	}
	cols := []string{"id INTEGER PRIMARY KEY AUTOINCREMENT", "workspace_id INTEGER NOT NULL", "created_by INTEGER NOT NULL DEFAULT 0", "created_at INTEGER NOT NULL", "updated_at INTEGER NOT NULL DEFAULT 0"}
	typ := func(f Field) string {
		if slices.Contains([]string{"number", "money", "bool", "ref"}, f.Type) {
			return f.Name + " INTEGER NOT NULL DEFAULT 0"
		}
		return f.Name + " TEXT NOT NULL DEFAULT ''"
	}
	for _, f := range rs.Fields {
		cols = append(cols, typ(f))
	}
	if _, err := a.DB.Exec("CREATE TABLE IF NOT EXISTS " + rs.Key + "(" + strings.Join(cols, ",") + "); CREATE INDEX IF NOT EXISTS ix_" + rs.Key + "_ws ON " + rs.Key + "(workspace_id,id)"); err != nil {
		return err
	}
	have, err := a.DB.All("SELECT name FROM pragma_table_info(?)", rs.Key)
	if err != nil {
		return err
	}
	for _, f := range rs.Fields {
		if !slices.ContainsFunc(have, func(r Row) bool { return r.S("name") == f.Name }) {
			if _, err := a.DB.Exec("ALTER TABLE " + rs.Key + " ADD COLUMN " + typ(f)); err != nil {
				return err
			}
		}
	}
	a.Resources = append(a.Resources, rs)
	base := "/app/" + rs.Key
	a.Member("GET "+base, "viewer", func(c *Ctx) error {
		pg := max(1, Row{"n": c.F("page")}.I("n"))
		rows, total, err := a.listResource(rs, c.WSID(), c.F("q"), c.F("filter"), pg, 25)
		if err != nil {
			return err
		}
		rs.hide(c, rows...)
		a.resolveRefs(rs, c.WSID(), rows)
		var filter *Field
		for i, f := range rs.Fields {
			if f.Type == "select" && f.List {
				filter = &rs.Fields[i]
				break
			}
		}
		return c.Render("res_list", Row{"Title": rs.Title, "Res": rs, "Rows": rows, "Total": total, "Q": c.F("q"), "Filter": filter, "FilterValue": c.F("filter"), "Page": pg, "Next": pg + 1, "Prev": pg - 1, "More": total > pg*25, "Write": c.Can(rs.Write)})
	})
	a.Member("GET "+base+"/export.csv", "viewer", func(c *Ctx) error {
		rows, _, err := a.listResource(rs, c.WSID(), "", "", 1, 100000)
		if err != nil {
			return err
		}
		rs.hide(c, rows...)
		c.W.Header().Set("Content-Type", "text/csv; charset=utf-8")
		c.W.Header().Set("Content-Disposition", `attachment; filename="`+rs.Key+`.csv"`)
		w := csv.NewWriter(c.W)
		head := []string{"id"}
		for _, f := range rs.Fields {
			head = append(head, f.Name)
		}
		_ = w.Write(append(head, "created_at"))
		for _, r := range rows {
			rec := []string{r.S("id")}
			for _, f := range rs.Fields {
				rec = append(rec, csvSafe(r.S(f.Name)))
			}
			_ = w.Write(append(rec, stamp(r["created_at"], time.RFC3339)))
		}
		w.Flush()
		return w.Error()
	})
	a.Member("GET "+base+"/new", rs.Write, func(c *Ctx) error {
		if rs.NoCreate {
			return ErrNotFound
		}
		r := Row{}
		for _, f := range rs.Fields {
			r[f.Name] = f.Default
		}
		return c.Render("res_form", Row{"Title": "New " + rs.Singular, "Res": rs, "Rec": r, "Refs": a.refOptions(rs, c.WSID())})
	})
	a.Member("POST "+base, rs.Write, func(c *Ctx) error {
		if rs.NoCreate {
			return ErrNotFound
		}
		id, err := a.saveResource(c, rs, 0, c.F)
		if err != nil {
			return err
		}
		return c.Go(fmt.Sprintf("%s/%d", base, id), "Created.")
	})
	a.Member("GET "+base+"/{id}", "viewer", func(c *Ctx) error {
		r, err := a.Record(rs.Key, c.WSID(), c.ID("id"))
		if err != nil {
			return err
		}
		rs.Mask(r)
		rs.hide(c, r)
		a.resolveRefs(rs, c.WSID(), []Row{r})
		if rs.Show != nil {
			return rs.Show(c, r)
		}
		return c.Render("res_show", Row{"Title": r.S(rs.NameField()), "Res": rs, "Rec": r, "Write": c.Can(rs.Write)})
	})
	a.Member("GET "+base+"/{id}/edit", rs.Write, func(c *Ctx) error {
		r, err := a.Record(rs.Key, c.WSID(), c.ID("id"))
		if err != nil {
			return err
		}
		rs.Mask(r)
		rs.hide(c, r)
		return c.Render("res_form", Row{"Title": "Edit " + rs.Singular, "Res": rs, "Rec": r, "Refs": a.refOptions(rs, c.WSID())})
	})
	a.Member("POST "+base+"/{id}", rs.Write, func(c *Ctx) error {
		if _, err := a.saveResource(c, rs, c.ID("id"), c.F); err != nil {
			return err
		}
		return c.Go(base+"/"+c.R.PathValue("id"), "Saved.")
	})
	a.Member("POST "+base+"/{id}/delete", rs.Write, func(c *Ctx) error {
		_, err := a.DB.Run("DELETE FROM "+rs.Key+" WHERE id=? AND workspace_id=?", c.ID("id"), c.WSID())
		if err != nil {
			return err
		}
		c.Audit(rs.Key+".delete", c.R.PathValue("id"))
		return c.Go(base, "Deleted.")
	})
	for _, ac := range rs.Actions {
		a.Member("POST "+base+"/{id}/do/"+ac.Name, ac.Min, func(c *Ctx) error {
			r, err := a.Record(rs.Key, c.WSID(), c.ID("id"))
			if err != nil {
				return err
			}
			to, err := ac.Do(c, r)
			if err != nil {
				return err
			}
			c.Audit(rs.Key+"."+ac.Name, c.R.PathValue("id"))
			if to == "" {
				to = base + "/" + c.R.PathValue("id")
			}
			return c.Go(to, ac.Label+": done.")
		})
	}
	a.API("GET /api/v1/"+rs.Key, "viewer", func(c *Ctx) error {
		pg := max(1, Row{"n": c.F("page")}.I("n"))
		rows, total, err := a.listResource(rs, c.WSID(), c.F("q"), c.F("filter"), pg, 50)
		if err != nil {
			return err
		}
		rs.hide(c, rows...)
		for i, r := range rows {
			rows[i] = rs.Public(r)
		}
		return c.JSON(200, Row{"data": rows, "total": total, "page": pg})
	})
	a.API("GET /api/v1/"+rs.Key+"/{id}", "viewer", func(c *Ctx) error {
		r, err := a.Record(rs.Key, c.WSID(), c.ID("id"))
		if err != nil {
			return err
		}
		rs.hide(c, r)
		return c.JSON(200, rs.Public(r))
	})
	write := func(id func(*Ctx) int64, code int) Handler {
		return func(c *Ctx) error {
			var in map[string]any
			if json.NewDecoder(c.R.Body).Decode(&in) != nil {
				return UserError("Send a JSON object.")
			}
			n := id(c)
			var old Row
			if n > 0 {
				var err error
				if old, err = a.Record(rs.Key, c.WSID(), n); err != nil {
					return err
				}
			}
			get := func(k string) string {
				v, ok := in[k]
				if !ok {
					if rs.isSecret(k) {
						return ""
					}
					return old.S(k)
				}
				if b, isBool := v.(bool); isBool {
					if b {
						return "1"
					}
					return ""
				}
				return strings.TrimSpace(Row{"v": v}.S("v"))
			}
			n, err := a.saveResource(c, rs, n, get)
			if err != nil {
				return err
			}
			r, err := a.Record(rs.Key, c.WSID(), n)
			if err != nil {
				return err
			}
			rs.hide(c, r)
			return c.JSON(code, rs.Public(r))
		}
	}
	if !rs.NoCreate {
		a.API("POST /api/v1/"+rs.Key, rs.Write, write(func(*Ctx) int64 { return 0 }, 201))
	}
	a.API("PATCH /api/v1/"+rs.Key+"/{id}", rs.Write, write(func(c *Ctx) int64 { return c.ID("id") }, 200))
	a.API("DELETE /api/v1/"+rs.Key+"/{id}", rs.Write, func(c *Ctx) error {
		_, err := a.DB.Run("DELETE FROM "+rs.Key+" WHERE id=? AND workspace_id=?", c.ID("id"), c.WSID())
		if err != nil {
			return err
		}
		c.W.WriteHeader(204)
		return nil
	})
	return nil
}

// csvSafe stops spreadsheet programs from running cell text as a formula.
func csvSafe(s string) string {
	t := strings.TrimLeft(s, " \t\r\n\u00a0\ufeff\u3000") // a spreadsheet may drop these before it looks for a formula
	if t != "" && strings.ContainsRune("=+-@＝＋－＠", []rune(t)[0]) || s != "" && strings.ContainsRune("\t\r", rune(s[0])) {
		if _, err := strconv.ParseFloat(s, 64); err != nil {
			return "'" + s
		}
	}
	return s
}

// Record loads one record of a workspace.
func (a *App) Record(table string, ws, id int64) (Row, error) {
	r, err := a.DB.One("SELECT * FROM "+table+" WHERE id=? AND workspace_id=?", id, ws)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, ErrNotFound
	}
	return r, nil
}

func (a *App) listResource(rs *Resource, ws int64, q, filter string, pg, size int64) ([]Row, int64, error) {
	where, args := "workspace_id=?", []any{ws}
	if q != "" {
		parts := []string{}
		for _, f := range rs.Fields {
			if f.Type == "text" || f.Type == "textarea" || f.Type == "url" {
				parts = append(parts, f.Name+" LIKE ?")
				args = append(args, "%"+q+"%")
			}
		}
		where += " AND (" + strings.Join(parts, " OR ") + ")"
	}
	if filter != "" {
		for _, f := range rs.Fields {
			if f.Type == "select" && f.List {
				where += " AND " + f.Name + "=?"
				args = append(args, filter)
				break
			}
		}
	}
	total := a.DB.Int("SELECT COUNT(*) FROM "+rs.Key+" WHERE "+where, args...)
	rows, err := a.DB.All("SELECT * FROM "+rs.Key+" WHERE "+where+" ORDER BY "+rs.Order+" LIMIT ? OFFSET ?", append(args, size, (pg-1)*size)...)
	rs.Mask(rows...)
	return rows, total, err
}

func (a *App) refOptions(rs *Resource, ws int64) map[string][]Row {
	out := map[string][]Row{}
	for _, f := range rs.Fields {
		if f.Type == "ref" {
			t := a.resource(f.Ref)
			out[f.Name], _ = a.DB.All("SELECT id,"+t.NameField()+" AS label FROM "+t.Key+" WHERE workspace_id=? ORDER BY 2 LIMIT 500", ws)
		}
	}
	return out
}

func (a *App) resolveRefs(rs *Resource, ws int64, rows []Row) {
	for name, opts := range a.refOptions(rs, ws) {
		m := map[int64]string{}
		for _, o := range opts {
			m[o.I("id")] = o.S("label")
		}
		for _, r := range rows {
			r[name+"_label"] = m[r.I(name)]
		}
	}
}

func (a *App) saveResource(c *Ctx, rs *Resource, id int64, get func(string) string) (int64, error) {
	ws, rec := c.WSID(), Row{}
	var old Row
	if id > 0 {
		var err error
		if old, err = a.Record(rs.Key, ws, id); err != nil {
			return 0, err
		}
	} else if lim, ok := a.PlanOf(c.WS).Limits[rs.Limit]; ok && rs.Limit != "" && lim >= 0 && a.DB.Int("SELECT COUNT(*) FROM "+rs.Key+" WHERE workspace_id=?", ws) >= lim {
		return 0, UserError(fmt.Sprintf("Your plan includes %d %s. Upgrade to add more.", lim, strings.ToLower(rs.Title)))
	}
	for _, f := range rs.Fields {
		if f.Internal {
			continue
		}
		v := get(f.Name)
		if v == "" && id == 0 && f.Type != "bool" {
			v = f.Default
		}
		if f.Required && (v == "" || (f.Type == "ref" && v == "0")) {
			return 0, UserError(f.Label + " is required.")
		}
		if len(v) > 200000 || (f.Type == "text" && len(v) > 500) {
			return 0, UserError(f.Label + " is too long.")
		}
		switch f.Type {
		case "number":
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil && v != "" {
				return 0, UserError(f.Label + " must be a whole number.")
			}
			rec[f.Name] = n
		case "money":
			x, err := strconv.ParseFloat(v, 64)
			if (err != nil && v != "") || x < 0 || x > 1e10 {
				return 0, UserError(f.Label + " must be an amount.")
			}
			if c.R.Header.Get("Authorization") != "" {
				rec[f.Name] = int64(x) // the API uses cents
			} else {
				rec[f.Name] = int64(x*100 + 0.5)
			}
		case "bool":
			rec[f.Name] = 0
			if v == "1" || v == "on" || v == "true" {
				rec[f.Name] = 1
			}
		case "select":
			if v != "" && !slices.Contains(f.Options, v) {
				return 0, UserError(f.Label + " has an unknown value.")
			}
			rec[f.Name] = v
		case "ref":
			n, _ := strconv.ParseInt(v, 10, 64)
			if n > 0 {
				if _, err := a.Record(f.Ref, ws, n); err != nil {
					return 0, UserError(f.Label + " does not exist.")
				}
			}
			rec[f.Name] = n
		case "date":
			if _, err := time.Parse("2006-01-02", v); err != nil && v != "" {
				return 0, UserError(f.Label + " must be a date.")
			}
			rec[f.Name] = v
		case "url":
			if v != "" && !strings.HasPrefix(v, "http://") && !strings.HasPrefix(v, "https://") {
				return 0, UserError(f.Label + " must start with http:// or https://.")
			}
			rec[f.Name] = v
		case "secret":
			if v != "" {
				rec[f.Name] = a.Seal(v)
			}
		default:
			rec[f.Name] = v
		}
	}
	if rs.hostChanged(old, rec) {
		for _, f := range rs.Fields {
			if f.Type == "secret" && rec[f.Name] == nil {
				rec[f.Name] = "" // never send a stored secret to a different address
			}
		}
	}
	if rs.Check != nil {
		rec["id"] = id
		if err := rs.Check(c, rec); err != nil {
			return 0, err
		}
		delete(rec, "id")
	}
	rec["updated_at"] = Now()
	isNew := id == 0
	if isNew {
		rec["workspace_id"], rec["created_by"], rec["created_at"] = ws, c.UID(), Now()
		n, err := a.DB.Insert(rs.Key, rec)
		if err != nil {
			return 0, err
		}
		id = n
		c.Audit(rs.Key+".create", rec.S(rs.NameField()))
	} else {
		sets, args := []string{}, []any{}
		for k, v := range rec {
			sets, args = append(sets, k+"=?"), append(args, v)
		}
		if _, err := a.DB.Run("UPDATE "+rs.Key+" SET "+strings.Join(sets, ",")+" WHERE id=? AND workspace_id=?", append(args, id, ws)...); err != nil {
			return 0, err
		}
		c.Audit(rs.Key+".update", rec.S(rs.NameField()))
	}
	if rs.Saved != nil {
		rs.Saved(c, id, isNew)
	}
	return id, nil
}

// API registers a bearer-key route.
func (a *App) API(pattern, min string, h Handler) {
	a.Mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		c := &Ctx{W: w, R: r, App: a}
		key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		var k Row
		if ok {
			k, _ = a.DB.One("SELECT * FROM api_keys WHERE hash=?", Hash(key))
		}
		if k == nil {
			_ = c.JSON(401, Row{"error": "missing or invalid API key"})
			return
		}
		// a key is never worth more than the person who created it
		if m, _ := a.DB.One("SELECT m.role FROM members m JOIN users u ON u.id=m.user_id AND u.status='active' WHERE m.workspace_id=? AND m.user_id=?", k.I("workspace_id"), k.I("created_by")); m == nil || rank[m.S("role")] < rank[k.S("role")] {
			_ = c.JSON(401, Row{"error": "this key stopped working because the person who created it left or lost the role"})
			return
		}
		if !a.limit.allow("api:"+k.S("id"), 120, time.Minute) {
			_ = c.JSON(429, Row{"error": "rate limit reached: 120 requests per minute"})
			return
		}
		_, _ = a.DB.Run("UPDATE api_keys SET last_used=? WHERE id=?", Now(), k.I("id"))
		c.WS, _ = a.DB.One("SELECT * FROM workspaces WHERE id=?", k.I("workspace_id"))
		c.User, _ = a.DB.One("SELECT * FROM users WHERE id=?", k.I("created_by"))
		c.Role = k.S("role")
		if c.WS == nil || c.WS.S("status") != "active" {
			_ = c.JSON(403, Row{"error": "workspace is not active"})
			return
		}
		if !c.Can(min) {
			_ = c.JSON(403, Row{"error": "this key is read-only"})
			return
		}
		if err := h(c); err != nil {
			if ue, isUser := err.(UserError); isUser {
				_ = c.JSON(422, Row{"error": ue.Error()})
			} else if err == ErrNotFound {
				_ = c.JSON(404, Row{"error": "not found"})
			} else {
				_ = c.JSON(500, Row{"error": "internal error"})
			}
		}
	})
}
