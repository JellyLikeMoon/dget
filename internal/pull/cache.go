package pull

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/opencontainers/go-digest"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
)

type blobCache struct {
	root string
}

func newBlobCache(root string) (*blobCache, error) {
	if root == "" {
		return nil, fmt.Errorf("cache directory is empty")
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve cache directory: %w", err)
	}
	if err := os.MkdirAll(absolute, 0o700); err != nil {
		return nil, fmt.Errorf("create cache directory: %w", err)
	}
	if err := os.Chmod(absolute, 0o700); err != nil {
		return nil, fmt.Errorf("secure cache directory permissions: %w", err)
	}
	return &blobCache{root: filepath.Clean(absolute)}, nil
}

func (c *blobCache) paths(value digest.Digest) (complete, partial string, err error) {
	if err := value.Validate(); err != nil {
		return "", "", fmt.Errorf("invalid blob digest %q: %w", value, err)
	}
	if !value.Algorithm().Available() {
		return "", "", fmt.Errorf("blob digest algorithm %q is unavailable", value.Algorithm())
	}
	directory := filepath.Join(c.root, value.Algorithm().String())
	complete = filepath.Join(directory, value.Encoded())
	partial = complete + ".part"
	for _, path := range []string{directory, complete, partial} {
		if err := pathWithinRoot(c.root, path); err != nil {
			return "", "", err
		}
	}
	return complete, partial, nil
}

func (c *blobCache) openVerified(descriptor v1.Descriptor) (string, bool, error) {
	complete, _, err := c.paths(descriptor.Digest)
	if err != nil {
		return "", false, err
	}
	info, err := os.Stat(complete)
	if os.IsNotExist(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("inspect cached blob %s: %w", descriptor.Digest, err)
	}
	if !info.Mode().IsRegular() || info.Size() != descriptor.Size {
		if err := os.Remove(complete); err != nil && !os.IsNotExist(err) {
			return "", false, fmt.Errorf("remove invalid cached blob %s: %w", descriptor.Digest, err)
		}
		return "", false, nil
	}

	file, err := os.Open(complete)
	if err != nil {
		return "", false, fmt.Errorf("open cached blob %s: %w", descriptor.Digest, err)
	}
	digester := descriptor.Digest.Algorithm().Digester()
	_, copyErr := io.Copy(digester.Hash(), file)
	closeErr := file.Close()
	if copyErr != nil {
		return "", false, fmt.Errorf("hash cached blob %s: %w", descriptor.Digest, copyErr)
	}
	if closeErr != nil {
		return "", false, fmt.Errorf("close cached blob %s: %w", descriptor.Digest, closeErr)
	}
	if digester.Digest() != descriptor.Digest {
		if err := os.Remove(complete); err != nil && !os.IsNotExist(err) {
			return "", false, fmt.Errorf("remove corrupt cached blob %s: %w", descriptor.Digest, err)
		}
		return "", false, nil
	}
	if err := os.Chmod(complete, 0o600); err != nil {
		return "", false, fmt.Errorf("secure cached blob %s permissions: %w", descriptor.Digest, err)
	}
	return complete, true, nil
}

func pathWithinRoot(root, path string) error {
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return fmt.Errorf("resolve cache path %q: %w", path, err)
	}
	if relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) ||
		filepath.IsAbs(relative) {
		return fmt.Errorf("cache path %q escapes root %q", path, root)
	}
	return nil
}
