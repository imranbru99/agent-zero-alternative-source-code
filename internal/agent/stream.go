package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Stream sends one request and passes the answer on while it is written.
// It returns the text so far, also when the request ends early.
func (m Model) Stream(ctx context.Context, msgs []Message, emit func(string)) (string, error) {
	body := map[string]any{"model": m.Name, "messages": msgs, "stream": true}
	if m.Temperature != nil {
		body["temperature"] = *m.Temperature
	}
	if m.MaxTokens > 0 {
		body["max_tokens"] = m.MaxTokens
	}
	b, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	rq, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(m.Base, "/")+"/chat/completions", bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	rq.Header.Set("Content-Type", "application/json")
	rq.Header.Set("Accept", "text/event-stream")
	if m.Key != "" {
		rq.Header.Set("Authorization", "Bearer "+m.Key)
	}
	rs, err := Client(m.AllowPrivate, 3*time.Minute).Do(rq)
	if err != nil {
		return "", fmt.Errorf("model request failed: %w", err)
	}
	defer rs.Body.Close()
	if rs.StatusCode != 200 {
		raw, _ := io.ReadAll(io.LimitReader(rs.Body, 4096))
		return "", fmt.Errorf("model returned %d: %s", rs.StatusCode, cut(string(raw), 300))
	}
	var out strings.Builder
	add := func(s string) {
		if s != "" && out.Len() < 60000 {
			out.WriteString(s)
			emit(s)
		}
	}
	type part struct{ Content string }
	var x struct {
		Choices []struct{ Delta, Message part }
	}
	if !strings.Contains(rs.Header.Get("Content-Type"), "event-stream") {
		// some servers ignore the stream option
		if err := json.NewDecoder(io.LimitReader(rs.Body, 8<<20)).Decode(&x); err != nil || len(x.Choices) == 0 {
			return "", errors.New("model returned an unreadable answer")
		}
		add(x.Choices[0].Message.Content)
		return out.String(), nil
	}
	sc := bufio.NewScanner(io.LimitReader(rs.Body, 16<<20))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		d, ok := strings.CutPrefix(sc.Text(), "data:")
		if !ok {
			continue
		}
		if d = strings.TrimSpace(d); d == "[DONE]" {
			break
		}
		x.Choices = nil
		if json.Unmarshal([]byte(d), &x) == nil && len(x.Choices) > 0 {
			add(x.Choices[0].Delta.Content)
		}
	}
	if err := sc.Err(); err != nil {
		return out.String(), fmt.Errorf("the answer was interrupted: %w", err)
	}
	if out.Len() == 0 {
		return "", errors.New("model returned an empty answer")
	}
	return out.String(), nil
}
