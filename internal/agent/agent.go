// Package agent runs goals step by step with tools. It uses any
// OpenAI-compatible model, or a rule-based planner when no model is connected.
package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// Model is a chat-completions endpoint.
type Model struct {
	ID              int64 // optional caller reference, returned in Result
	Base, Key, Name string
	AllowPrivate    bool
	Temperature     *float64
	MaxTokens       int64
}

// Ready reports whether a model is connected.
func (m Model) Ready() bool { return m.Base != "" && m.Name != "" }

// Message is one chat message.
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

// ToolCall is a function request made by the model.
type ToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// Tool is a capability the agent may call. Params maps an argument to its description.
type Tool struct {
	Name, Desc string
	Params     map[string]string
	Run        func(ctx context.Context, args map[string]string) (string, error)
}

// Step is one visible action of a run.
type Step struct {
	Kind, Title, Input, Output string // Kind: plan, tool, answer, error
	Millis                     int64
	Tokens                     int64
}

// Task is the work given to the agent.
type Task struct {
	System, Goal string
	History      []Message
	Tools        []Tool
	MaxSteps     int
	Plan         []Move // fixed plan for the built-in planner
}

// Move is one planned tool call.
type Move struct {
	Tool, Label string
	Args        map[string]string
}

// Result is the final outcome.
type Result struct {
	Answer, Engine string
	Tokens         int64
	ModelID        int64
}

// idleFor is how long an unused connection stays open.
var idleFor = 30 * time.Second

// Client returns an HTTP client that refuses private addresses unless allowed.
func Client(allowPrivate bool, timeout time.Duration) *http.Client {
	d := &net.Dialer{Timeout: 10 * time.Second}
	if !allowPrivate {
		d.Control = func(_, addr string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(addr)
			if err != nil {
				return err
			}
			if !publicIP(net.ParseIP(host)) {
				return errPrivate
			}
			return nil
		}
	}
	return &http.Client{Timeout: timeout, Transport: &http.Transport{DialContext: d.DialContext, TLSHandshakeTimeout: 10 * time.Second, ForceAttemptHTTP2: true, IdleConnTimeout: idleFor}}
}

// ModelClient is for requests to a model. It does not follow redirects, because the whole question would be sent again to the new address.
func ModelClient(allowPrivate bool, timeout time.Duration) *http.Client {
	c := Client(allowPrivate, timeout)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c
}

func publicIP(ip net.IP) bool {
	if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	for _, n := range reserved {
		if n.Contains(ip) {
			return false
		}
	}
	return true
}

// reserved lists ranges that are not part of the public internet, and IPv6 ranges that can wrap a private IPv4 address.
var reserved = func() (ns []*net.IPNet) {
	for _, s := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "198.18.0.0/15", "240.0.0.0/4", "::/96", "64:ff9b::/32", "2001::/32", "2002::/16", "fec0::/10"} {
		_, n, err := net.ParseCIDR(s)
		if err != nil {
			panic(err)
		}
		ns = append(ns, n)
	}
	return ns
}()

// Chat sends one request to the model.
func (m Model) Chat(ctx context.Context, msgs []Message, tools []Tool) (Message, int64, error) {
	body := map[string]any{"model": m.Name, "messages": msgs}
	if m.Temperature != nil {
		body["temperature"] = *m.Temperature
	}
	if m.MaxTokens > 0 {
		body["max_tokens"] = m.MaxTokens
	}
	if len(tools) > 0 {
		ts := []any{}
		for _, t := range tools {
			props, req := map[string]any{}, []string{}
			for k, d := range t.Params {
				props[k] = map[string]string{"type": "string", "description": d}
				req = append(req, k)
			}
			ts = append(ts, map[string]any{"type": "function", "function": map[string]any{"name": t.Name, "description": t.Desc, "parameters": map[string]any{"type": "object", "properties": props, "required": req}}})
		}
		body["tools"] = ts
	}
	b, err := json.Marshal(body)
	if err != nil {
		return Message{}, 0, err
	}
	rq, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(m.Base, "/")+"/chat/completions", bytes.NewReader(b))
	if err != nil {
		return Message{}, 0, err
	}
	rq.Header.Set("Content-Type", "application/json")
	if m.Key != "" {
		rq.Header.Set("Authorization", "Bearer "+m.Key)
	}
	rs, err := ModelClient(m.AllowPrivate, 3*time.Minute).Do(rq)
	if err != nil {
		return Message{}, 0, unreachable(err)
	}
	defer rs.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(rs.Body, 8<<20))
	if err != nil {
		return Message{}, 0, unreachable(err)
	}
	if rs.StatusCode != 200 {
		return Message{}, 0, refused(rs.StatusCode, raw)
	}
	var out struct {
		Choices []struct{ Message Message }
		Usage   struct {
			Total int64 `json:"total_tokens"`
		}
	}
	if err := json.Unmarshal(raw, &out); err != nil || len(out.Choices) == 0 {
		return Message{}, 0, unreadable()
	}
	return out.Choices[0].Message, out.Usage.Total, nil
}

func call(ctx context.Context, tools []Tool, name string, args map[string]string) (string, error) {
	for _, t := range tools {
		if t.Name == name {
			c, cancel := context.WithTimeout(ctx, 60*time.Second)
			defer cancel()
			return t.Run(c, args)
		}
	}
	return "", fmt.Errorf("tool %s is not enabled", name)
}

// Run works on the task and reports each step through emit.
func Run(ctx context.Context, m Model, t Task, emit func(Step)) (Result, error) {
	if t.MaxSteps <= 0 {
		t.MaxSteps = 8
	}
	if !m.Ready() {
		return runRules(ctx, t, emit)
	}
	msgs := append([]Message{{Role: "system", Content: t.System}}, t.History...)
	msgs = append(msgs, Message{Role: "user", Content: t.Goal})
	res := Result{Engine: m.Name, ModelID: m.ID}
	for i := 0; i < t.MaxSteps; i++ {
		tools := t.Tools
		if i == t.MaxSteps-1 {
			tools = nil
			msgs = append(msgs, Message{Role: "user", Content: "Give your final answer now with what you have."})
		}
		at := time.Now()
		msg, tok, err := m.Chat(ctx, msgs, tools)
		res.Tokens += tok
		if err != nil {
			return res, err
		}
		if len(msg.ToolCalls) == 0 {
			res.Answer = strings.TrimSpace(msg.Content)
			emit(Step{Kind: "answer", Title: "Wrote the answer", Output: res.Answer, Millis: time.Since(at).Milliseconds(), Tokens: tok})
			return res, nil
		}
		if strings.TrimSpace(msg.Content) != "" {
			emit(Step{Kind: "plan", Title: "Planned the next move", Output: msg.Content, Millis: time.Since(at).Milliseconds(), Tokens: tok})
		}
		msg.Role = "assistant"
		msgs = append(msgs, msg)
		for _, tc := range msg.ToolCalls {
			raw, args := map[string]any{}, map[string]string{}
			_ = json.Unmarshal([]byte(tc.Function.Arguments), &raw)
			for k, v := range raw {
				args[k] = fmt.Sprint(v)
			}
			out := runTool(ctx, t.Tools, tc.Function.Name, args, emit)
			msgs = append(msgs, Message{Role: "tool", ToolCallID: tc.ID, Content: cut(out, 12000)})
		}
	}
	return res, errors.New("the step limit was reached before an answer")
}

func runTool(ctx context.Context, tools []Tool, name string, args map[string]string, emit func(Step)) string {
	at := time.Now()
	out, err := call(ctx, tools, name, args)
	in, _ := json.Marshal(args)
	kind := "tool"
	if err != nil {
		kind, out = "error", "Error: "+err.Error()
	}
	emit(Step{Kind: kind, Title: name, Input: string(in), Output: out, Millis: time.Since(at).Milliseconds()})
	return out
}

var (
	urlRe  = regexp.MustCompile(`https?://[^\s<>"')]+`)
	mathRe = regexp.MustCompile(`[-(]*\d[\d\s.,()+\-*/%^]*[+\-*/%^][\d\s.()+\-*/%^]*[\d)]`)
	memRe  = regexp.MustCompile(`(?i)^\s*(?:please\s+)?remember(?:\s+that)?[:\s]+(.+)`)
	lookRe = regexp.MustCompile(`(?i)^\s*(?:please\s+)?(?:research|look up|find out about|find|who is|who was|what is|what are|what was|tell me about|explain|write a report on|write a brief on|compare|summari[sz]e)\s+(.+?)[.?!]*\s*$`)
	fileRe = regexp.MustCompile(`(?i)\b(report|brief|document|file|save|draft)\b`)
)

func has(ts []Tool, n string) bool {
	for _, t := range ts {
		if t.Name == n {
			return true
		}
	}
	return false
}

// runRules is the built-in planner. It recognises links, sums, notes and
// lookups, runs the matching tools and assembles their real output.
func runRules(ctx context.Context, t Task, emit func(Step)) (Result, error) {
	type move struct {
		tool  string
		args  map[string]string
		label string
	}
	moves, goal := []move{}, strings.TrimSpace(t.Goal)
	add := func(tool, label string, args map[string]string) {
		if has(t.Tools, tool) {
			moves = append(moves, move{tool, args, label})
		}
	}
	if len(t.Plan) > 0 {
		for _, p := range t.Plan {
			add(p.Tool, p.Label, p.Args)
		}
	} else if mm := memRe.FindStringSubmatch(goal); mm != nil {
		add("save_memory", "Save the fact to memory", map[string]string{"text": mm[1]})
	} else {
		add("search_memory", "Check memory for related facts", map[string]string{"query": goal})
		add("load_skill", "Look for a saved skill", map[string]string{"task": goal})
		urls := urlRe.FindAllString(goal, 3)
		for _, u := range urls {
			add("read_page", "Read "+u, map[string]string{"url": strings.TrimRight(u, ".,;")})
		}
		rest := urlRe.ReplaceAllString(goal, "")
		if x := strings.TrimSpace(mathRe.FindString(rest)); x != "" && !regexp.MustCompile(`^\d{4}-\d{1,2}(-\d{1,2})?$`).MatchString(x) {
			add("calculate", "Work out "+x, map[string]string{"expression": x})
		}
		if len(urls) == 0 {
			if mm := lookRe.FindStringSubmatch(strings.Split(goal, "\n")[0]); mm != nil {
				add("search_encyclopedia", "Look up "+cut(mm[1], 80), map[string]string{"query": cut(mm[1], 200)})
			}
		}
		if regexp.MustCompile(`(?i)\b(what time|current time|today'?s date|what day|date today)\b`).MatchString(goal) {
			add("current_time", "Check the clock", map[string]string{"timezone": "UTC"})
		}
	}
	plan := make([]string, len(moves))
	for i, m := range moves {
		plan[i] = fmt.Sprintf("%d. %s", i+1, m.label)
	}
	if len(plan) == 0 {
		plan = []string{"No enabled tool matches this request."}
	}
	emit(Step{Kind: "plan", Title: "Planned the work", Output: strings.Join(plan, "\n")})
	found := []string{}
	for _, m := range moves {
		if err := ctx.Err(); err != nil {
			return Result{Engine: "built-in planner"}, err
		}
		out := runTool(ctx, t.Tools, m.tool, m.args, emit)
		if strings.HasPrefix(out, "No matching") {
			continue
		}
		found = append(found, "## "+m.label+"\n"+cut(out, 2400))
	}
	ans := strings.Join(found, "\n\n")
	if ans == "" {
		ans = "The built-in planner handles links, sums, lookups, dates and \"remember …\" notes, and found nothing to act on here. Connect a language model in Settings for open-ended requests."
	} else if fileRe.MatchString(goal) && has(t.Tools, "write_file") {
		runTool(ctx, t.Tools, "write_file", map[string]string{"name": "report.md", "content": "# " + cut(goal, 120) + "\n\n" + ans + "\n"}, emit)
	}
	emit(Step{Kind: "answer", Title: "Assembled the answer", Output: ans})
	return Result{Answer: ans, Engine: "built-in planner"}, nil
}

func cut(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
