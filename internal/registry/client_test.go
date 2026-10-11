package registry

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestNewClientDefaultsAndRequestBodyReplay(t *testing.T) {
	client := NewClient(nil, Credentials{}, nil)
	if client.httpClient != http.DefaultClient || client.logger == nil {
		t.Fatalf("defaults were not applied: %#v", client)
	}

	request, err := http.NewRequest(http.MethodPost, "https://registry.example/token", bytes.NewBufferString("scope=fixture"))
	if err != nil {
		t.Fatal(err)
	}
	cloned, err := cloneRequest(request, context.Background())
	if err != nil {
		t.Fatal(err)
	}
	content, err := io.ReadAll(cloned.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "scope=fixture" || cloned == request {
		t.Fatalf("cloned body=%q same_request=%t", content, cloned == request)
	}

	request.GetBody = nil
	if _, err := cloneRequest(request, context.Background()); err == nil ||
		!strings.Contains(err.Error(), "cannot be replayed") {
		t.Fatalf("missing replay error = %v", err)
	}

	sentinel := errors.New("replay sentinel")
	request.GetBody = func() (io.ReadCloser, error) { return nil, sentinel }
	if _, err := cloneRequest(request, context.Background()); !errors.Is(err, sentinel) {
		t.Fatalf("replay error = %v", err)
	}
}
