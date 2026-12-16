package config

import "testing"

func TestNormalizePublicURL(t *testing.T) {
	for input, want := range map[string]string{
		"":                             "",
		" Hooks.Example.COM. ":         "https://hooks.example.com",
		" https://hooks.example:443/ ": "https://hooks.example",
		"203.0.113.2:8080":             "http://203.0.113.2:8080",
		"2001:db8::2":                  "http://[2001:db8::2]",
		"[2001:db8::2]:8080":           "http://[2001:db8::2]:8080",
	} {
		if got, err := NormalizePublicURL(input); err != nil || got != want {
			t.Errorf("NormalizePublicURL(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
	for _, input := range []string{
		"ftp://hooks.example", "https://user@hooks.example", "https://hooks.example/path",
		"https://hooks.example?", "https://hooks.example#", "https://*.example.com",
		"https://hooks.example:65536", "https://203.0.113.1", "http://[fe80::1%25eth0]",
	} {
		if _, err := NormalizePublicURL(input); err == nil {
			t.Errorf("NormalizePublicURL(%q) accepted an invalid origin", input)
		}
	}
}
