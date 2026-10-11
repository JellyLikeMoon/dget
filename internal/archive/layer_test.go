package archive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/opencontainers/go-digest"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
)

func TestPrepareLayerReusesGzipByteForByte(t *testing.T) {
	raw := archiveLayerTar(t, 64<<10)
	compressed := gzipBytes(t, raw)
	source := filepath.Join(t.TempDir(), "source.gz")
	if err := os.WriteFile(source, compressed, 0o600); err != nil {
		t.Fatal(err)
	}
	descriptor := v1.Descriptor{
		MediaType: v1.MediaTypeImageLayerGzip,
		Digest:    digest.FromBytes(compressed),
		Size:      int64(len(compressed)),
	}
	prepared, cleanup, err := prepareLayer(context.Background(), t.TempDir(), Layer{
		Descriptor: descriptor,
		Path:       source,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
	if prepared.Path != source || prepared.Name != descriptor.Digest.Encoded()+".tar.gz" ||
		prepared.Size != int64(len(compressed)) {
		t.Fatalf("%#v", prepared)
	}
	got, err := os.ReadFile(prepared.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, compressed) {
		t.Fatal("gzip layer bytes changed")
	}
}

func TestPrepareLayerKeepsRawTar(t *testing.T) {
	raw := archiveLayerTar(t, 8<<10)
	source := filepath.Join(t.TempDir(), "source.tar")
	if err := os.WriteFile(source, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	descriptor := v1.Descriptor{
		MediaType: v1.MediaTypeImageLayer,
		Digest:    digest.FromBytes(raw),
		Size:      int64(len(raw)),
	}
	prepared, cleanup, err := prepareLayer(context.Background(), t.TempDir(), Layer{
		Descriptor: descriptor,
		Path:       source,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
	if prepared.Path != source || prepared.Name != descriptor.Digest.Encoded()+".tar" {
		t.Fatalf("%#v", prepared)
	}
}

func TestPrepareLayerTranscodesZstdOnceToGzipBestSpeed(t *testing.T) {
	raw := archiveLayerTar(t, 64<<10)
	zstdContent := zstdBytes(t, raw)
	source := filepath.Join(t.TempDir(), "source.zst")
	if err := os.WriteFile(source, zstdContent, 0o600); err != nil {
		t.Fatal(err)
	}
	descriptor := v1.Descriptor{
		MediaType: v1.MediaTypeImageLayerZstd,
		Digest:    digest.FromBytes(zstdContent),
		Size:      int64(len(zstdContent)),
	}
	tempDirectory := t.TempDir()
	prepared, cleanup, err := prepareLayer(context.Background(), tempDirectory, Layer{
		Descriptor: descriptor,
		Path:       source,
	})
	if err != nil {
		t.Fatal(err)
	}
	transformed, err := os.ReadFile(prepared.Path)
	if err != nil {
		t.Fatal(err)
	}
	want := gzipBytes(t, raw)
	if !bytes.Equal(transformed, want) {
		t.Fatal("zstd layer was not encoded exactly once with gzip BestSpeed")
	}
	if prepared.Name != digest.FromBytes(transformed).Encoded()+".tar.gz" ||
		prepared.Size != int64(len(transformed)) {
		t.Fatalf("%#v", prepared)
	}
	if got := digest.FromBytes(gunzipBytes(t, transformed)); got != digest.FromBytes(raw) {
		t.Fatalf("transformed diff ID = %s", got)
	}
	if _, err := os.Stat(prepared.Path + ".part"); !os.IsNotExist(err) {
		t.Fatalf("transformation partial remains: %v", err)
	}
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(prepared.Path); !os.IsNotExist(err) {
		t.Fatalf("transformed layer remains after cleanup: %v", err)
	}
}

func TestPrepareLayerRejectsUntrustedSources(t *testing.T) {
	content := []byte("verified fixture content")
	source := filepath.Join(t.TempDir(), "layer")
	if err := os.WriteFile(source, content, 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name       string
		descriptor v1.Descriptor
		path       string
		want       string
	}{
		{
			name:       "invalid digest",
			descriptor: v1.Descriptor{Digest: digest.Digest("invalid"), Size: int64(len(content))},
			path:       source,
			want:       "invalid layer digest",
		},
		{
			name: "missing file",
			descriptor: v1.Descriptor{
				Digest: digest.FromBytes(content),
				Size:   int64(len(content)),
			},
			path: filepath.Join(t.TempDir(), "missing"),
			want: "open layer",
		},
		{
			name: "size mismatch",
			descriptor: v1.Descriptor{
				Digest: digest.FromBytes(content),
				Size:   int64(len(content) + 1),
			},
			path: source,
			want: "size mismatch",
		},
		{
			name: "digest mismatch",
			descriptor: v1.Descriptor{
				Digest: digest.FromBytes(bytes.Repeat([]byte{'x'}, len(content))),
				Size:   int64(len(content)),
			},
			path: source,
			want: "digest mismatch",
		},
		{
			name: "unsupported media type",
			descriptor: v1.Descriptor{
				MediaType: "application/x-unsupported-layer",
				Digest:    digest.FromBytes(content),
				Size:      int64(len(content)),
			},
			path: source,
			want: "unsupported layer media type",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, cleanup, err := prepareLayer(
				context.Background(),
				t.TempDir(),
				Layer{Descriptor: tt.descriptor, Path: tt.path},
			)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
			if cleanup == nil {
				t.Fatal("cleanup callback is nil")
			}
		})
	}
}

func TestPrepareZstdLayerCleansUpOnDecodeCancellationAndCreateFailures(t *testing.T) {
	raw := archiveLayerTar(t, 8<<10)
	validZstd := zstdBytes(t, raw)
	validSource := filepath.Join(t.TempDir(), "valid.zst")
	if err := os.WriteFile(validSource, validZstd, 0o600); err != nil {
		t.Fatal(err)
	}
	validDescriptor := v1.Descriptor{
		MediaType: v1.MediaTypeImageLayerZstd,
		Digest:    digest.FromBytes(validZstd),
		Size:      int64(len(validZstd)),
	}

	t.Run("invalid zstd", func(t *testing.T) {
		content := []byte("not a zstd stream")
		source := filepath.Join(t.TempDir(), "invalid.zst")
		if err := os.WriteFile(source, content, 0o600); err != nil {
			t.Fatal(err)
		}
		_, cleanup, err := prepareLayer(context.Background(), t.TempDir(), Layer{
			Descriptor: v1.Descriptor{
				MediaType: v1.MediaTypeImageLayerZstd,
				Digest:    digest.FromBytes(content),
				Size:      int64(len(content)),
			},
			Path: source,
		})
		if err == nil || !strings.Contains(err.Error(), "transform zstd layer") {
			t.Fatalf("error = %v", err)
		}
		if cleanupErr := cleanup(); cleanupErr != nil {
			t.Fatal(cleanupErr)
		}
	})

	t.Run("canceled", func(t *testing.T) {
		directory := t.TempDir()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, cleanup, err := prepareLayer(ctx, directory, Layer{
			Descriptor: validDescriptor,
			Path:       validSource,
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v", err)
		}
		if cleanupErr := cleanup(); cleanupErr != nil {
			t.Fatal(cleanupErr)
		}
		entries, readErr := os.ReadDir(directory)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if len(entries) != 0 {
			t.Fatalf("transform artifacts remain: %#v", entries)
		}
	})

	t.Run("transform directory is a file", func(t *testing.T) {
		blocked := filepath.Join(t.TempDir(), "blocked")
		if err := os.WriteFile(blocked, []byte("file"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, _, err := prepareLayer(context.Background(), blocked, Layer{
			Descriptor: validDescriptor,
			Path:       validSource,
		})
		if err == nil || !strings.Contains(err.Error(), "transform directory") {
			t.Fatalf("error = %v", err)
		}
	})

	t.Run("partial path is a directory", func(t *testing.T) {
		directory := t.TempDir()
		partial := filepath.Join(
			directory,
			validDescriptor.Digest.Encoded()+".tar.gz.part",
		)
		if err := os.Mkdir(partial, 0o700); err != nil {
			t.Fatal(err)
		}
		_, cleanup, err := prepareLayer(context.Background(), directory, Layer{
			Descriptor: validDescriptor,
			Path:       validSource,
		})
		if err == nil || !strings.Contains(err.Error(), "create transformed layer") {
			t.Fatalf("error = %v", err)
		}
		if cleanupErr := cleanup(); cleanupErr != nil {
			t.Fatal(cleanupErr)
		}
	})
}

func gzipBytes(t testing.TB, raw []byte) []byte {
	t.Helper()
	var output bytes.Buffer
	writer, err := gzip.NewWriterLevel(&output, gzip.BestSpeed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func zstdBytes(t *testing.T, raw []byte) []byte {
	t.Helper()
	var output bytes.Buffer
	writer, err := zstd.NewWriter(&output)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func gunzipBytes(t *testing.T, compressed []byte) []byte {
	t.Helper()
	reader, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	return raw
}

func archiveLayerTar(t *testing.T, size int) []byte {
	t.Helper()
	payload := bytes.Repeat([]byte("dget-archive-layer-"), size/len("dget-archive-layer-")+1)
	payload = payload[:size]
	var output bytes.Buffer
	writer := tar.NewWriter(&output)
	if err := writer.WriteHeader(&tar.Header{
		Name: "fixture.bin",
		Mode: 0o644,
		Size: int64(len(payload)),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}
