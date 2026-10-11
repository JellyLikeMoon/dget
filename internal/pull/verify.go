package pull

import (
	"compress/gzip"
	"fmt"
	"io"
	"os"

	"github.com/klauspost/compress/zstd"
	"github.com/opencontainers/go-digest"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
)

const (
	dockerLayerGzipMediaType        = "application/vnd.docker.image.rootfs.diff.tar.gzip"
	dockerForeignLayerGzipMediaType = "application/vnd.docker.image.rootfs.foreign.diff.tar.gzip"
	ociNonDistributableLayer        = "application/vnd.oci.image.layer.nondistributable.v1.tar"
	ociNonDistributableLayerGzip    = "application/vnd.oci.image.layer.nondistributable.v1.tar+gzip"
	ociNonDistributableLayerZstd    = "application/vnd.oci.image.layer.nondistributable.v1.tar+zstd"
)

func verifyDiffID(path, mediaType string, want digest.Digest) error {
	if err := want.Validate(); err != nil {
		return fmt.Errorf("invalid expected diff ID %q: %w", want, err)
	}
	if !want.Algorithm().Available() {
		return fmt.Errorf("diff ID algorithm %q is unavailable", want.Algorithm())
	}

	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open layer for diff ID %s: %w", want, err)
	}
	var (
		reader       io.Reader = file
		closeDecoder func() error
	)
	switch mediaType {
	case v1.MediaTypeImageLayer, ociNonDistributableLayer:
		closeDecoder = func() error { return nil }

	case v1.MediaTypeImageLayerGzip,
		dockerLayerGzipMediaType,
		dockerForeignLayerGzipMediaType,
		ociNonDistributableLayerGzip:
		gzipReader, gzipErr := gzip.NewReader(file)
		if gzipErr != nil {
			_ = file.Close()
			return fmt.Errorf("open gzip layer for diff ID %s: %w", want, gzipErr)
		}
		reader = gzipReader
		closeDecoder = gzipReader.Close

	case v1.MediaTypeImageLayerZstd, ociNonDistributableLayerZstd:
		zstdReader, zstdErr := zstd.NewReader(file)
		if zstdErr != nil {
			_ = file.Close()
			return fmt.Errorf("open zstd layer for diff ID %s: %w", want, zstdErr)
		}
		reader = zstdReader
		closeDecoder = func() error {
			zstdReader.Close()
			return nil
		}

	default:
		_ = file.Close()
		return fmt.Errorf("unsupported layer media type %q for diff ID %s", mediaType, want)
	}

	digester := want.Algorithm().Digester()
	_, copyErr := io.Copy(digester.Hash(), reader)
	decoderCloseErr := closeDecoder()
	fileCloseErr := file.Close()
	if copyErr != nil {
		return fmt.Errorf("read layer for diff ID %s: %w", want, copyErr)
	}
	if decoderCloseErr != nil {
		return fmt.Errorf("close layer decoder for diff ID %s: %w", want, decoderCloseErr)
	}
	if fileCloseErr != nil {
		return fmt.Errorf("close layer for diff ID %s: %w", want, fileCloseErr)
	}
	if got := digester.Digest(); got != want {
		return fmt.Errorf("layer diff ID mismatch: expected %s, got %s", want, got)
	}
	return nil
}
