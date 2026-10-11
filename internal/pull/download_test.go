package pull

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JellyLikeMoon/dget/internal/reference"
	"github.com/JellyLikeMoon/dget/internal/registry"
	"github.com/opencontainers/go-digest"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
)

func TestDownloadResumesExistingPartial(t *testing.T) {
	content := []byte("0123456789")
	descriptor := blobDescriptor(content)
	fake := &fakeBlobRegistry{open: func(offset int64) (registry.BlobResponse, error) {
		if offset != 5 {
			t.Fatalf("offset = %d", offset)
		}
		return registry.BlobResponse{
			Body:         io.NopCloser(bytes.NewReader(content[offset:])),
			StatusCode:   206,
			ContentRange: "bytes 5-9/10",
			Length:       5,
		}, nil
	}}
	downloader := testDownloader(t, fake)
	_, partial, err := downloader.cache.paths(descriptor.Digest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(partial), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(partial, content[:5], 0o600); err != nil {
		t.Fatal(err)
	}

	result, err := downloader.download(context.Background(), reference.Image{}, descriptor)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Resumed || result.DownloadedBytes != 5 {
		t.Fatalf("%#v", result)
	}
	assertFileContent(t, result.Path, content)
}

func TestDownloadRangeIgnoredRestartsFromResponseBody(t *testing.T) {
	content := []byte("0123456789")
	descriptor := blobDescriptor(content)
	fake := &fakeBlobRegistry{open: func(offset int64) (registry.BlobResponse, error) {
		if offset != 5 {
			t.Fatalf("offset = %d", offset)
		}
		return registry.BlobResponse{
			Body:       io.NopCloser(bytes.NewReader(content)),
			StatusCode: 200,
			Length:     int64(len(content)),
		}, nil
	}}
	downloader := testDownloader(t, fake)
	_, partial, _ := downloader.cache.paths(descriptor.Digest)
	if err := os.MkdirAll(filepath.Dir(partial), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(partial, content[:5], 0o600); err != nil {
		t.Fatal(err)
	}

	result, err := downloader.download(context.Background(), reference.Image{}, descriptor)
	if err != nil {
		t.Fatal(err)
	}
	if result.Resumed || result.DownloadedBytes != int64(len(content)) {
		t.Fatalf("%#v", result)
	}
	assertFileContent(t, result.Path, content)
}

func TestDownloadRejectsMismatchedContentRange(t *testing.T) {
	content := []byte("0123456789")
	descriptor := blobDescriptor(content)
	fake := &fakeBlobRegistry{open: func(offset int64) (registry.BlobResponse, error) {
		return registry.BlobResponse{
			Body:         io.NopCloser(bytes.NewReader(content[offset:])),
			StatusCode:   206,
			ContentRange: "bytes 4-9/10",
			Length:       6,
		}, nil
	}}
	downloader := testDownloader(t, fake)
	_, partial, _ := downloader.cache.paths(descriptor.Digest)
	if err := os.MkdirAll(filepath.Dir(partial), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(partial, content[:5], 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := downloader.download(context.Background(), reference.Image{}, descriptor)
	if err == nil || !strings.Contains(err.Error(), "Content-Range") {
		t.Fatalf("error = %v", err)
	}
}

func TestDownloadDigestOrSizeMismatchRemovesPartial(t *testing.T) {
	tests := []struct {
		name       string
		descriptor v1.Descriptor
		content    []byte
	}{
		{
			name:       "digest",
			descriptor: blobDescriptor([]byte("expected")),
			content:    []byte("corrupt!"),
		},
		{
			name: "size",
			descriptor: v1.Descriptor{
				Digest: digest.FromBytes([]byte("short")),
				Size:   10,
			},
			content: []byte("short"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeBlobRegistry{open: func(offset int64) (registry.BlobResponse, error) {
				return registry.BlobResponse{
					Body:       io.NopCloser(bytes.NewReader(tt.content)),
					StatusCode: 200,
					Length:     int64(len(tt.content)),
				}, nil
			}}
			downloader := testDownloader(t, fake)
			_, partial, _ := downloader.cache.paths(tt.descriptor.Digest)
			_, err := downloader.download(context.Background(), reference.Image{}, tt.descriptor)
			if err == nil {
				t.Fatal("corrupt download succeeded")
			}
			if _, statErr := os.Stat(partial); !os.IsNotExist(statErr) {
				t.Fatalf("partial remains after integrity failure: %v", statErr)
			}
		})
	}
}

func TestInterruptedDownloadRetainsOnlySafePartial(t *testing.T) {
	content := []byte("0123456789")
	descriptor := blobDescriptor(content)
	fake := &fakeBlobRegistry{open: func(offset int64) (registry.BlobResponse, error) {
		if offset >= int64(len(content)) {
			return registry.BlobResponse{}, errors.New("unexpected complete offset")
		}
		end := offset + 1
		return registry.BlobResponse{
			Body: &readThenError{
				data: content[offset:end],
				err:  errors.New("connection interrupted"),
			},
			StatusCode: func() int {
				if offset == 0 {
					return 200
				}
				return 206
			}(),
			ContentRange: fmt.Sprintf("bytes %d-%d/%d", offset, end-1, len(content)),
			Length:       1,
		}, nil
	}}
	downloader := testDownloader(t, fake)
	_, err := downloader.download(context.Background(), reference.Image{}, descriptor)
	if err == nil {
		t.Fatal("interrupted download succeeded")
	}
	complete, partial, _ := downloader.cache.paths(descriptor.Digest)
	if _, statErr := os.Stat(complete); !os.IsNotExist(statErr) {
		t.Fatalf("final blob exists: %v", statErr)
	}
	info, statErr := os.Stat(partial)
	if statErr != nil {
		t.Fatal(statErr)
	}
	if info.Size() != 4 {
		t.Fatalf("partial size = %d, want 4 attempts worth of data", info.Size())
	}
}

func TestDownloadUsesCacheWithoutRegistryRequest(t *testing.T) {
	content := []byte("cached content")
	descriptor := blobDescriptor(content)
	fake := &fakeBlobRegistry{open: func(offset int64) (registry.BlobResponse, error) {
		t.Fatal("registry called for cache hit")
		return registry.BlobResponse{}, nil
	}}
	downloader := testDownloader(t, fake)
	complete, _, _ := downloader.cache.paths(descriptor.Digest)
	if err := os.MkdirAll(filepath.Dir(complete), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(complete, content, 0o600); err != nil {
		t.Fatal(err)
	}

	result, err := downloader.download(context.Background(), reference.Image{}, descriptor)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Cached || result.DownloadedBytes != 0 || result.Path != complete {
		t.Fatalf("%#v", result)
	}
}

func TestDownloadCommitsCompletePartialWithoutRegistryRequest(t *testing.T) {
	content := []byte("complete partial content")
	descriptor := blobDescriptor(content)
	fake := &fakeBlobRegistry{open: func(offset int64) (registry.BlobResponse, error) {
		t.Fatalf("registry called at offset %d for a complete partial", offset)
		return registry.BlobResponse{}, nil
	}}
	downloader := testDownloader(t, fake)
	complete, partial, err := downloader.cache.paths(descriptor.Digest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(partial), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(partial, content, 0o600); err != nil {
		t.Fatal(err)
	}

	result, err := downloader.download(context.Background(), reference.Image{}, descriptor)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Resumed || result.Cached || result.Path != complete || result.DownloadedBytes != 0 {
		t.Fatalf("%#v", result)
	}
	assertFileContent(t, complete, content)
	if _, statErr := os.Stat(partial); !os.IsNotExist(statErr) {
		t.Fatalf("partial remains: %v", statErr)
	}
}

func TestDownloadRetriesRegistryErrorAndHonorsRetryAfter(t *testing.T) {
	content := []byte("eventual content")
	descriptor := blobDescriptor(content)
	var calls int
	fake := &fakeBlobRegistry{open: func(offset int64) (registry.BlobResponse, error) {
		calls++
		if calls == 1 {
			return registry.BlobResponse{}, &registry.RegistryError{
				Operation:  "blob",
				StatusCode: 429,
				Retryable:  true,
				RetryAfter: "3",
			}
		}
		return registry.BlobResponse{
			Body:       io.NopCloser(bytes.NewReader(content)),
			StatusCode: 200,
			Length:     int64(len(content)),
		}, nil
	}}
	downloader := testDownloader(t, fake)
	var delays []time.Duration
	downloader.sleep = func(_ context.Context, delay time.Duration) error {
		delays = append(delays, delay)
		return nil
	}

	result, err := downloader.download(context.Background(), reference.Image{}, descriptor)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 || len(delays) != 1 || delays[0] != 3*time.Second {
		t.Fatalf("calls=%d delays=%v result=%#v", calls, delays, result)
	}
}

type fakeBlobRegistry struct {
	mu      sync.Mutex
	offsets []int64
	open    func(offset int64) (registry.BlobResponse, error)
}

func (f *fakeBlobRegistry) OpenBlob(
	_ context.Context,
	_ reference.Image,
	_ v1.Descriptor,
	offset int64,
) (registry.BlobResponse, error) {
	f.mu.Lock()
	f.offsets = append(f.offsets, offset)
	f.mu.Unlock()
	return f.open(offset)
}

type readThenError struct {
	data []byte
	err  error
}

func (r *readThenError) Read(destination []byte) (int, error) {
	if len(r.data) > 0 {
		count := copy(destination, r.data)
		r.data = r.data[count:]
		return count, nil
	}
	return 0, r.err
}

func (r *readThenError) Close() error {
	return nil
}

func testDownloader(t *testing.T, source blobRegistry) *blobDownloader {
	t.Helper()
	downloader, err := newBlobDownloader(source, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	downloader.sleep = func(context.Context, time.Duration) error { return nil }
	downloader.jitter = func(delay time.Duration) time.Duration { return delay }
	return downloader
}

func blobDescriptor(content []byte) v1.Descriptor {
	return v1.Descriptor{
		Digest: digest.FromBytes(content),
		Size:   int64(len(content)),
	}
}

func assertFileContent(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("content = %q, want %q", got, want)
	}
}
