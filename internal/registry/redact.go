package registry

import (
	"net/http"
	"net/url"
	"strings"
)

const redactedValue = "REDACTED"

func RedactURL(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return "<invalid-url>"
	}
	parsed.User = nil
	parsed.Fragment = ""

	query := parsed.Query()
	for key := range query {
		if sensitiveQueryKey(key) {
			query.Set(key, redactedValue)
		}
	}
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

func RedactHeaders(input http.Header) http.Header {
	output := make(http.Header, len(input))
	for name, values := range input {
		if sensitiveHeader(name) {
			continue
		}
		for _, value := range values {
			output.Add(name, value)
		}
	}
	return output
}

func sensitiveQueryKey(name string) bool {
	switch strings.ToLower(name) {
	case "token", "access_token", "password", "signature", "sig", "key", "code":
		return true
	default:
		return false
	}
}

func sensitiveHeader(name string) bool {
	switch strings.ToLower(name) {
	case "authorization", "proxy-authorization", "cookie", "set-cookie":
		return true
	default:
		return false
	}
}
