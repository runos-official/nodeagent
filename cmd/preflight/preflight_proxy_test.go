package preflight

import (
	"strings"
	"testing"
)

func TestProxyAddressHasNoUser(t *testing.T) {
	const word = "plain-looking-word"
	for in, want := range map[string]string{
		"http://proxy.example.com:3128":                       "http://proxy.example.com:3128",
		"http://me:" + word + "@proxy.example.com:3128":       "http://proxy.example.com:3128",
		"http://" + word + "@proxy.example.com:3128":          "http://proxy.example.com:3128",
		"me:" + word + "@proxy.example.com:3128":              "proxy.example.com:3128",
		"http://me:" + word + "@x/" + word + "@proxy.example": "http://proxy.example",
		"me:" + word + "://" + word + "@proxy.example":        "proxy.example",
	} {
		got := proxyAddress(in)
		if got != want || strings.Contains(got, word) {
			t.Errorf("proxyAddress(%q) = %q, want %q", in, got, want)
		}
	}
}
