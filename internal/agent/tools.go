package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	dropRe  = regexp.MustCompile(`(?is)<(script|style|noscript|svg|nav|footer|header|form)\b.*?</(script|style|noscript|svg|nav|footer|header|form)>|<!--.*?-->`)
	blockRe = regexp.MustCompile(`(?i)</?(p|div|br|li|h[1-6]|tr|section|article)[^>]*>`)
	tagRe   = regexp.MustCompile(`<[^>]*>`)
	spaceRe = regexp.MustCompile(`[ \t\x{00a0}]+`)
	titleRe = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	bodyRe  = regexp.MustCompile(`(?i)<body`)
)

// Text converts an HTML page to readable text.
func Text(h string) string {
	title := ""
	if m := titleRe.FindStringSubmatch(h); m != nil {
		title = strings.TrimSpace(html.UnescapeString(m[1]))
	}
	if at := bodyRe.FindStringIndex(h); at != nil {
		h = h[at[0]:]
	}
	h = tagRe.ReplaceAllString(blockRe.ReplaceAllString(dropRe.ReplaceAllString(h, " "), "\n"), "")
	out := []string{}
	if title != "" {
		out = append(out, title)
	}
	for _, l := range strings.Split(html.UnescapeString(h), "\n") {
		if l = strings.TrimSpace(spaceRe.ReplaceAllString(l, " ")); l != "" {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

func get(ctx context.Context, u string, private bool) (string, string, error) {
	p, err := url.Parse(u)
	if err != nil || (p.Scheme != "http" && p.Scheme != "https") {
		return "", "", errors.New("use a full http or https address")
	}
	rq, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return "", "", err
	}
	rq.Header.Set("User-Agent", "Mozilla/5.0 (compatible; WorkspaceAgent/1.0)")
	rs, err := Client(private, 25*time.Second).Do(rq)
	if err != nil {
		return "", "", err
	}
	defer rs.Body.Close()
	b, err := io.ReadAll(io.LimitReader(rs.Body, 3<<20))
	if err != nil {
		return "", "", err
	}
	if rs.StatusCode >= 400 {
		return "", "", fmt.Errorf("the site answered with status %d", rs.StatusCode)
	}
	return string(b), rs.Header.Get("Content-Type"), nil
}

// ReadPage fetches a public page as text.
func ReadPage(private bool) Tool {
	return Tool{"read_page", "Read a public web page and return its text.", map[string]string{"url": "Full http(s) address"}, func(ctx context.Context, a map[string]string) (string, error) {
		b, ct, err := get(ctx, a["url"], private)
		if err != nil {
			return "", err
		}
		if strings.Contains(ct, "html") || strings.HasPrefix(strings.TrimSpace(b), "<") {
			b = Text(b)
		} else if ct != "" && !strings.HasPrefix(ct, "text/") && !strings.Contains(ct, "json") && !strings.Contains(ct, "xml") {
			return "", fmt.Errorf("cannot read %s content", ct)
		}
		return cut(b, 8000), nil
	}}
}

// Encyclopedia searches Wikipedia through its public API.
func Encyclopedia() Tool {
	return Tool{"search_encyclopedia", "Search Wikipedia and return short extracts with links.", map[string]string{"query": "Topic to look up"}, func(ctx context.Context, a map[string]string) (string, error) {
		b, _, err := get(ctx, "https://en.wikipedia.org/w/api.php?action=query&format=json&generator=search&gsrlimit=3&prop=extracts|info&inprop=url&exintro=1&explaintext=1&exlimit=3&gsrsearch="+url.QueryEscape(cut(a["query"], 250)), false)
		if err != nil {
			return "", err
		}
		var d struct {
			Query struct {
				Pages map[string]struct {
					Title, Extract, Fullurl string
					Index                   int
				}
			}
		}
		if err := json.Unmarshal([]byte(b), &d); err != nil {
			return "", err
		}
		out := make([]string, 0, 3)
		for i := 1; i <= 3; i++ {
			for _, p := range d.Query.Pages {
				if p.Index == i {
					out = append(out, p.Title+"\n"+cut(strings.TrimSpace(p.Extract), 700)+"\nSource: "+p.Fullurl)
				}
			}
		}
		if len(out) == 0 {
			return "No matching articles.", nil
		}
		return strings.Join(out, "\n\n"), nil
	}}
}

// Clock returns the time in a zone.
func Clock() Tool {
	return Tool{"current_time", "Return the current date and time.", map[string]string{"timezone": "IANA zone such as Asia/Dhaka"}, func(_ context.Context, a map[string]string) (string, error) {
		l, err := time.LoadLocation(a["timezone"])
		if err != nil {
			return "", errors.New("unknown time zone")
		}
		return time.Now().In(l).Format("Monday, 2 January 2006 15:04 MST"), nil
	}}
}

// Calculator evaluates arithmetic.
func Calculator() Tool {
	return Tool{"calculate", "Evaluate arithmetic with + - * / % ^ and parentheses.", map[string]string{"expression": "Arithmetic expression"}, func(_ context.Context, a map[string]string) (string, error) {
		v, err := Eval(a["expression"])
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(a["expression"]) + " = " + strconv.FormatFloat(v, 'f', -1, 64), nil
	}}
}

type parser struct {
	s     string
	i     int
	depth int
}

// Eval computes an arithmetic expression.
func Eval(s string) (float64, error) {
	s = strings.NewReplacer(" ", "", ",", "", "\t", "").Replace(s)
	if s == "" || len(s) > 500 {
		return 0, errors.New("enter an expression of up to 500 characters")
	}
	p := &parser{s: s}
	v, err := p.sum()
	if err != nil {
		return 0, err
	}
	if p.i != len(s) {
		return 0, fmt.Errorf("unexpected %q", s[p.i:])
	}
	if math.IsInf(v, 0) || math.IsNaN(v) {
		return 0, errors.New("the result is not a finite number")
	}
	return v, nil
}

func (p *parser) peek() byte {
	if p.i < len(p.s) {
		return p.s[p.i]
	}
	return 0
}

func (p *parser) sum() (float64, error) {
	v, err := p.product()
	for err == nil && (p.peek() == '+' || p.peek() == '-') {
		op := p.peek()
		p.i++
		var r float64
		if r, err = p.product(); op == '+' {
			v += r
		} else {
			v -= r
		}
	}
	return v, err
}

func (p *parser) product() (float64, error) {
	v, err := p.unary()
	for err == nil && (p.peek() == '*' || p.peek() == '/' || p.peek() == '%') {
		op := p.peek()
		p.i++
		var r float64
		if r, err = p.unary(); err != nil {
			break
		}
		switch {
		case op == '*':
			v *= r
		case r == 0:
			return 0, errors.New("division by zero")
		case op == '/':
			v /= r
		default:
			v = math.Mod(v, r)
		}
	}
	return v, err
}

func (p *parser) unary() (float64, error) {
	if p.depth++; p.depth > 200 {
		return 0, errors.New("the expression is nested too deeply")
	}
	defer func() { p.depth-- }()
	if p.peek() == '-' {
		p.i++
		v, err := p.unary()
		return -v, err
	}
	v, err := p.atom()
	if err == nil && p.peek() == '^' {
		p.i++
		r, e := p.unary()
		return math.Pow(v, r), e
	}
	return v, err
}

func (p *parser) atom() (float64, error) {
	if p.peek() == '(' {
		p.i++
		v, err := p.sum()
		if err != nil {
			return 0, err
		}
		if p.peek() != ')' {
			return 0, errors.New("missing closing parenthesis")
		}
		p.i++
		return v, nil
	}
	st := p.i
	for p.peek() >= '0' && p.peek() <= '9' || p.peek() == '.' {
		p.i++
	}
	if st == p.i {
		return 0, errors.New("a number is missing")
	}
	return strconv.ParseFloat(p.s[st:p.i], 64)
}

// Terms splits text into searchable words.
func Terms(s string) []string {
	stop := " the a an and or of to in on for is are was were be it this that with my your i you we me do does what who how when please about from "
	out := []string{}
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r > 127) }) {
		if len(w) > 1 && !strings.Contains(stop, " "+w+" ") {
			out = append(out, w)
		}
	}
	return out
}

// Overlap scores how many query terms appear in text, from 0 to 1.
func Overlap(query, text string) float64 {
	q, set, hit := Terms(query), map[string]bool{}, 0
	for _, w := range Terms(text) {
		set[w] = true
	}
	for _, w := range q {
		if set[w] {
			hit++
		}
	}
	if len(q) == 0 {
		return 0
	}
	return float64(hit) / float64(len(q))
}
