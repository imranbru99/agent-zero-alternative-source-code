package platform

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

func (a *App) plan(key string) (Plan, bool) {
	for _, p := range a.Brand.Plans {
		if p.Key == key {
			return p, true
		}
	}
	return Plan{}, false
}

// MarkPaid settles an invoice once and activates its plan for a month.
func (a *App) MarkPaid(id int64, ref string) error {
	tx, err := a.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec("UPDATE invoices SET status='paid',paid_at=?,reference=CASE WHEN ?='' THEN reference ELSE ? END WHERE id=? AND status='pending'", Now(), ref, ref, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil
	}
	var ws, until int64
	var plan, cur string
	if err := tx.QueryRow("SELECT i.workspace_id,i.plan,w.plan,COALESCE(w.plan_until,0) FROM invoices i JOIN workspaces w ON w.id=i.workspace_id WHERE i.id=?", id).Scan(&ws, &plan, &cur, &until); err != nil {
		return err
	}
	start := time.Now()
	if cur == plan && until > start.Unix() {
		start = time.Unix(until, 0)
	}
	if _, err := tx.Exec("UPDATE workspaces SET plan=?,plan_until=? WHERE id=?", plan, start.AddDate(0, 1, 0).Unix(), ws); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	a.NotifyWorkspace(ws, "manager", "Payment received. Your plan is active.", "/app/billing")
	return nil
}

func (a *App) billingRoutes() {
	a.Member("GET /app/billing", "manager", func(c *Ctx) error {
		inv, err := a.DB.All("SELECT * FROM invoices WHERE workspace_id=? ORDER BY id DESC", c.WSID())
		if err != nil {
			return err
		}
		p := a.PlanOf(c.WS)
		use := []Row{}
		for k, label := range a.Brand.Metrics {
			use = append(use, Row{"Label": label, "Used": a.Used(c.WSID(), k), "Limit": p.Limits[k]})
		}
		return c.Render("billing", Row{"Title": "Billing", "Plan": p, "Invoices": inv, "Usage": use, "Card": a.Cfg.StripeKey != "", "Instructions": a.Setting("payment_instructions", "Send the invoice amount by bank transfer and enter the transfer reference on the invoice. An administrator confirms the payment.")})
	})
	a.Member("POST /app/billing/checkout", "owner", func(c *Ctx) error {
		p, ok := a.plan(c.F("plan"))
		if !ok {
			return UserError("Choose a valid plan.")
		}
		if p.Price == 0 {
			_, _ = a.DB.Run("UPDATE workspaces SET plan=?,plan_until=NULL WHERE id=?", p.Key, c.WSID())
			c.Audit("billing.plan", p.Key)
			return c.Go("/app/billing", "You are now on the "+p.Name+" plan.")
		}
		card := c.F("method") == "card" && a.Cfg.StripeKey != ""
		method := "manual"
		if card {
			method = "card"
		}
		_, _ = a.DB.Run("UPDATE invoices SET status='void' WHERE workspace_id=? AND status='pending' AND reference=''", c.WSID())
		id, err := a.DB.Insert("invoices", Row{"workspace_id": c.WSID(), "plan": p.Key, "amount": p.Price, "method": method, "created_at": Now()})
		if err != nil {
			return err
		}
		c.Audit("billing.invoice", fmt.Sprintf("#%d %s", id, p.Key))
		if card {
			u, err := a.stripeCheckout(c, id, p)
			if err != nil {
				return UserError("Card checkout is unavailable right now. Use manual payment instead.")
			}
			http.Redirect(c.W, c.R, u, http.StatusSeeOther)
			return nil
		}
		return c.Go(fmt.Sprintf("/app/invoices/%d", id), "Invoice created.")
	})
	a.Member("GET /app/invoices/{id}", "manager", func(c *Ctx) error {
		i, _ := a.DB.One("SELECT i.*,w.name AS workspace FROM invoices i JOIN workspaces w ON w.id=i.workspace_id WHERE i.id=? AND i.workspace_id=?", c.ID("id"), c.WSID())
		if i == nil {
			return ErrNotFound
		}
		p, _ := a.plan(i.S("plan"))
		return c.Render("invoice", Row{"Title": fmt.Sprintf("Invoice %05d", i.I("id")), "Inv": i, "Plan": p, "Instructions": a.Setting("payment_instructions", "Send the invoice amount by bank transfer, then enter the transfer reference below. An administrator confirms the payment.")})
	})
	a.Member("POST /app/invoices/{id}/reference", "owner", func(c *Ctx) error {
		if c.F("reference") == "" {
			return UserError("Enter the payment reference.")
		}
		_, err := a.DB.Run("UPDATE invoices SET reference=? WHERE id=? AND workspace_id=? AND status='pending'", Trunc(120, c.F("reference")), c.ID("id"), c.WSID())
		if err != nil {
			return err
		}
		return c.Go("/app/invoices/"+c.R.PathValue("id"), "Reference saved. An administrator will confirm the payment.")
	})
	a.Mux.HandleFunc("POST /webhooks/stripe", a.stripeWebhook)
}

func (a *App) stripeCheckout(c *Ctx, id int64, p Plan) (string, error) {
	v := url.Values{"mode": {"payment"}, "success_url": {a.Cfg.BaseURL + "/app/billing"}, "cancel_url": {a.Cfg.BaseURL + "/app/billing"}, "client_reference_id": {strconv.FormatInt(id, 10)},
		"line_items[0][quantity]": {"1"}, "line_items[0][price_data][currency]": {"usd"}, "line_items[0][price_data][unit_amount]": {strconv.FormatInt(p.Price, 10)}, "line_items[0][price_data][product_data][name]": {a.Brand.Name + " " + p.Name + " (1 month)"}}
	rq, _ := http.NewRequestWithContext(c.R.Context(), "POST", "https://api.stripe.com/v1/checkout/sessions", strings.NewReader(v.Encode()))
	rq.SetBasicAuth(a.Cfg.StripeKey, "")
	rq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rs, err := (&http.Client{Timeout: 20 * time.Second}).Do(rq)
	if err != nil {
		return "", err
	}
	defer rs.Body.Close()
	var out struct{ URL string }
	if err := json.NewDecoder(io.LimitReader(rs.Body, 1<<20)).Decode(&out); err != nil || rs.StatusCode != 200 || !strings.HasPrefix(out.URL, "https://checkout.stripe.com/") {
		return "", errors.New("checkout session rejected")
	}
	return out.URL, nil
}

func validStripeSignature(secret, header string, body []byte, now time.Time) bool {
	var ts string
	sigs := []string{}
	for _, p := range strings.Split(header, ",") {
		k, v, _ := strings.Cut(p, "=")
		if k == "t" {
			ts = v
		} else if k == "v1" {
			sigs = append(sigs, v)
		}
	}
	n, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || secret == "" || now.Sub(time.Unix(n, 0)).Abs() > 5*time.Minute {
		return false
	}
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(ts + "."))
	m.Write(body)
	want := hex.EncodeToString(m.Sum(nil))
	for _, s := range sigs {
		if hmac.Equal([]byte(s), []byte(want)) {
			return true
		}
	}
	return false
}

func (a *App) stripeWebhook(w http.ResponseWriter, r *http.Request) {
	b, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil || !validStripeSignature(a.Cfg.StripeWebhookSecret, r.Header.Get("Stripe-Signature"), b, time.Now()) {
		http.Error(w, "invalid signature", 400)
		return
	}
	var ev struct {
		Type string
		Data struct {
			Object struct {
				ID            string
				Reference     string `json:"client_reference_id"`
				PaymentStatus string `json:"payment_status"`
				AmountTotal   int64  `json:"amount_total"`
			}
		}
	}
	if json.Unmarshal(b, &ev) != nil {
		http.Error(w, "invalid body", 400)
		return
	}
	o := ev.Data.Object
	if ev.Type == "checkout.session.completed" && o.PaymentStatus == "paid" {
		id, _ := strconv.ParseInt(o.Reference, 10, 64)
		if a.DB.Int("SELECT amount FROM invoices WHERE id=?", id) == o.AmountTotal {
			if err := a.MarkPaid(id, o.ID); err != nil {
				http.Error(w, "retry", 500)
				return
			}
		}
	}
	w.WriteHeader(200)
}
