package registry

import (
	"net/http"
	"strings"
	"testing"
)

func TestRedactURLRemovesSecrets(t *testing.T) {
	got := RedactURL("https://user:secret@auth.example/token?service=registry&access_token=abc&scope=repo")
	for _, secret := range []string{"user", "secret", "abc"} {
		if strings.Contains(got, secret) {
			t.Fatalf("redacted URL contains %q: %s", secret, got)
		}
	}
	for _, safe := range []string{"https://auth.example/token", "service=registry", "scope=repo", "access_token=REDACTED"} {
		if !strings.Contains(got, safe) {
			t.Fatalf("redacted URL %q is missing %q", got, safe)
		}
	}
}

func TestRedactURLHandlesSensitiveKeysCaseInsensitively(t *testing.T) {
	raw := "https://auth.example/token?TOKEN=a&Password=b&signature=c&Sig=d&KEY=e&Code=f&safe=value#fragment-secret"
	got := RedactURL(raw)
	for _, secret := range []string{"=a", "=b", "=c", "=d", "=e", "=f", "fragment-secret"} {
		if strings.Contains(got, secret) {
			t.Fatalf("redacted URL contains %q: %s", secret, got)
		}
	}
	if !strings.Contains(got, "safe=value") {
		t.Fatalf("safe query value missing: %s", got)
	}
}

func TestRedactURLDoesNotEchoMalformedInput(t *testing.T) {
	const secret = "secret-password"
	got := RedactURL("https://user:" + secret + "@[invalid")
	if strings.Contains(got, secret) {
		t.Fatalf("malformed URL leaked secret: %s", got)
	}
}

func TestRedactHeadersOmitsSensitiveHeadersCaseInsensitively(t *testing.T) {
	input := http.Header{
		"authorization":       {"Bearer token"},
		"PROXY-AUTHORIZATION": {"Basic secret"},
		"Cookie":              {"session=secret"},
		"set-cookie":          {"session=secret"},
		"Content-Type":        {"application/json"},
		"X-Request-Id":        {"request-1"},
	}
	got := RedactHeaders(input)
	for _, name := range []string{"Authorization", "Proxy-Authorization", "Cookie", "Set-Cookie"} {
		if got.Values(name) != nil {
			t.Fatalf("%s survived redaction: %#v", name, got)
		}
	}
	if got.Get("Content-Type") != "application/json" || got.Get("X-Request-Id") != "request-1" {
		t.Fatalf("safe headers missing: %#v", got)
	}

	input.Set("X-Request-Id", "mutated")
	if got.Get("X-Request-Id") != "request-1" {
		t.Fatal("RedactHeaders did not copy header values")
	}
}
