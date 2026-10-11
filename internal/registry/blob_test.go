package registry

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/JellyLikeMoon/dget/internal/reference"
	"github.com/opencontainers/go-digest"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
)

func TestOpenBlobUsesRegistryBeforeExternalURL(t *testing.T) {
	var externalHits atomic.Int64
	external := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		externalHits.Add(1)
		_, _ = writer.Write([]byte("external"))
	}))
	t.Cleanup(external.Close)

	content := []byte("registry")
	registryServer := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		_, _ = writer.Write(content)
	}))
	t.Cleanup(registryServer.Close)
	image := blobFixtureImage(t, registryServer)
	client := NewClient(registryServer.Client(), Credentials{}, testLogger())
	response, err := client.OpenBlob(context.Background(), image, v1.Descriptor{
		Digest: digest.FromBytes(content),
		Size:   int64(len(content)),
		URLs:   []string{external.URL + "/layer"},
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if string(got) != string(content) || externalHits.Load() != 0 {
		t.Fatalf("content=%q external hits=%d", got, externalHits.Load())
	}
}

func TestOpenBlobExternalURLReceivesNoRegistryCredentials(t *testing.T) {
	var (
		externalAuthorization string
		eventsMu              sync.Mutex
		events                []string
	)
	external := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		eventsMu.Lock()
		events = append(events, "external")
		eventsMu.Unlock()
		externalAuthorization = request.Header.Get("Authorization") +
			request.Header.Get("Cookie") +
			request.Header.Get("Proxy-Authorization")
		_, _ = writer.Write([]byte("external-layer"))
	}))
	t.Cleanup(external.Close)

	registryServer := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		eventsMu.Lock()
		events = append(events, "registry")
		eventsMu.Unlock()
		username, password, ok := request.BasicAuth()
		if !ok || username != "alice" || password != "secret" {
			writer.Header().Set("WWW-Authenticate", `Basic realm="fixture"`)
			writer.WriteHeader(http.StatusUnauthorized)
			return
		}
		http.NotFound(writer, request)
	}))
	t.Cleanup(registryServer.Close)

	httpClient := registryServer.Client()
	httpClient.Transport = trustBothTLSServers(t, registryServer, external)
	image := blobFixtureImage(t, registryServer)
	client := NewClient(httpClient, Credentials{Username: "alice", Password: "secret"}, testLogger())
	response, err := client.OpenBlob(context.Background(), image, v1.Descriptor{
		Digest: digest.FromString("external-layer"),
		Size:   int64(len("external-layer")),
		URLs:   []string{external.URL + "/layer"},
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if externalAuthorization != "" {
		t.Fatalf("external URL received credentials: %q", externalAuthorization)
	}
	eventsMu.Lock()
	defer eventsMu.Unlock()
	if len(events) < 3 || events[0] != "registry" || events[len(events)-1] != "external" {
		t.Fatalf("request order = %#v", events)
	}
}

func TestOpenBlobSendsRangeAndReportsResponseMetadata(t *testing.T) {
	content := []byte("56789")
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Range") != "bytes=5-" {
			http.Error(writer, "missing range", http.StatusBadRequest)
			return
		}
		writer.Header().Set("Content-Range", "bytes 5-9/10")
		writer.Header().Set("Content-Length", "5")
		writer.WriteHeader(http.StatusPartialContent)
		_, _ = writer.Write(content)
	}))
	t.Cleanup(server.Close)

	client := NewClient(server.Client(), Credentials{}, testLogger())
	response, err := client.OpenBlob(
		context.Background(),
		blobFixtureImage(t, server),
		v1.Descriptor{Digest: digest.FromString("range"), Size: 10},
		5,
	)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusPartialContent ||
		response.ContentRange != "bytes 5-9/10" || response.Length != 5 {
		t.Fatalf("%#v", response)
	}
}

func TestOpenBlobRejectsInsecureExternalURL(t *testing.T) {
	registryServer := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		http.NotFound(writer, request)
	}))
	t.Cleanup(registryServer.Close)

	client := NewClient(registryServer.Client(), Credentials{}, testLogger())
	_, err := client.OpenBlob(
		context.Background(),
		blobFixtureImage(t, registryServer),
		v1.Descriptor{
			Digest: digest.FromString("insecure"),
			Size:   1,
			URLs:   []string{"http://external.example/layer"},
		},
		0,
	)
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "https") {
		t.Fatalf("error = %v", err)
	}
}

func blobFixtureImage(t *testing.T, server *httptest.Server) reference.Image {
	t.Helper()
	image, err := reference.ParseImage(
		strings.TrimPrefix(server.URL, "https://")+"/acme/app:latest",
		"registry-1.docker.io",
	)
	if err != nil {
		t.Fatal(err)
	}
	return image
}

func trustBothTLSServers(
	t *testing.T,
	first, second *httptest.Server,
) http.RoundTripper {
	t.Helper()
	firstTransport := first.Client().Transport.(*http.Transport).Clone()
	secondTransport := second.Client().Transport.(*http.Transport)
	firstTransport.TLSClientConfig = secondTransport.TLSClientConfig.Clone()
	return firstTransport
}
