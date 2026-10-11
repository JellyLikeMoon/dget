package pull

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/JellyLikeMoon/dget/internal/progress"
	"github.com/JellyLikeMoon/dget/internal/reference"
	"github.com/JellyLikeMoon/dget/internal/registry"
	"github.com/opencontainers/go-digest"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
)

type blobRegistry interface {
	OpenBlob(context.Context, reference.Image, v1.Descriptor, int64) (registry.BlobResponse, error)
}

type downloadResult struct {
	Path            string
	Cached          bool
	Resumed         bool
	DownloadedBytes int64
}

type blobDownloader struct {
	registry blobRegistry
	cache    *blobCache
	sleep    retrySleep
	jitter   func(time.Duration) time.Duration
	now      func() time.Time
	observer progress.Sink
}

func newBlobDownloader(source blobRegistry, cacheDirectory string) (*blobDownloader, error) {
	if source == nil {
		return nil, fmt.Errorf("blob registry is nil")
	}
	cache, err := newBlobCache(cacheDirectory)
	if err != nil {
		return nil, err
	}
	return &blobDownloader{
		registry: source,
		cache:    cache,
		sleep:    sleepContext,
		jitter:   defaultJitter,
		now:      time.Now,
		observer: progress.Discard(),
	}, nil
}

func (d *blobDownloader) download(
	ctx context.Context,
	image reference.Image,
	descriptor v1.Descriptor,
) (downloadResult, error) {
	if descriptor.Size < 0 {
		return downloadResult{}, fmt.Errorf("blob %s has negative size %d", descriptor.Digest, descriptor.Size)
	}
	path, cached, err := d.cache.openVerified(descriptor)
	if err != nil {
		return downloadResult{}, err
	}
	if cached {
		d.emitProgress(descriptor, descriptor.Size, true, false, 0, nil, true)
		return downloadResult{Path: path, Cached: true}, nil
	}

	var totalDownloaded int64
	result, err := retryOperation(
		ctx,
		func(attempt int) (downloadResult, retryDecision, error) {
			attemptResult, decision, attemptErr := d.downloadAttempt(ctx, image, descriptor, attempt)
			totalDownloaded += attemptResult.DownloadedBytes
			return attemptResult, decision, attemptErr
		},
		d.sleep,
		d.jitter,
		d.now,
	)
	if err != nil {
		d.emitProgress(descriptor, 0, false, false, 0, err, true)
		return downloadResult{}, err
	}
	result.DownloadedBytes = totalDownloaded
	d.emitProgress(descriptor, descriptor.Size, false, result.Resumed, 0, nil, true)
	return result, nil
}

func (d *blobDownloader) downloadAttempt(
	ctx context.Context,
	image reference.Image,
	descriptor v1.Descriptor,
	attempt int,
) (
	result downloadResult,
	decision retryDecision,
	err error,
) {
	complete, partial, err := d.cache.paths(descriptor.Digest)
	if err != nil {
		return result, decision, err
	}
	if err := os.MkdirAll(filepath.Dir(partial), 0o700); err != nil {
		return result, decision, fmt.Errorf("create blob cache directory: %w", err)
	}
	if err := os.Chmod(filepath.Dir(partial), 0o700); err != nil {
		return result, decision, fmt.Errorf("secure blob cache directory: %w", err)
	}

	file, err := os.OpenFile(partial, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return result, decision, fmt.Errorf("open partial blob %s: %w", descriptor.Digest, err)
	}
	defer func() {
		if file == nil {
			return
		}
		if closeErr := file.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close partial blob %s: %w", descriptor.Digest, closeErr)
		}
	}()
	if err := os.Chmod(partial, 0o600); err != nil {
		return result, decision, fmt.Errorf("secure partial blob %s: %w", descriptor.Digest, err)
	}

	info, err := file.Stat()
	if err != nil {
		return result, decision, fmt.Errorf("inspect partial blob %s: %w", descriptor.Digest, err)
	}
	offset := info.Size()
	if offset > descriptor.Size {
		if err := file.Truncate(0); err != nil {
			return result, decision, fmt.Errorf("truncate oversized partial blob %s: %w", descriptor.Digest, err)
		}
		offset = 0
	}
	d.emitProgress(descriptor, offset, false, offset > 0, attempt+1, nil, false)

	digester := descriptor.Digest.Algorithm().Digester()
	if offset > 0 {
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return result, decision, fmt.Errorf("seek partial blob %s: %w", descriptor.Digest, err)
		}
		if _, err := io.CopyN(digester.Hash(), file, offset); err != nil {
			return result, decision, fmt.Errorf("hash partial blob %s: %w", descriptor.Digest, err)
		}
	}
	if offset == descriptor.Size {
		committed, finalDecision, finalErr := finalizePartial(
			file,
			&file,
			partial,
			complete,
			descriptor,
			digester,
		)
		committed.Resumed = offset > 0
		return committed, finalDecision, finalErr
	}
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return result, decision, fmt.Errorf("seek partial blob %s for append: %w", descriptor.Digest, err)
	}

	response, err := d.registry.OpenBlob(ctx, image, descriptor, offset)
	if err != nil {
		var registryError *registry.RegistryError
		if errors.As(err, &registryError) {
			decision = retryDecision{
				Retry:      registryError.Retryable,
				RetryAfter: registryError.RetryAfter,
			}
		} else if ctx.Err() == nil {
			decision.Retry = true
		}
		return result, decision, fmt.Errorf("open blob %s: %w", descriptor.Digest, err)
	}
	body := response.Body
	defer func() {
		if body == nil {
			return
		}
		if closeErr := body.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close blob response %s: %w", descriptor.Digest, closeErr)
			decision.Retry = true
		}
	}()

	switch response.StatusCode {
	case 200:
		if offset > 0 {
			if err := file.Truncate(0); err != nil {
				return result, decision, fmt.Errorf("restart partial blob %s: %w", descriptor.Digest, err)
			}
			if _, err := file.Seek(0, io.SeekStart); err != nil {
				return result, decision, fmt.Errorf("seek restarted blob %s: %w", descriptor.Digest, err)
			}
			offset = 0
			digester = descriptor.Digest.Algorithm().Digester()
			d.emitProgress(descriptor, 0, false, false, attempt+1, nil, false)
		}

	case 206:
		if err := validateContentRange(response.ContentRange, offset, descriptor.Size, response.Length); err != nil {
			return result, decision, fmt.Errorf("blob %s Content-Range: %w", descriptor.Digest, err)
		}
		result.Resumed = offset > 0

	default:
		return result, decision, fmt.Errorf(
			"blob %s returned unexpected HTTP status %d",
			descriptor.Digest,
			response.StatusCode,
		)
	}

	completed := offset
	writer := &observedWriter{
		writer: io.MultiWriter(file, digester.Hash()),
		onWrite: func(delta int64) {
			completed += delta
			d.emitProgress(
				descriptor,
				completed,
				false,
				result.Resumed,
				attempt+1,
				nil,
				false,
			)
		},
	}
	written, copyErr := io.Copy(writer, body)
	result.DownloadedBytes = written
	bodyCloseErr := body.Close()
	body = nil
	if copyErr != nil {
		if ctx.Err() != nil {
			return result, decision, context.Cause(ctx)
		}
		decision.Retry = true
		return result, decision, fmt.Errorf("download blob %s: %w", descriptor.Digest, copyErr)
	}
	if bodyCloseErr != nil {
		decision.Retry = true
		return result, decision, fmt.Errorf("close blob response %s: %w", descriptor.Digest, bodyCloseErr)
	}

	currentSize := offset + written
	if currentSize != descriptor.Size {
		closeErr := file.Close()
		file = nil
		removeErr := os.Remove(partial)
		if closeErr != nil {
			return result, decision, fmt.Errorf("close invalid partial blob %s: %w", descriptor.Digest, closeErr)
		}
		if removeErr != nil && !os.IsNotExist(removeErr) {
			return result, decision, fmt.Errorf("remove wrong-size partial blob %s: %w", descriptor.Digest, removeErr)
		}
		return result, decision, fmt.Errorf(
			"blob %s size mismatch: expected %d, got %d",
			descriptor.Digest,
			descriptor.Size,
			currentSize,
		)
	}
	committed, finalDecision, finalErr := finalizePartial(
		file,
		&file,
		partial,
		complete,
		descriptor,
		digester,
	)
	committed.Resumed = result.Resumed
	committed.DownloadedBytes = result.DownloadedBytes
	return committed, finalDecision, finalErr
}

func finalizePartial(
	file *os.File,
	fileSlot **os.File,
	partial, complete string,
	descriptor v1.Descriptor,
	digester digest.Digester,
) (downloadResult, retryDecision, error) {
	if got := digester.Digest(); got != descriptor.Digest {
		closeErr := file.Close()
		*fileSlot = nil
		removeErr := os.Remove(partial)
		if closeErr != nil {
			return downloadResult{}, retryDecision{}, fmt.Errorf(
				"close corrupt partial blob %s: %w",
				descriptor.Digest,
				closeErr,
			)
		}
		if removeErr != nil && !os.IsNotExist(removeErr) {
			return downloadResult{}, retryDecision{}, fmt.Errorf(
				"remove corrupt partial blob %s: %w",
				descriptor.Digest,
				removeErr,
			)
		}
		return downloadResult{}, retryDecision{}, fmt.Errorf(
			"blob digest mismatch: expected %s, got %s",
			descriptor.Digest,
			got,
		)
	}
	if err := file.Sync(); err != nil {
		return downloadResult{}, retryDecision{}, fmt.Errorf("sync blob %s: %w", descriptor.Digest, err)
	}
	if err := file.Close(); err != nil {
		*fileSlot = nil
		return downloadResult{}, retryDecision{}, fmt.Errorf("close blob %s: %w", descriptor.Digest, err)
	}
	*fileSlot = nil
	if err := os.Rename(partial, complete); err != nil {
		return downloadResult{}, retryDecision{}, fmt.Errorf("commit blob %s: %w", descriptor.Digest, err)
	}
	if err := os.Chmod(complete, 0o600); err != nil {
		return downloadResult{}, retryDecision{}, fmt.Errorf(
			"secure completed blob %s permissions: %w",
			descriptor.Digest,
			err,
		)
	}
	return downloadResult{Path: complete}, retryDecision{}, nil
}

func validateContentRange(value string, offset, total, length int64) error {
	if !strings.HasPrefix(value, "bytes ") {
		return fmt.Errorf("expected bytes range, got %q", value)
	}
	rangeAndTotal := strings.TrimPrefix(value, "bytes ")
	rangeValue, totalValue, found := strings.Cut(rangeAndTotal, "/")
	if !found {
		return fmt.Errorf("invalid value %q", value)
	}
	startValue, endValue, found := strings.Cut(rangeValue, "-")
	if !found {
		return fmt.Errorf("invalid value %q", value)
	}
	start, startErr := strconv.ParseInt(startValue, 10, 64)
	end, endErr := strconv.ParseInt(endValue, 10, 64)
	responseTotal, totalErr := strconv.ParseInt(totalValue, 10, 64)
	if startErr != nil || endErr != nil || totalErr != nil ||
		start != offset || end < start || responseTotal != total || end >= responseTotal {
		return fmt.Errorf(
			"value %q does not match requested offset %d and total %d",
			value,
			offset,
			total,
		)
	}
	if length >= 0 && end-start+1 != length {
		return fmt.Errorf("value %q does not match Content-Length %d", value, length)
	}
	return nil
}

func defaultJitter(delay time.Duration) time.Duration {
	factor := 0.8 + rand.Float64()*0.4
	return time.Duration(float64(delay) * factor)
}

type observedWriter struct {
	writer  io.Writer
	onWrite func(int64)
}

func (w *observedWriter) Write(content []byte) (int, error) {
	written, err := w.writer.Write(content)
	if written > 0 {
		w.onWrite(int64(written))
	}
	return written, err
}

func (d *blobDownloader) emitProgress(
	descriptor v1.Descriptor,
	completed int64,
	cached, resumed bool,
	attempt int,
	eventErr error,
	done bool,
) {
	message := descriptorKind(descriptor) +
		" cache_hit=" + strconv.FormatBool(cached) +
		" resumed=" + strconv.FormatBool(resumed)
	if attempt > 0 {
		message += " attempt=" + strconv.Itoa(attempt)
	}
	d.observer.Observe(progress.Event{
		Phase:     progress.PhaseDownload,
		ID:        descriptor.Digest.String(),
		Message:   message,
		Completed: completed,
		Total:     descriptor.Size,
		At:        d.now(),
		Err:       eventErr,
		Done:      done,
	})
}

func descriptorKind(descriptor v1.Descriptor) string {
	if strings.Contains(strings.ToLower(descriptor.MediaType), "config") {
		return "config"
	}
	return "layer"
}
