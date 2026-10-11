package registry

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/JellyLikeMoon/dget/internal/reference"
)

func TestListTagsFollowsPagesDeduplicatesAndSorts(t *testing.T) {
	var requests atomic.Int64
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		if request.URL.Path != "/v2/acme/app/tags/list" || request.URL.Query().Get("n") != "100" {
			http.Error(writer, "unexpected tag request", http.StatusBadRequest)
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Query().Get("last") {
		case "":
			writer.Header().Set("Link", `</v2/acme/app/tags/list?n=100&last=v2>; rel="next"`)
			_ = json.NewEncoder(writer).Encode(map[string]interface{}{
				"name": "acme/app",
				"tags": []string{"v2", "v1", "v2"},
			})
		case "v2":
			_ = json.NewEncoder(writer).Encode(map[string]interface{}{
				"name": "acme/app",
				"tags": []string{"v3", "v1"},
			})
		default:
			http.Error(writer, "unexpected page", http.StatusBadRequest)
		}
	}))
	t.Cleanup(server.Close)

	got, err := listFixtureTags(t, server)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"v1", "v2", "v3"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("tags = %#v, want %#v", got, want)
	}
	if requests.Load() != 2 {
		t.Fatalf("requests = %d", requests.Load())
	}
}

func TestListTagsRejectsUnsafeNextLinks(t *testing.T) {
	tests := []struct {
		name, link, want string
	}{
		{
			"cross host",
			`<https://evil.example/v2/acme/app/tags/list?n=100&last=v1>; rel="next"`,
			"host",
		},
		{
			"cross repository",
			`</v2/other/app/tags/list?n=100&last=v1>; rel="next"`,
			"repository",
		},
		{
			"scheme downgrade",
			`<http://registry.example/v2/acme/app/tags/list?n=100&last=v1>; rel="next"`,
			"scheme",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				link := strings.ReplaceAll(tt.link, "registry.example", request.Host)
				writer.Header().Set("Link", link)
				_, _ = writer.Write([]byte(`{"name":"acme/app","tags":["v1"]}`))
			}))
			t.Cleanup(server.Close)
			_, err := listFixtureTags(t, server)
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), tt.want) {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestListTagsDetectsPaginationLoop(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Link", `</v2/acme/app/tags/list?n=100>; rel="next"`)
		_, _ = writer.Write([]byte(`{"name":"acme/app","tags":["v1"]}`))
	}))
	t.Cleanup(server.Close)

	_, err := listFixtureTags(t, server)
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "loop") {
		t.Fatalf("error = %v", err)
	}
}

func listFixtureTags(t *testing.T, server *httptest.Server) ([]string, error) {
	t.Helper()
	image, err := reference.ParseImage(
		strings.TrimPrefix(server.URL, "https://")+"/acme/app",
		"registry-1.docker.io",
	)
	if err != nil {
		t.Fatal(err)
	}
	client := NewClient(server.Client(), Credentials{}, testLogger())
	return client.ListTags(context.Background(), image)
}
