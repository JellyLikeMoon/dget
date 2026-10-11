package pull

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JellyLikeMoon/dget/internal/progress"
	"github.com/JellyLikeMoon/dget/internal/reference"
	"github.com/JellyLikeMoon/dget/internal/registry"
	"github.com/JellyLikeMoon/dget/internal/testutil"
	"github.com/opencontainers/go-digest"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
)

func TestPullConcurrencyNeverExceedsSync(t *testing.T) {
	fixture := testutil.NewRegistry(t, testutil.Options{Layers: 40, BlockLayers: true})
	resolved := resolvePullFixture(t, fixture)
	puller, err := New(registry.NewClient(fixture.Client(), registry.Credentials{}, pullTestLogger()), Options{
		Concurrency: 3,
		CacheDir:    t.TempDir(),
		OutputDir:   t.TempDir(),
		Observer:    progress.Discard(),
		Logger:      pullTestLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := puller.Pull(context.Background(), resolved)
		done <- err
	}()
	fixture.WaitForRequests(t, 3)
	if got := fixture.MaxActiveRequests(); got > 3 {
		t.Fatalf("max requests = %d", got)
	}
	fixture.ReleaseLayers()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestNewPullerRejectsInvalidConcurrency(t *testing.T) {
	for _, concurrency := range []int{0, -1} {
		_, err := New(&fixtureBlobSource{}, Options{
			Concurrency: concurrency,
			CacheDir:    t.TempDir(),
			OutputDir:   t.TempDir(),
			Observer:    progress.Discard(),
			Logger:      pullTestLogger(),
		})
		if err == nil || !strings.Contains(err.Error(), "concurrency") {
			t.Fatalf("concurrency %d error = %v", concurrency, err)
		}
	}
}

func TestNewPullerRejectsInvalidPathsAndAppliesSafeDefaults(t *testing.T) {
	validSource := &fixtureBlobSource{}
	tests := []struct {
		name    string
		source  Registry
		options Options
		want    string
	}{
		{
			name:   "nil registry",
			source: nil,
			options: Options{
				Concurrency: 1,
				CacheDir:    t.TempDir(),
				OutputDir:   t.TempDir(),
			},
			want: "registry is nil",
		},
		{
			name:   "empty cache",
			source: validSource,
			options: Options{
				Concurrency: 1,
				OutputDir:   t.TempDir(),
			},
			want: "cache directory is empty",
		},
		{
			name:   "empty output",
			source: validSource,
			options: Options{
				Concurrency: 1,
				CacheDir:    t.TempDir(),
			},
			want: "output directory is empty",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New(tt.source, tt.options)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
		})
	}

	blockedOutput := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blockedOutput, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := New(validSource, Options{
		Concurrency: 1,
		CacheDir:    t.TempDir(),
		OutputDir:   blockedOutput,
	})
	if err == nil || !strings.Contains(err.Error(), "create output directory") {
		t.Fatalf("blocked output error = %v", err)
	}

	puller, err := New(validSource, Options{
		Concurrency: 1,
		CacheDir:    t.TempDir(),
		OutputDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if puller.options.Observer == nil || puller.options.Logger == nil {
		t.Fatalf("defaults were not applied: %#v", puller.options)
	}
}

func TestReadImageConfigRejectsInvalidInputs(t *testing.T) {
	for _, declaredSize := range []int64{-1, maxImageConfigBytes + 1} {
		if _, err := readImageConfig("unused", declaredSize); err == nil ||
			!strings.Contains(err.Error(), "exceeds limit") {
			t.Fatalf("declared size %d error = %v", declaredSize, err)
		}
	}
	if _, err := readImageConfig(filepath.Join(t.TempDir(), "missing"), 1); err == nil ||
		!strings.Contains(err.Error(), "read image config") {
		t.Fatalf("missing config error = %v", err)
	}
	invalidPath := filepath.Join(t.TempDir(), "invalid.json")
	if err := os.WriteFile(invalidPath, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readImageConfig(invalidPath, 1); err == nil ||
		!strings.Contains(err.Error(), "decode image config") {
		t.Fatalf("invalid config error = %v", err)
	}
}

func TestPullFirstLayerErrorCancelsWorkers(t *testing.T) {
	resolved, source := failingResolvedImage(t, 20)
	outputDirectory := t.TempDir()
	puller, err := New(source, Options{
		Concurrency: 3,
		CacheDir:    t.TempDir(),
		OutputDir:   outputDirectory,
		Observer:    progress.Discard(),
		Logger:      pullTestLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	before := runtime.NumGoroutine()
	_, err = puller.Pull(context.Background(), resolved)
	if err == nil || !strings.Contains(err.Error(), "first layer failed") {
		t.Fatalf("error = %v", err)
	}
	if got := source.maxActive.Load(); got > 3 {
		t.Fatalf("max active requests = %d", got)
	}
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > before+5 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > before+5 {
		t.Fatalf("goroutines before=%d after=%d", before, after)
	}
	entries, readErr := os.ReadDir(outputDirectory)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if len(entries) != 0 {
		t.Fatalf("output directory contains artifacts: %#v", entries)
	}
}

func TestPullSecondRunUsesOnlyVerifiedCache(t *testing.T) {
	fixture := testutil.NewRegistry(t, testutil.Options{Layers: 8})
	resolved := resolvePullFixture(t, fixture)
	puller, err := New(registry.NewClient(fixture.Client(), registry.Credentials{}, pullTestLogger()), Options{
		Concurrency: 3,
		CacheDir:    t.TempDir(),
		OutputDir:   t.TempDir(),
		Observer:    progress.Discard(),
		Logger:      pullTestLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	first, err := puller.Pull(context.Background(), resolved)
	if err != nil {
		t.Fatal(err)
	}
	requestsAfterFirst := fixture.BlobRequests()
	second, err := puller.Pull(context.Background(), resolved)
	if err != nil {
		t.Fatal(err)
	}
	if fixture.BlobRequests() != requestsAfterFirst {
		t.Fatalf("second pull made %d blob requests", fixture.BlobRequests()-requestsAfterFirst)
	}
	if first.CachedBlobs != 0 || second.CachedBlobs != len(resolved.Layers)+1 {
		t.Fatalf("first cached=%d second cached=%d", first.CachedBlobs, second.CachedBlobs)
	}
}

func TestPullGoroutinesScaleWithConcurrencyNotLayerCount(t *testing.T) {
	small := pullGoroutineDelta(t, 10)
	large := pullGoroutineDelta(t, 1000)
	difference := large - small
	if difference < 0 {
		difference = -difference
	}
	if difference >= 10 {
		t.Fatalf("goroutine delta changed from %d to %d", small, large)
	}
}

func TestPullEmitsByteProgressAndCacheStatus(t *testing.T) {
	fixture := testutil.NewRegistry(t, testutil.Options{Layers: 2, LayerRawBytes: 64 << 10})
	resolved := resolvePullFixture(t, fixture)
	sink := &captureProgressSink{}
	puller, err := New(registry.NewClient(fixture.Client(), registry.Credentials{}, pullTestLogger()), Options{
		Concurrency: 2,
		CacheDir:    t.TempDir(),
		OutputDir:   t.TempDir(),
		Observer:    sink,
		Logger:      pullTestLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := puller.Pull(context.Background(), resolved); err != nil {
		t.Fatal(err)
	}
	if !sink.contains(func(event progress.Event) bool {
		return event.Phase == progress.PhaseDownload &&
			event.Completed > 0 && event.Total > 0 &&
			strings.Contains(event.Message, "cache_hit=false")
	}) {
		t.Fatalf("first pull events = %#v", sink.snapshot())
	}

	sink.reset()
	if _, err := puller.Pull(context.Background(), resolved); err != nil {
		t.Fatal(err)
	}
	if !sink.contains(func(event progress.Event) bool {
		return event.Done && strings.Contains(event.Message, "cache_hit=true")
	}) {
		t.Fatalf("second pull events = %#v", sink.snapshot())
	}
}

func TestPullEmitsImageMetadataBeforeDownloads(t *testing.T) {
	fixture := testutil.NewRegistry(t, testutil.Options{Layers: 2})
	resolved := resolvePullFixture(t, fixture)
	outputDirectory := t.TempDir()
	sink := &captureProgressSink{}
	puller, err := New(
		registry.NewClient(fixture.Client(), registry.Credentials{}, pullTestLogger()),
		Options{
			Concurrency: 2,
			CacheDir:    t.TempDir(),
			OutputDir:   outputDirectory,
			Observer:    sink,
			Logger:      pullTestLogger(),
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := puller.Pull(context.Background(), resolved); err != nil {
		t.Fatal(err)
	}

	events := sink.snapshot()
	if len(events) < len(resolved.Layers)+1 {
		t.Fatalf("events = %#v", events)
	}
	wantImageSize := resolved.Config.Size
	for _, layer := range resolved.Layers {
		wantImageSize += layer.Size
	}
	for index, layer := range resolved.Layers {
		event := events[index]
		if event.LayerIndex != index+1 ||
			event.ID != layer.Digest.String() ||
			event.Message != "layer waiting" ||
			event.Total != layer.Size ||
			event.Repository != resolved.Reference.ArchiveTag() ||
			event.OutputPath != outputDirectory ||
			event.ImageSize != wantImageSize {
			t.Fatalf("initial layer event %d = %#v", index, event)
		}
	}
	configEvent := events[len(resolved.Layers)]
	if configEvent.ID != resolved.Config.Digest.String() ||
		configEvent.LayerIndex != 0 ||
		configEvent.Repository != resolved.Reference.ArchiveTag() ||
		configEvent.OutputPath != outputDirectory ||
		configEvent.ImageSize != wantImageSize ||
		!strings.Contains(configEvent.Message, "image config") {
		t.Fatalf("config event = %#v", configEvent)
	}
}

func TestPullWritesArchiveToOutputDirectory(t *testing.T) {
	fixture := testutil.NewRegistry(t, testutil.Options{Layers: 2})
	resolved := resolvePullFixture(t, fixture)
	outputDirectory := t.TempDir()
	puller, err := New(registry.NewClient(fixture.Client(), registry.Credentials{}, pullTestLogger()), Options{
		Concurrency: 2,
		CacheDir:    t.TempDir(),
		OutputDir:   outputDirectory,
		Observer:    progress.Discard(),
		Logger:      pullTestLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := puller.Pull(context.Background(), resolved)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(result.Path) != outputDirectory ||
		!strings.HasSuffix(result.Path, "-img.tar.gz") || result.Size <= 0 {
		t.Fatalf("%#v", result)
	}
	if info, err := os.Stat(result.Path); err != nil || info.Size() != result.Size {
		t.Fatalf("archive stat=%v error=%v result=%#v", info, err, result)
	}
}

func pullGoroutineDelta(t *testing.T, layerCount int) int {
	t.Helper()
	fixture := testutil.NewRegistry(t, testutil.Options{
		Layers:        layerCount,
		LayerRawBytes: 64,
		BlockLayers:   true,
	})
	resolved := resolvePullFixture(t, fixture)
	puller, err := New(registry.NewClient(fixture.Client(), registry.Credentials{}, pullTestLogger()), Options{
		Concurrency: 3,
		CacheDir:    t.TempDir(),
		OutputDir:   t.TempDir(),
		Observer:    progress.Discard(),
		Logger:      pullTestLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	before := runtime.NumGoroutine()
	done := make(chan error, 1)
	go func() {
		_, err := puller.Pull(context.Background(), resolved)
		done <- err
	}()
	fixture.WaitForRequests(t, 3)
	delta := runtime.NumGoroutine() - before
	fixture.ReleaseLayers()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return delta
}

func resolvePullFixture(t *testing.T, fixture *testutil.Registry) registry.ResolvedImage {
	t.Helper()
	image, err := reference.ParseImage(fixture.Image("fixture:latest"), "registry-1.docker.io")
	if err != nil {
		t.Fatal(err)
	}
	platform, err := reference.ParsePlatform("linux/amd64")
	if err != nil {
		t.Fatal(err)
	}
	client := registry.NewClient(fixture.Client(), registry.Credentials{}, pullTestLogger())
	resolved, err := client.Resolve(context.Background(), image, platform)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

type fixtureBlobSource struct{}

func (f *fixtureBlobSource) OpenBlob(
	context.Context,
	reference.Image,
	v1.Descriptor,
	int64,
) (registry.BlobResponse, error) {
	return registry.BlobResponse{}, errors.New("not implemented")
}

type failingBlobSource struct {
	configDigest digest.Digest
	config       []byte
	firstLayer   digest.Digest
	active       atomic.Int64
	maxActive    atomic.Int64
}

func failingResolvedImage(t *testing.T, layerCount int) (registry.ResolvedImage, *failingBlobSource) {
	t.Helper()
	layers := make([]v1.Descriptor, 0, layerCount)
	diffIDs := make([]digest.Digest, 0, layerCount)
	for index := 0; index < layerCount; index++ {
		content := []byte{byte(index), byte(index >> 8), 0x42}
		layers = append(layers, v1.Descriptor{
			MediaType: v1.MediaTypeImageLayer,
			Digest:    digest.FromBytes(content),
			Size:      int64(len(content)),
		})
		diffIDs = append(diffIDs, digest.FromBytes(content))
	}
	config, err := json.Marshal(map[string]interface{}{
		"rootfs": map[string]interface{}{"diff_ids": diffIDs},
	})
	if err != nil {
		t.Fatal(err)
	}
	configDescriptor := v1.Descriptor{
		MediaType: v1.MediaTypeImageConfig,
		Digest:    digest.FromBytes(config),
		Size:      int64(len(config)),
	}
	return registry.ResolvedImage{
			Reference: reference.Image{Registry: "registry.invalid", Repository: "acme/app", Tag: "latest"},
			Platform:  reference.Platform{OS: "linux", Architecture: "amd64"},
			Config:    configDescriptor,
			Layers:    layers,
		}, &failingBlobSource{
			configDigest: configDescriptor.Digest,
			config:       config,
			firstLayer:   layers[0].Digest,
		}
}

func (f *failingBlobSource) OpenBlob(
	ctx context.Context,
	_ reference.Image,
	descriptor v1.Descriptor,
	offset int64,
) (registry.BlobResponse, error) {
	if descriptor.Digest == f.configDigest {
		return registry.BlobResponse{
			Body:       io.NopCloser(bytes.NewReader(f.config[offset:])),
			StatusCode: http.StatusOK,
			Length:     int64(len(f.config)) - offset,
		}, nil
	}
	active := f.active.Add(1)
	defer f.active.Add(-1)
	for {
		maximum := f.maxActive.Load()
		if active <= maximum || f.maxActive.CompareAndSwap(maximum, active) {
			break
		}
	}
	if descriptor.Digest == f.firstLayer {
		return registry.BlobResponse{}, &registry.RegistryError{
			Operation:  "download layer",
			StatusCode: http.StatusNotFound,
			Code:       "BLOB_UNKNOWN",
			Message:    "first layer failed",
		}
	}
	<-ctx.Done()
	return registry.BlobResponse{}, context.Cause(ctx)
}

func pullTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

type captureProgressSink struct {
	mu     sync.Mutex
	events []progress.Event
}

func (s *captureProgressSink) Observe(event progress.Event) {
	s.mu.Lock()
	s.events = append(s.events, event)
	s.mu.Unlock()
}

func (s *captureProgressSink) snapshot() []progress.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]progress.Event(nil), s.events...)
}

func (s *captureProgressSink) contains(match func(progress.Event) bool) bool {
	for _, event := range s.snapshot() {
		if match(event) {
			return true
		}
	}
	return false
}

func (s *captureProgressSink) reset() {
	s.mu.Lock()
	s.events = nil
	s.mu.Unlock()
}
