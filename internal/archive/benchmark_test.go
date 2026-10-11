package archive

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/JellyLikeMoon/dget/internal/progress"
	"github.com/JellyLikeMoon/dget/internal/reference"
	"github.com/opencontainers/go-digest"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
)

func BenchmarkWriteArchiveFixture(b *testing.B) {
	fixture := newArchiveFixture(b, 64, 256<<10)
	b.ReportAllocs()
	b.SetBytes(16 << 20)
	b.ResetTimer()
	for index := 0; index < b.N; index++ {
		destination := filepath.Join(b.TempDir(), "fixture-img.tar.gz")
		if _, err := Write(context.Background(), destination, fixture, progress.Discard()); err != nil {
			b.Fatal(err)
		}
	}
}

func newArchiveFixture(tb testing.TB, layerCount, layerBytes int) Image {
	tb.Helper()
	root := tb.TempDir()
	imageReference, err := reference.ParseImage("registry.example/acme/fixture:latest", "registry-1.docker.io")
	if err != nil {
		tb.Fatal(err)
	}
	configRaw := []byte(`{"architecture":"amd64","os":"linux","rootfs":{"type":"layers"}}`)
	configPath := filepath.Join(root, "config.json")
	if err := os.WriteFile(configPath, configRaw, 0o600); err != nil {
		tb.Fatal(err)
	}
	image := Image{
		Reference: imageReference,
		Platform:  reference.Platform{OS: "linux", Architecture: "amd64"},
		Config: v1.Descriptor{
			MediaType: v1.MediaTypeImageConfig,
			Digest:    digest.FromBytes(configRaw),
			Size:      int64(len(configRaw)),
		},
		ConfigPath: configPath,
		Layers:     make([]Layer, 0, layerCount),
	}
	for layerIndex := 0; layerIndex < layerCount; layerIndex++ {
		raw := deterministicArchiveLayer(layerIndex, layerBytes)
		compressed := gzipBytes(tb, raw)
		path := filepath.Join(root, fmt.Sprintf("layer-%03d.gz", layerIndex))
		if err := os.WriteFile(path, compressed, 0o600); err != nil {
			tb.Fatal(err)
		}
		image.Layers = append(image.Layers, Layer{
			Descriptor: v1.Descriptor{
				MediaType: v1.MediaTypeImageLayerGzip,
				Digest:    digest.FromBytes(compressed),
				Size:      int64(len(compressed)),
			},
			Path: path,
		})
	}
	return image
}

func deterministicArchiveLayer(layerIndex, size int) []byte {
	data := make([]byte, size)
	var blockIndex uint64
	for offset := 0; offset < len(data); {
		seed := fmt.Sprintf("dget-legacy-layer-%d-block-%d", layerIndex, blockIndex)
		block := sha256.Sum256([]byte(seed))
		offset += copy(data[offset:], block[:])
		blockIndex++
	}
	return data
}
