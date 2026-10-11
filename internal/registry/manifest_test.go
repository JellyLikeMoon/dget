package registry

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/JellyLikeMoon/dget/internal/reference"
	"github.com/opencontainers/go-digest"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
)

const (
	dockerManifestMediaType = "application/vnd.docker.distribution.manifest.v2+json"
	dockerIndexMediaType    = "application/vnd.docker.distribution.manifest.list.v2+json"
	dockerConfigMediaType   = "application/vnd.docker.container.image.v1+json"
)

func TestResolveSelectsARM64V8(t *testing.T) {
	finalRaw := testImageManifest(t, v1.MediaTypeImageManifest, v1.MediaTypeImageConfig)
	finalDescriptor := descriptorFor(finalRaw, v1.MediaTypeImageManifest, &v1.Platform{
		OS: "linux", Architecture: "arm64", Variant: "v8",
	})
	indexRaw := testIndex(t, v1.MediaTypeImageIndex, []v1.Descriptor{
		descriptorFor(finalRaw, v1.MediaTypeImageManifest, &v1.Platform{OS: "linux", Architecture: "amd64"}),
		finalDescriptor,
	})
	server := newManifestServer(t, map[string]manifestFixtureResponse{
		"latest": {
			raw:         indexRaw,
			contentType: v1.MediaTypeImageIndex + "; charset=utf-8",
		},
		finalDescriptor.Digest.String(): {
			raw:         finalRaw,
			contentType: v1.MediaTypeImageManifest + "; charset=utf-8",
		},
	})

	got := resolveFixture(t, server, "latest", "linux/arm64")
	if got.Platform.String() != "linux/arm64/v8" {
		t.Fatalf("platform = %s", got.Platform)
	}
	if string(got.ManifestRaw) != string(finalRaw) {
		t.Fatal("selected manifest raw bytes were not preserved")
	}
	server.assertAcceptTypes(t)
}

func TestResolveAcceptedManifestMediaTypes(t *testing.T) {
	tests := []struct {
		name, contentType, configType string
	}{
		{"OCI", v1.MediaTypeImageManifest, v1.MediaTypeImageConfig},
		{"Docker schema 2", dockerManifestMediaType, dockerConfigMediaType},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := testImageManifest(t, tt.contentType, tt.configType)
			server := newManifestServer(t, map[string]manifestFixtureResponse{
				"latest": {raw: raw, contentType: tt.contentType},
			})
			got := resolveFixture(t, server, "latest", "linux/amd64")
			if got.ManifestMediaType != tt.contentType || string(got.ManifestRaw) != string(raw) {
				t.Fatalf("mediaType=%q raw preserved=%v", got.ManifestMediaType, string(got.ManifestRaw) == string(raw))
			}
		})
	}
}

func TestResolveAcceptsDockerManifestList(t *testing.T) {
	finalRaw := testImageManifest(t, dockerManifestMediaType, dockerConfigMediaType)
	final := descriptorFor(finalRaw, dockerManifestMediaType, &v1.Platform{OS: "linux", Architecture: "amd64"})
	indexRaw := testIndex(t, dockerIndexMediaType, []v1.Descriptor{final})
	server := newManifestServer(t, map[string]manifestFixtureResponse{
		"latest":              {raw: indexRaw, contentType: dockerIndexMediaType},
		final.Digest.String(): {raw: finalRaw, contentType: dockerManifestMediaType},
	})
	got := resolveFixture(t, server, "latest", "linux/amd64")
	if got.ManifestMediaType != dockerManifestMediaType {
		t.Fatalf("media type = %q", got.ManifestMediaType)
	}
}

func TestResolveNestedIndexDepthLimit(t *testing.T) {
	t.Run("four levels", func(t *testing.T) {
		responses := nestedManifestResponses(t, 4)
		server := newManifestServer(t, responses)
		got := resolveFixture(t, server, "latest", "linux/amd64")
		if got.ManifestMediaType != v1.MediaTypeImageManifest {
			t.Fatalf("media type = %q", got.ManifestMediaType)
		}
	})

	t.Run("five levels rejected", func(t *testing.T) {
		responses := nestedManifestResponses(t, 5)
		server := newManifestServer(t, responses)
		_, err := resolveFixtureError(t, server, "latest", "linux/amd64")
		if err == nil || !strings.Contains(err.Error(), "depth") {
			t.Fatalf("error = %v", err)
		}
	})
}

func TestResolveRejectsUnsupportedOrMalformedManifests(t *testing.T) {
	tests := []struct {
		name, contentType string
		raw               []byte
		want              string
	}{
		{
			"schema one",
			"application/vnd.docker.distribution.manifest.v1+json",
			[]byte(`{"schemaVersion":1}`),
			"schemaVersion",
		},
		{
			"unknown artifact config",
			v1.MediaTypeImageManifest,
			testImageManifest(t, v1.MediaTypeImageManifest, "application/vnd.example.artifact.config.v1+json"),
			"config media type",
		},
		{
			"invalid schema version",
			v1.MediaTypeImageManifest,
			[]byte(`{"schemaVersion":1,"config":{},"layers":[]}`),
			"schemaVersion",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := newManifestServer(t, map[string]manifestFixtureResponse{
				"latest": {raw: tt.raw, contentType: tt.contentType},
			})
			_, err := resolveFixtureError(t, server, "latest", "linux/amd64")
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestResolveVerifiesRequestedAndResponseDigests(t *testing.T) {
	raw := testImageManifest(t, v1.MediaTypeImageManifest, v1.MediaTypeImageConfig)
	const requested = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	t.Run("requested digest", func(t *testing.T) {
		server := newManifestServer(t, map[string]manifestFixtureResponse{
			requested: {raw: raw, contentType: v1.MediaTypeImageManifest},
		})
		_, err := resolveFixtureError(t, server, requested, "linux/amd64")
		if err == nil || !strings.Contains(err.Error(), "digest") {
			t.Fatalf("error = %v", err)
		}
	})

	t.Run("Docker-Content-Digest", func(t *testing.T) {
		server := newManifestServer(t, map[string]manifestFixtureResponse{
			"latest": {
				raw:           raw,
				contentType:   v1.MediaTypeImageManifest,
				contentDigest: requested,
			},
		})
		_, err := resolveFixtureError(t, server, "latest", "linux/amd64")
		if err == nil || !strings.Contains(err.Error(), "Docker-Content-Digest") {
			t.Fatalf("error = %v", err)
		}
	})
}

func TestResolveVerifiesDescriptorSize(t *testing.T) {
	finalRaw := testImageManifest(t, v1.MediaTypeImageManifest, v1.MediaTypeImageConfig)
	final := descriptorFor(finalRaw, v1.MediaTypeImageManifest, &v1.Platform{OS: "linux", Architecture: "amd64"})
	final.Size++
	indexRaw := testIndex(t, v1.MediaTypeImageIndex, []v1.Descriptor{final})
	server := newManifestServer(t, map[string]manifestFixtureResponse{
		"latest":              {raw: indexRaw, contentType: v1.MediaTypeImageIndex},
		final.Digest.String(): {raw: finalRaw, contentType: v1.MediaTypeImageManifest},
	})
	_, err := resolveFixtureError(t, server, "latest", "linux/amd64")
	if err == nil || !strings.Contains(err.Error(), "size") {
		t.Fatalf("error = %v", err)
	}
}

type manifestFixtureResponse struct {
	raw           []byte
	contentType   string
	contentDigest string
}

type manifestFixtureServer struct {
	server       *httptest.Server
	responses    map[string]manifestFixtureResponse
	mu           sync.Mutex
	acceptValues []string
}

func newManifestServer(t *testing.T, responses map[string]manifestFixtureResponse) *manifestFixtureServer {
	t.Helper()
	fixture := &manifestFixtureServer{responses: responses}
	fixture.server = httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		const prefix = "/v2/acme/app/manifests/"
		if !strings.HasPrefix(request.URL.Path, prefix) {
			http.NotFound(writer, request)
			return
		}
		fixture.mu.Lock()
		fixture.acceptValues = append(fixture.acceptValues, request.Header.Get("Accept"))
		fixture.mu.Unlock()
		ref := strings.TrimPrefix(request.URL.Path, prefix)
		response, ok := fixture.responses[ref]
		if !ok {
			http.NotFound(writer, request)
			return
		}
		writer.Header().Set("Content-Type", response.contentType)
		if response.contentDigest != "" {
			writer.Header().Set("Docker-Content-Digest", response.contentDigest)
		}
		_, _ = writer.Write(response.raw)
	}))
	t.Cleanup(fixture.server.Close)
	return fixture
}

func (s *manifestFixtureServer) assertAcceptTypes(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.acceptValues) == 0 {
		t.Fatal("no manifest request observed")
	}
	for _, mediaType := range []string{
		v1.MediaTypeImageIndex,
		dockerIndexMediaType,
		v1.MediaTypeImageManifest,
		dockerManifestMediaType,
	} {
		if !strings.Contains(s.acceptValues[0], mediaType) {
			t.Fatalf("Accept %q is missing %q", s.acceptValues[0], mediaType)
		}
	}
}

func resolveFixture(t *testing.T, server *manifestFixtureServer, ref, platformValue string) ResolvedImage {
	t.Helper()
	got, err := resolveFixtureError(t, server, ref, platformValue)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func resolveFixtureError(
	t *testing.T,
	server *manifestFixtureServer,
	ref, platformValue string,
) (ResolvedImage, error) {
	t.Helper()
	var imageValue string
	if strings.HasPrefix(ref, "sha256:") {
		imageValue = server.server.URL[len("https://"):] + "/acme/app@" + ref
	} else {
		imageValue = server.server.URL[len("https://"):] + "/acme/app:" + ref
	}
	image, err := reference.ParseImage(imageValue, "registry-1.docker.io")
	if err != nil {
		t.Fatal(err)
	}
	platform, err := reference.ParsePlatform(platformValue)
	if err != nil {
		t.Fatal(err)
	}
	client := NewClient(server.server.Client(), Credentials{}, testLogger())
	return client.Resolve(context.Background(), image, platform)
}

func testImageManifest(t *testing.T, mediaType, configMediaType string) []byte {
	t.Helper()
	configDigest := digest.FromString("fixture-config")
	layerDigest := digest.FromString("fixture-layer")
	raw, err := json.Marshal(map[string]interface{}{
		"schemaVersion": 2,
		"mediaType":     mediaType,
		"config": map[string]interface{}{
			"mediaType": configMediaType,
			"size":      64,
			"digest":    configDigest,
		},
		"layers": []map[string]interface{}{
			{
				"mediaType": v1.MediaTypeImageLayerGzip,
				"size":      128,
				"digest":    layerDigest,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func testIndex(t *testing.T, mediaType string, manifests []v1.Descriptor) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]interface{}{
		"schemaVersion": 2,
		"mediaType":     mediaType,
		"manifests":     manifests,
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func descriptorFor(raw []byte, mediaType string, platform *v1.Platform) v1.Descriptor {
	return v1.Descriptor{
		MediaType: mediaType,
		Digest:    digest.FromBytes(raw),
		Size:      int64(len(raw)),
		Platform:  platform,
	}
}

func nestedManifestResponses(t *testing.T, indexLevels int) map[string]manifestFixtureResponse {
	t.Helper()
	finalRaw := testImageManifest(t, v1.MediaTypeImageManifest, v1.MediaTypeImageConfig)
	currentRaw := finalRaw
	currentMediaType := v1.MediaTypeImageManifest
	responses := map[string]manifestFixtureResponse{}
	for level := indexLevels; level > 0; level-- {
		currentDescriptor := descriptorFor(
			currentRaw,
			currentMediaType,
			&v1.Platform{OS: "linux", Architecture: "amd64"},
		)
		responses[currentDescriptor.Digest.String()] = manifestFixtureResponse{
			raw: currentRaw, contentType: currentMediaType,
		}
		currentRaw = testIndex(t, v1.MediaTypeImageIndex, []v1.Descriptor{currentDescriptor})
		currentMediaType = v1.MediaTypeImageIndex
	}
	responses["latest"] = manifestFixtureResponse{raw: currentRaw, contentType: currentMediaType}
	return responses
}
