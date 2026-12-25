package agent

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"
)

func TestEval(t *testing.T) {
	for in, want := range map[string]float64{"1+2*3": 7, "(1+2)*3": 9, "-2^2": -4, "2^3^2": 512, "10%4": 2, "1,200/4": 300} {
		if got, err := Eval(in); err != nil || got != want {
			t.Errorf("%s = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "1/0", "2+", "(1", "1)2", strings.Repeat("(", 400)} {
		if _, err := Eval(in); err == nil {
			t.Errorf("%q should fail", in)
		}
	}
}

func TestPrivateAddressesBlocked(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "10.1.1.1", "169.254.169.254", "::1", "0.0.0.0", "100.64.0.1", "::ffff:192.168.0.1"} {
		if publicIP(net.ParseIP(ip)) {
			t.Errorf("%s must be blocked", ip)
		}
	}
	if !publicIP(net.ParseIP("1.1.1.1")) {
		t.Error("public address refused")
	}
	if _, err := Client(false, time.Second).Get("http://127.0.0.1:1/"); err == nil || !strings.Contains(err.Error(), "blocked") {
		t.Errorf("got %v", err)
	}
}

func TestText(t *testing.T) {
	if got := Text("<title>A &amp; B</title><body><script>x()</script><p>One</p><p>Two</p>"); got != "A & B\nOne\nTwo" {
		t.Errorf("%q", got)
	}
}

func TestRulesUseTools(t *testing.T) {
	steps := 0
	res, err := Run(context.Background(), Model{}, Task{Goal: "Calculate 6*7", Tools: []Tool{Calculator()}}, func(Step) { steps++ })
	if err != nil || !strings.Contains(res.Answer, "= 42") || steps != 3 {
		t.Errorf("%+v %v %d", res, err, steps)
	}
}
