package agent

import (
	"context"
	"fmt"
	"strings"
)

// Fetch reads a web page and returns its text. Private addresses are refused unless allowed.
func Fetch(ctx context.Context, address string, private bool) (string, error) {
	b, ct, err := get(ctx, address, private)
	if err != nil {
		return "", err
	}
	if strings.Contains(ct, "html") || (ct == "" && strings.HasPrefix(strings.TrimSpace(b), "<")) {
		b = Text(b)
	} else if ct != "" && !strings.HasPrefix(ct, "text/") && !strings.Contains(ct, "json") && !strings.Contains(ct, "xml") {
		return "", fmt.Errorf("cannot read %s content", ct)
	}
	return strings.TrimSpace(b), nil
}
