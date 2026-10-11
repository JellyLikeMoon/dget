package archive

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/JellyLikeMoon/dget/internal/progress"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
)

type archiveFile interface {
	io.Writer
	Sync() error
	Close() error
}

type archiveWriteCloser interface {
	io.Writer
	Close() error
}

type archiveTarWriter interface {
	io.Writer
	WriteHeader(*tar.Header) error
	Close() error
}

type archiveOperations struct {
	create  func(string) (archiveFile, error)
	newGzip func(io.Writer) (archiveWriteCloser, error)
	newTar  func(io.Writer) archiveTarWriter
	rename  func(string, string) error
	remove  func(string) error
}

func defaultArchiveOperations() archiveOperations {
	return archiveOperations{
		create: func(path string) (archiveFile, error) {
			return os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		},
		newGzip: func(writer io.Writer) (archiveWriteCloser, error) {
			return gzip.NewWriterLevel(writer, gzip.NoCompression)
		},
		newTar: func(writer io.Writer) archiveTarWriter {
			return tar.NewWriter(writer)
		},
		rename: os.Rename,
		remove: os.Remove,
	}
}

func Write(
	ctx context.Context,
	destination string,
	image Image,
	observer progress.Sink,
) (Result, error) {
	return writeArchive(ctx, destination, image, observer, defaultArchiveOperations())
}

func writeArchive(
	ctx context.Context,
	destination string,
	image Image,
	observer progress.Sink,
	operations archiveOperations,
) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, context.Cause(ctx)
	}
	if destination == "" {
		return Result{}, fmt.Errorf("archive destination is empty")
	}
	if observer == nil {
		observer = progress.Discard()
	}
	destination = filepath.Clean(destination)
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return Result{}, fmt.Errorf("create archive output directory: %w", err)
	}
	_, destinationStatErr := os.Lstat(destination)
	destinationExists := destinationStatErr == nil
	if destinationStatErr != nil && !os.IsNotExist(destinationStatErr) {
		return Result{}, fmt.Errorf("inspect archive destination: %w", destinationStatErr)
	}

	transformDirectory, err := os.MkdirTemp(filepath.Dir(destination), ".dget-layers-")
	if err != nil {
		return Result{}, fmt.Errorf("create layer transform directory: %w", err)
	}
	prepared, cleanupCallbacks, err := prepareLayers(ctx, transformDirectory, image.Layers)
	if err != nil {
		_ = os.RemoveAll(transformDirectory)
		return Result{}, err
	}
	cleanupTransforms := func() error {
		var first error
		for _, cleanup := range cleanupCallbacks {
			if err := cleanup(); err != nil && first == nil {
				first = err
			}
		}
		if err := os.RemoveAll(transformDirectory); err != nil && first == nil {
			first = err
		}
		return first
	}

	if err := verifyDescriptorPath(image.ConfigPath, image.Config); err != nil {
		_ = cleanupTransforms()
		return Result{}, fmt.Errorf("verify image config: %w", err)
	}
	manifestRaw, err := buildManifest(image, prepared)
	if err != nil {
		_ = cleanupTransforms()
		return Result{}, err
	}

	partial := destination + ".part"
	file, err := operations.create(partial)
	if err != nil {
		_ = cleanupTransforms()
		return Result{}, fmt.Errorf("create archive partial: %w", err)
	}
	gzipWriter, err := operations.newGzip(file)
	if err != nil {
		_ = file.Close()
		_ = operations.remove(partial)
		_ = cleanupTransforms()
		return Result{}, fmt.Errorf("create outer gzip writer: %w", err)
	}
	tarWriter := operations.newTar(gzipWriter)

	observer.Observe(progress.Event{
		Phase:   progress.PhaseArchive,
		ID:      filepath.Base(destination),
		Message: "archive",
		At:      time.Now(),
	})
	writeErr := writeTarPath(
		ctx,
		tarWriter,
		image.Config.Digest.Encoded()+".json",
		image.ConfigPath,
		image.Config.Size,
	)
	if writeErr == nil {
		for _, layer := range prepared {
			if err := writeTarPath(ctx, tarWriter, layer.Name, layer.Path, layer.Size); err != nil {
				writeErr = err
				break
			}
		}
	}
	if writeErr == nil {
		writeErr = writeTarBytes(tarWriter, "manifest.json", manifestRaw)
	}

	firstErr := writeErr
	if err := tarWriter.Close(); err != nil && firstErr == nil {
		firstErr = fmt.Errorf("close archive tar writer: %w", err)
	}
	if err := gzipWriter.Close(); err != nil && firstErr == nil {
		firstErr = fmt.Errorf("close outer gzip writer: %w", err)
	}
	if err := file.Sync(); err != nil && firstErr == nil {
		firstErr = fmt.Errorf("sync archive partial: %w", err)
	}
	if err := file.Close(); err != nil && firstErr == nil {
		firstErr = fmt.Errorf("close archive partial: %w", err)
	}
	if err := cleanupTransforms(); err != nil && firstErr == nil {
		firstErr = fmt.Errorf("clean transformed layers: %w", err)
	}
	if firstErr != nil {
		if removeErr := operations.remove(partial); removeErr != nil && !os.IsNotExist(removeErr) {
			return Result{}, fmt.Errorf("%w; remove archive partial: %v", firstErr, removeErr)
		}
		return Result{}, firstErr
	}
	if destinationExists {
		backup := destination + ".old"
		if _, err := os.Lstat(backup); err == nil {
			_ = operations.remove(partial)
			return Result{}, fmt.Errorf("archive replacement backup already exists: %s", backup)
		} else if !os.IsNotExist(err) {
			_ = operations.remove(partial)
			return Result{}, fmt.Errorf("inspect archive replacement backup: %w", err)
		}
		if err := operations.rename(destination, backup); err != nil {
			_ = operations.remove(partial)
			return Result{}, fmt.Errorf("stage existing archive for replacement: %w", err)
		}
		if err := operations.rename(partial, destination); err != nil {
			_ = operations.remove(partial)
			if restoreErr := operations.rename(backup, destination); restoreErr != nil {
				return Result{}, fmt.Errorf(
					"commit archive: %w; restore previous archive: %v",
					err,
					restoreErr,
				)
			}
			return Result{}, fmt.Errorf("commit archive: %w", err)
		}
		if err := operations.remove(backup); err != nil && !os.IsNotExist(err) {
			return Result{}, fmt.Errorf("remove replaced archive backup: %w", err)
		}
	} else if err := operations.rename(partial, destination); err != nil {
		_ = operations.remove(partial)
		return Result{}, fmt.Errorf("commit archive: %w", err)
	}
	info, err := os.Stat(destination)
	if err != nil {
		return Result{}, fmt.Errorf("inspect completed archive: %w", err)
	}
	observer.Observe(progress.Event{
		Phase:     progress.PhaseArchive,
		ID:        filepath.Base(destination),
		Message:   "archive",
		Completed: info.Size(),
		Total:     info.Size(),
		At:        time.Now(),
		Done:      true,
	})
	return Result{Path: destination, Size: info.Size()}, nil
}

func prepareLayers(
	ctx context.Context,
	tempDirectory string,
	layers []Layer,
) ([]preparedLayer, []func() error, error) {
	prepared := make([]preparedLayer, 0, len(layers))
	cleanups := make([]func() error, 0, len(layers))
	for _, layer := range layers {
		item, cleanup, err := prepareLayer(ctx, tempDirectory, layer)
		cleanups = append(cleanups, cleanup)
		if err != nil {
			for _, createdCleanup := range cleanups {
				_ = createdCleanup()
			}
			return nil, nil, err
		}
		prepared = append(prepared, item)
	}
	return prepared, cleanups, nil
}

func verifyDescriptorPath(path string, descriptor v1.Descriptor) error {
	return verifyLayerSource(Layer{Descriptor: descriptor, Path: path})
}

func writeTarPath(
	ctx context.Context,
	writer archiveTarWriter,
	name, sourcePath string,
	size int64,
) error {
	if !safeArchiveName(name) {
		return fmt.Errorf("unsafe archive entry name %q", name)
	}
	if err := writeTarHeader(writer, name, size); err != nil {
		return err
	}
	source, err := os.Open(sourcePath)
	if err != nil {
		return fmt.Errorf("open archive entry %q: %w", name, err)
	}
	written, copyErr := io.Copy(writer, &contextReader{ctx: ctx, reader: source})
	closeErr := source.Close()
	if copyErr != nil {
		return fmt.Errorf("write archive entry %q: %w", name, copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close archive entry %q: %w", name, closeErr)
	}
	if written != size {
		return fmt.Errorf("archive entry %q size changed: expected %d, wrote %d", name, size, written)
	}
	return nil
}

func writeTarBytes(writer archiveTarWriter, name string, content []byte) error {
	if err := writeTarHeader(writer, name, int64(len(content))); err != nil {
		return err
	}
	if _, err := writer.Write(content); err != nil {
		return fmt.Errorf("write archive entry %q: %w", name, err)
	}
	return nil
}

func writeTarHeader(writer archiveTarWriter, name string, size int64) error {
	header := &tar.Header{
		Name:     name,
		Mode:     0o644,
		Size:     size,
		ModTime:  time.Unix(0, 0).UTC(),
		Typeflag: tar.TypeReg,
		Format:   tar.FormatUSTAR,
	}
	if err := writer.WriteHeader(header); err != nil {
		return fmt.Errorf("write archive header %q: %w", name, err)
	}
	return nil
}
