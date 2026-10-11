package testutil

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opencontainers/go-digest"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
)

type BearerAuth struct {
	Username string
	Password string
	Token    string
}

type BasicAuth struct {
	Username string
	Password string
}

type Options struct {
	Bearer            *BearerAuth
	Basic             *BasicAuth
	Layers            int
	LayerRawBytes     int
	IndexPlatforms    []v1.Platform
	ContentTypeSuffix string
	BlockLayers       bool
	Tags              []string
}

type Registry struct {
	server         *httptest.Server
	options        Options
	manifest       []byte
	manifestDigest digest.Digest
	index          []byte
	blobs          map[digest.Digest][]byte
	configDigest   digest.Digest
	layerDigests   map[digest.Digest]struct{}

	tokenRequests  atomic.Int64
	blobRequests   atomic.Int64
	activeRequests atomic.Int64
	maxActive      atomic.Int64
	releaseLayers  chan struct{}
	releaseOnce    sync.Once
	closeOnce      sync.Once
}

func NewRegistry(tb testing.TB, options Options) *Registry {
	tb.Helper()
	registry := &Registry{
		options:       options,
		blobs:         make(map[digest.Digest][]byte),
		layerDigests:  make(map[digest.Digest]struct{}),
		releaseLayers: make(chan struct{}),
	}
	registry.buildImage(tb)

	var server *httptest.Server
	server = httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		active := registry.activeRequests.Add(1)
		for {
			maximum := registry.maxActive.Load()
			if active <= maximum || registry.maxActive.CompareAndSwap(maximum, active) {
				break
			}
		}
		defer registry.activeRequests.Add(-1)

		if request.URL.Path == "/token" {
			registry.handleToken(writer, request)
			return
		}
		if !strings.HasPrefix(request.URL.Path, "/v2/") {
			http.NotFound(writer, request)
			return
		}
		if registry.authorize(writer, request, server.URL) {
			registry.handleRegistry(writer, request)
		}
	}))
	registry.server = server
	tb.Cleanup(registry.Close)
	return registry
}

func (r *Registry) URL() string {
	return r.server.URL
}

func (r *Registry) Host() string {
	return strings.TrimPrefix(r.server.URL, "https://")
}

func (r *Registry) Client() *http.Client {
	return r.server.Client()
}

func (r *Registry) Image(name string) string {
	return r.Host() + "/" + strings.TrimPrefix(name, "/")
}

func (r *Registry) TokenRequests() int {
	return int(r.tokenRequests.Load())
}

func (r *Registry) BlobRequests() int {
	return int(r.blobRequests.Load())
}

func (r *Registry) MaxActiveRequests() int {
	return int(r.maxActive.Load())
}

func (r *Registry) WaitForRequests(tb testing.TB, count int) {
	tb.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if int(r.activeRequests.Load()) >= count {
			return
		}
		time.Sleep(time.Millisecond)
	}
	tb.Fatalf("observed %d active requests, want at least %d", r.activeRequests.Load(), count)
}

func (r *Registry) ReleaseLayers() {
	r.releaseOnce.Do(func() {
		close(r.releaseLayers)
	})
}

func (r *Registry) Close() {
	r.closeOnce.Do(func() {
		r.ReleaseLayers()
		r.server.Close()
	})
}

func (r *Registry) handleToken(writer http.ResponseWriter, request *http.Request) {
	r.tokenRequests.Add(1)
	if r.options.Bearer == nil {
		http.NotFound(writer, request)
		return
	}
	if r.options.Bearer.Username != "" || r.options.Bearer.Password != "" {
		username, password, ok := request.BasicAuth()
		if !ok || username != r.options.Bearer.Username || password != r.options.Bearer.Password {
			writeRegistryError(writer, http.StatusUnauthorized, "UNAUTHORIZED", "invalid token credentials")
			return
		}
	}
	writer.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(writer).Encode(map[string]interface{}{
		"token":      r.options.Bearer.Token,
		"expires_in": 300,
	})
}

func (r *Registry) authorize(writer http.ResponseWriter, request *http.Request, serverURL string) bool {
	if r.options.Bearer != nil {
		if request.Header.Get("Authorization") == "Bearer "+r.options.Bearer.Token {
			return true
		}
		writer.Header().Set(
			"WWW-Authenticate",
			`Bearer realm="`+serverURL+`/token",service="fixture-registry",scope="repository:acme/app:pull"`,
		)
		writeRegistryError(writer, http.StatusUnauthorized, "UNAUTHORIZED", "bearer token required")
		return false
	}
	if r.options.Basic != nil {
		username, password, ok := request.BasicAuth()
		if ok && username == r.options.Basic.Username && password == r.options.Basic.Password {
			return true
		}
		writer.Header().Set("WWW-Authenticate", `Basic realm="fixture-registry"`)
		writeRegistryError(writer, http.StatusUnauthorized, "UNAUTHORIZED", "basic credentials required")
		return false
	}
	return true
}

func (r *Registry) handleRegistry(writer http.ResponseWriter, request *http.Request) {
	switch {
	case strings.HasSuffix(request.URL.Path, "/tags/list"):
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode(map[string]interface{}{
			"name": strings.TrimSuffix(
				strings.TrimPrefix(request.URL.Path, "/v2/"),
				"/tags/list",
			),
			"tags": r.options.Tags,
		})

	case strings.Contains(request.URL.Path, "/manifests/"):
		ref := request.URL.Path[strings.LastIndex(request.URL.Path, "/")+1:]
		switch {
		case ref == "latest" && len(r.index) > 0:
			writer.Header().Set("Content-Type", v1.MediaTypeImageIndex+r.options.ContentTypeSuffix)
			writer.Header().Set("Docker-Content-Digest", digest.FromBytes(r.index).String())
			_, _ = writer.Write(r.index)
		case ref == "latest" || ref == r.manifestDigest.String():
			writer.Header().Set("Content-Type", v1.MediaTypeImageManifest+r.options.ContentTypeSuffix)
			writer.Header().Set("Docker-Content-Digest", r.manifestDigest.String())
			_, _ = writer.Write(r.manifest)
		default:
			http.NotFound(writer, request)
		}

	case strings.Contains(request.URL.Path, "/blobs/"):
		r.blobRequests.Add(1)
		value := request.URL.Path[strings.LastIndex(request.URL.Path, "/")+1:]
		parsed, err := digest.Parse(value)
		if err != nil {
			http.Error(writer, "invalid digest", http.StatusBadRequest)
			return
		}
		blob, ok := r.blobs[parsed]
		if !ok {
			http.NotFound(writer, request)
			return
		}
		if _, layer := r.layerDigests[parsed]; layer && r.options.BlockLayers {
			select {
			case <-r.releaseLayers:
			case <-request.Context().Done():
				return
			}
		}

		offset := int64(0)
		if rawRange := request.Header.Get("Range"); strings.HasPrefix(rawRange, "bytes=") &&
			strings.HasSuffix(rawRange, "-") {
			offset, err = strconv.ParseInt(
				strings.TrimSuffix(strings.TrimPrefix(rawRange, "bytes="), "-"),
				10,
				64,
			)
			if err != nil || offset < 0 || offset > int64(len(blob)) {
				writer.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
				return
			}
		}
		if offset > 0 {
			writer.Header().Set(
				"Content-Range",
				fmt.Sprintf("bytes %d-%d/%d", offset, len(blob)-1, len(blob)),
			)
			writer.WriteHeader(http.StatusPartialContent)
		}
		_, _ = writer.Write(blob[offset:])

	default:
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{}`))
	}
}

func (r *Registry) buildImage(tb testing.TB) {
	tb.Helper()
	layerCount := r.options.Layers
	if layerCount <= 0 {
		layerCount = 1
	}
	layerBytes := r.options.LayerRawBytes
	if layerBytes <= 0 {
		layerBytes = 1024
	}

	layers := make([]v1.Descriptor, 0, layerCount)
	diffIDs := make([]digest.Digest, 0, layerCount)
	for index := 0; index < layerCount; index++ {
		raw := fixtureLayerTar(tb, index, layerBytes)
		diffIDs = append(diffIDs, digest.FromBytes(raw))
		compressed := fixtureGzip(tb, raw)
		descriptor := v1.Descriptor{
			MediaType: v1.MediaTypeImageLayerGzip,
			Digest:    digest.FromBytes(compressed),
			Size:      int64(len(compressed)),
		}
		layers = append(layers, descriptor)
		r.blobs[descriptor.Digest] = compressed
		r.layerDigests[descriptor.Digest] = struct{}{}
	}

	config, err := json.Marshal(map[string]interface{}{
		"architecture": "amd64",
		"os":           "linux",
		"rootfs": map[string]interface{}{
			"type":     "layers",
			"diff_ids": diffIDs,
		},
	})
	if err != nil {
		tb.Fatal(err)
	}
	configDescriptor := v1.Descriptor{
		MediaType: v1.MediaTypeImageConfig,
		Digest:    digest.FromBytes(config),
		Size:      int64(len(config)),
	}
	r.configDigest = configDescriptor.Digest
	r.blobs[configDescriptor.Digest] = config

	r.manifest, err = json.Marshal(map[string]interface{}{
		"schemaVersion": 2,
		"mediaType":     v1.MediaTypeImageManifest,
		"config":        configDescriptor,
		"layers":        layers,
	})
	if err != nil {
		tb.Fatal(err)
	}
	r.manifestDigest = digest.FromBytes(r.manifest)

	if len(r.options.IndexPlatforms) > 0 {
		descriptors := make([]v1.Descriptor, 0, len(r.options.IndexPlatforms))
		for index := range r.options.IndexPlatforms {
			platform := r.options.IndexPlatforms[index]
			descriptors = append(descriptors, v1.Descriptor{
				MediaType: v1.MediaTypeImageManifest,
				Digest:    r.manifestDigest,
				Size:      int64(len(r.manifest)),
				Platform:  &platform,
			})
		}
		r.index, err = json.Marshal(map[string]interface{}{
			"schemaVersion": 2,
			"mediaType":     v1.MediaTypeImageIndex,
			"manifests":     descriptors,
		})
		if err != nil {
			tb.Fatal(err)
		}
	}
}

func fixtureLayerTar(tb testing.TB, index, size int) []byte {
	tb.Helper()
	payload := bytes.Repeat([]byte{byte(index), 0x44, 0x47, 0x45, 0x54}, size/5+1)
	payload = payload[:size]
	var output bytes.Buffer
	writer := tar.NewWriter(&output)
	if err := writer.WriteHeader(&tar.Header{
		Name: fmt.Sprintf("layer-%04d.bin", index),
		Mode: 0o644,
		Size: int64(len(payload)),
	}); err != nil {
		tb.Fatal(err)
	}
	if _, err := writer.Write(payload); err != nil {
		tb.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		tb.Fatal(err)
	}
	return output.Bytes()
}

func fixtureGzip(tb testing.TB, raw []byte) []byte {
	tb.Helper()
	var output bytes.Buffer
	writer, err := gzip.NewWriterLevel(&output, gzip.BestSpeed)
	if err != nil {
		tb.Fatal(err)
	}
	if _, err := writer.Write(raw); err != nil {
		tb.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		tb.Fatal(err)
	}
	return output.Bytes()
}

func writeRegistryError(writer http.ResponseWriter, status int, code, message string) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(map[string]interface{}{
		"errors": []map[string]interface{}{
			{"code": code, "message": message},
		},
	})
}
