package agent

import (
	"net"
	"testing"
)

func TestPublicIP(t *testing.T) {
	for s, want := range map[string]bool{
		"1.1.1.1": true, "8.8.8.8": true, "100.63.255.255": true, "100.128.0.1": true, "192.0.1.1": true, "198.17.255.255": true, "198.20.0.1": true,
		"2606:4700:4700::1111": true, "2001:4860:4860::8888": true, "::ffff:8.8.8.8": true,
		"127.0.0.1": false, "10.1.2.3": false, "172.16.0.1": false, "192.168.1.1": false, "169.254.169.254": false, "0.1.2.3": false,
		"100.64.0.1": false, "100.100.100.200": false, "192.0.0.192": false, "198.18.0.1": false, "198.19.255.255": false, "224.0.0.1": false, "240.0.0.1": false, "255.255.255.255": false,
		"::": false, "::1": false, "::127.0.0.1": false, "::ffff:10.0.0.1": false, "fe80::1": false, "fc00::1": false, "fec0::1": false, "ff02::1": false,
		"64:ff9b::a00:1": false, "64:ff9b:1::a00:1": false, "2001:0:4136:e378:8000:63bf:3fff:fdd2": false, "2002:7f00:1::": false, "2002:a00:1::1": false,
	} {
		if got := publicIP(net.ParseIP(s)); got != want {
			t.Errorf("%s: %v, want %v", s, got, want)
		}
	}
	if publicIP(nil) {
		t.Error("no address counts as public")
	}
}
