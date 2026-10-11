package registry

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestRegistryResponseErrorParsesBoundsAndClassifiesResponses(t *testing.T) {
	t.Run("structured retryable error", func(t *testing.T) {
		response := errorResponse(
			http.StatusTooManyRequests,
			`{"errors":[{"code":"TOOMANYREQUESTS","message":"slow down"}]}`,
		)
		response.Header.Set("Retry-After", "3")
		err := registryResponseError("pull blob", response)
		var registryErr *RegistryError
		if !errors.As(err, &registryErr) {
			t.Fatalf("error type = %T", err)
		}
		if registryErr.Code != "TOOMANYREQUESTS" || registryErr.Message != "slow down" ||
			!registryErr.Retryable || registryErr.RetryAfter != "3" || registryErr.Truncated {
			t.Fatalf("%#v", registryErr)
		}
		if !strings.Contains(registryErr.Error(), "HTTP 429 TOOMANYREQUESTS: slow down") {
			t.Fatalf("error text = %q", registryErr.Error())
		}
	})

	t.Run("status fallback", func(t *testing.T) {
		err := registryResponseError("resolve manifest", errorResponse(http.StatusNotFound, "not json"))
		var registryErr *RegistryError
		if !errors.As(err, &registryErr) {
			t.Fatalf("error type = %T", err)
		}
		if registryErr.Message != "" || registryErr.Retryable ||
			!strings.Contains(registryErr.Error(), "Not Found") {
			t.Fatalf("%#v text=%q", registryErr, registryErr.Error())
		}
	})

	t.Run("oversized body", func(t *testing.T) {
		body := strings.Repeat("x", maxRegistryErrorBody+1)
		err := registryResponseError("registry request", errorResponse(http.StatusBadGateway, body))
		var registryErr *RegistryError
		if !errors.As(err, &registryErr) || !registryErr.Truncated ||
			!strings.Contains(registryErr.Message, "exceeded") || !registryErr.Retryable {
			t.Fatalf("%#v", registryErr)
		}
	})

	t.Run("body read error", func(t *testing.T) {
		sentinel := errors.New("read sentinel")
		response := errorResponse(http.StatusInternalServerError, "")
		response.Body = io.NopCloser(errorReader{err: sentinel})
		err := registryResponseError("registry request", response)
		if !errors.Is(err, sentinel) || !strings.Contains(err.Error(), "read HTTP 500") {
			t.Fatalf("error = %v", err)
		}
	})
}

func errorResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

type errorReader struct {
	err error
}

func (r errorReader) Read([]byte) (int, error) {
	return 0, r.err
}
