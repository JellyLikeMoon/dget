package archive

import (
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/klauspost/compress/zstd"
	"github.com/opencontainers/go-digest"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
)

const (
	dockerLayerGzip         = "application/vnd.docker.image.rootfs.diff.tar.gzip"
	dockerForeignLayerGzip  = "application/vnd.docker.image.rootfs.foreign.diff.tar.gzip"
	ociNonDistributableRaw  = "application/vnd.oci.image.layer.nondistributable.v1.tar"
	ociNonDistributableGzip = "application/vnd.oci.image.layer.nondistributable.v1.tar+gzip"
	ociNonDistributableZstd = "application/vnd.oci.image.layer.nondistributable.v1.tar+zstd"
)

type preparedLayer struct {
	Name string
	Path string
	Size int64
}

func prepareLayer(
	ctx context.Context,
	tempDirectory string,
	layer Layer,
) (preparedLayer, func() error, error) {
	if err := verifyLayerSource(layer); err != nil {
		return preparedLayer{}, noCleanup, err
	}
	switch layer.Descriptor.MediaType {
	case v1.MediaTypeImageLayerGzip, dockerLayerGzip, dockerForeignLayerGzip,
		ociNonDistributableGzip:
		return preparedLayer{
			Name: layer.Descriptor.Digest.Encoded() + ".tar.gz",
			Path: layer.Path,
			Size: layer.Descriptor.Size,
		}, noCleanup, nil

	case v1.MediaTypeImageLayer, ociNonDistributableRaw:
		return preparedLayer{
			Name: layer.Descriptor.Digest.Encoded() + ".tar",
			Path: layer.Path,
			Size: layer.Descriptor.Size,
		}, noCleanup, nil

	case v1.MediaTypeImageLayerZstd, ociNonDistributableZstd:
		return transcodeZstdLayer(ctx, tempDirectory, layer)

	default:
		return preparedLayer{}, noCleanup, fmt.Errorf(
			"unsupported layer media type %q",
			layer.Descriptor.MediaType,
		)
	}
}

func verifyLayerSource(layer Layer) error {
	if err := layer.Descriptor.Digest.Validate(); err != nil {
		return fmt.Errorf("invalid layer digest: %w", err)
	}
	file, err := os.Open(layer.Path)
	if err != nil {
		return fmt.Errorf("open layer %s: %w", layer.Descriptor.Digest, err)
	}
	digester := layer.Descriptor.Digest.Algorithm().Digester()
	size, copyErr := io.Copy(digester.Hash(), file)
	closeErr := file.Close()
	if copyErr != nil {
		return fmt.Errorf("verify layer %s: %w", layer.Descriptor.Digest, copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close layer %s after verification: %w", layer.Descriptor.Digest, closeErr)
	}
	if size != layer.Descriptor.Size {
		return fmt.Errorf(
			"layer %s size mismatch: expected %d, got %d",
			layer.Descriptor.Digest,
			layer.Descriptor.Size,
			size,
		)
	}
	if got := digester.Digest(); got != layer.Descriptor.Digest {
		return fmt.Errorf(
			"layer digest mismatch: expected %s, got %s",
			layer.Descriptor.Digest,
			got,
		)
	}
	return nil
}

func transcodeZstdLayer(
	ctx context.Context,
	tempDirectory string,
	layer Layer,
) (preparedLayer, func() error, error) {
	if err := os.MkdirAll(tempDirectory, 0o700); err != nil {
		return preparedLayer{}, noCleanup, fmt.Errorf("create layer transform directory: %w", err)
	}
	base := filepath.Join(tempDirectory, layer.Descriptor.Digest.Encoded()+".tar.gz")
	partial := base + ".part"
	cleanup := func() error {
		var first error
		for _, candidate := range []string{partial, base} {
			if err := os.Remove(candidate); err != nil && !os.IsNotExist(err) && first == nil {
				first = err
			}
		}
		return first
	}

	source, err := os.Open(layer.Path)
	if err != nil {
		return preparedLayer{}, cleanup, fmt.Errorf("open zstd layer %s: %w", layer.Descriptor.Digest, err)
	}
	decoder, err := zstd.NewReader(source)
	if err != nil {
		_ = source.Close()
		return preparedLayer{}, cleanup, fmt.Errorf("open zstd decoder for %s: %w", layer.Descriptor.Digest, err)
	}
	destination, err := os.OpenFile(partial, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		decoder.Close()
		_ = source.Close()
		return preparedLayer{}, cleanup, fmt.Errorf("create transformed layer %s: %w", layer.Descriptor.Digest, err)
	}

	transformedDigester := digest.Canonical.Digester()
	gzipWriter, err := gzip.NewWriterLevel(
		io.MultiWriter(destination, transformedDigester.Hash()),
		gzip.BestSpeed,
	)
	if err != nil {
		_ = destination.Close()
		decoder.Close()
		_ = source.Close()
		_ = cleanup()
		return preparedLayer{}, cleanup, fmt.Errorf("create gzip encoder for %s: %w", layer.Descriptor.Digest, err)
	}
	_, copyErr := io.Copy(gzipWriter, &contextReader{ctx: ctx, reader: decoder})
	gzipCloseErr := gzipWriter.Close()
	decoder.Close()
	sourceCloseErr := source.Close()
	syncErr := destination.Sync()
	destinationCloseErr := destination.Close()
	if copyErr != nil || gzipCloseErr != nil || sourceCloseErr != nil ||
		syncErr != nil || destinationCloseErr != nil {
		_ = cleanup()
		return preparedLayer{}, cleanup, firstLayerError(
			copyErr,
			gzipCloseErr,
			sourceCloseErr,
			syncErr,
			destinationCloseErr,
		)
	}

	name := transformedDigester.Digest().Encoded() + ".tar.gz"
	final := filepath.Join(tempDirectory, name)
	if err := os.Rename(partial, final); err != nil {
		_ = cleanup()
		return preparedLayer{}, cleanup, fmt.Errorf("commit transformed layer %s: %w", layer.Descriptor.Digest, err)
	}
	base = final
	info, err := os.Stat(final)
	if err != nil {
		_ = cleanup()
		return preparedLayer{}, cleanup, fmt.Errorf("inspect transformed layer %s: %w", layer.Descriptor.Digest, err)
	}
	return preparedLayer{Name: name, Path: final, Size: info.Size()}, cleanup, nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *contextReader) Read(destination []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, context.Cause(r.ctx)
	}
	return r.reader.Read(destination)
}

func noCleanup() error {
	return nil
}

func firstLayerError(errors ...error) error {
	for _, err := range errors {
		if err != nil {
			return fmt.Errorf("transform zstd layer: %w", err)
		}
	}
	return nil
}
