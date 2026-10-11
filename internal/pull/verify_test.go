package pull

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/opencontainers/go-digest"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
)

func TestVerifyDiffIDAllCompression(t *testing.T) {
	raw := testLayerTar(t, 64<<10)
	want := digest.FromBytes(raw)
	for _, mediaType := range []string{
		v1.MediaTypeImageLayerGzip,
		v1.MediaTypeImageLayerZstd,
		v1.MediaTypeImageLayer,
	} {
		t.Run(mediaType, func(t *testing.T) {
			path := encodeLayer(t, raw, mediaType)
			if err := verifyDiffID(path, mediaType, want); err != nil {
				t.Errorf("%s: %v", mediaType, err)
			}
		})
	}
}

func TestVerifyDiffIDRejectsTruncatedCompression(t *testing.T) {
	raw := testLayerTar(t, 8<<10)
	want := digest.FromBytes(raw)
	for _, mediaType := range []string{
		v1.MediaTypeImageLayerGzip,
		v1.MediaTypeImageLayerZstd,
	} {
		t.Run(mediaType, func(t *testing.T) {
			path := encodeLayer(t, raw, mediaType)
			content, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, content[:len(content)/2], 0o600); err != nil {
				t.Fatal(err)
			}
			if err := verifyDiffID(path, mediaType, want); err == nil {
				t.Fatal("truncated layer passed verification")
			}
		})
	}
}

func TestVerifyDiffIDRejectsWrongDigestAndMediaType(t *testing.T) {
	raw := testLayerTar(t, 4<<10)
	path := encodeLayer(t, raw, v1.MediaTypeImageLayer)
	if err := verifyDiffID(path, v1.MediaTypeImageLayer, digest.FromString("wrong")); err == nil ||
		!strings.Contains(err.Error(), "diff ID") {
		t.Fatalf("wrong digest error = %v", err)
	}
	if err := verifyDiffID(path, "application/vnd.example.layer", digest.FromBytes(raw)); err == nil ||
		!strings.Contains(err.Error(), "media type") {
		t.Fatalf("unknown media type error = %v", err)
	}
}

func testLayerTar(t *testing.T, size int) []byte {
	t.Helper()
	payload := bytes.Repeat([]byte("dget-layer-fixture-"), size/len("dget-layer-fixture-")+1)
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

func encodeLayer(t *testing.T, raw []byte, mediaType string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "layer")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	var writeErr error
	switch mediaType {
	case v1.MediaTypeImageLayerGzip:
		writer := gzip.NewWriter(file)
		if _, writeErr = writer.Write(raw); writeErr == nil {
			writeErr = writer.Close()
		}
	case v1.MediaTypeImageLayerZstd:
		writer, err := zstd.NewWriter(file)
		if err != nil {
			_ = file.Close()
			t.Fatal(err)
		}
		if _, writeErr = writer.Write(raw); writeErr == nil {
			writeErr = writer.Close()
		}
	case v1.MediaTypeImageLayer:
		_, writeErr = file.Write(raw)
	default:
		_ = file.Close()
		t.Fatalf("unsupported test media type %q", mediaType)
	}
	closeErr := file.Close()
	if writeErr != nil {
		t.Fatal(writeErr)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	return path
}
