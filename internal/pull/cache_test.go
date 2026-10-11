package pull

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/opencontainers/go-digest"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
)

func TestCachePathsAreContentAddressedAndContained(t *testing.T) {
	root := filepath.Join(t.TempDir(), "cache")
	cache, err := newBlobCache(root)
	if err != nil {
		t.Fatal(err)
	}
	value := digest.FromString("fixture-blob")
	complete, partial, err := cache.paths(value)
	if err != nil {
		t.Fatal(err)
	}
	if complete != filepath.Join(root, "sha256", value.Encoded()) {
		t.Fatalf("complete = %q", complete)
	}
	if partial != complete+".part" {
		t.Fatalf("partial = %q", partial)
	}
	for _, path := range []string{complete, partial} {
		relative, err := filepath.Rel(root, path)
		if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			t.Fatalf("path escaped cache root: %q", path)
		}
	}
}

func TestCacheRejectsAndRemovesSameSizeCorruption(t *testing.T) {
	root := filepath.Join(t.TempDir(), "cache")
	cache, err := newBlobCache(root)
	if err != nil {
		t.Fatal(err)
	}
	expected := []byte("expected")
	corrupt := []byte("corrupt!")
	descriptor := v1.Descriptor{
		Digest: digest.FromBytes(expected),
		Size:   int64(len(expected)),
	}
	complete, _, err := cache.paths(descriptor.Digest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(complete), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(complete, corrupt, 0o600); err != nil {
		t.Fatal(err)
	}

	path, hit, err := cache.openVerified(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	if hit || path != "" {
		t.Fatalf("path=%q hit=%v", path, hit)
	}
	if _, err := os.Stat(complete); !os.IsNotExist(err) {
		t.Fatalf("corrupt cache still exists: %v", err)
	}
}

func TestCacheAcceptsVerifiedBlob(t *testing.T) {
	root := filepath.Join(t.TempDir(), "cache")
	cache, err := newBlobCache(root)
	if err != nil {
		t.Fatal(err)
	}
	content := []byte("verified fixture blob")
	descriptor := v1.Descriptor{
		Digest: digest.FromBytes(content),
		Size:   int64(len(content)),
	}
	complete, _, err := cache.paths(descriptor.Digest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(complete), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(complete, content, 0o600); err != nil {
		t.Fatal(err)
	}

	path, hit, err := cache.openVerified(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	if !hit || path != complete {
		t.Fatalf("path=%q hit=%v", path, hit)
	}
}

func TestCacheRejectsInvalidDigestPath(t *testing.T) {
	cache, err := newBlobCache(filepath.Join(t.TempDir(), "cache"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := cache.paths(digest.Digest("sha256:../../escape")); err == nil {
		t.Fatal("unsafe digest path succeeded")
	}
}
