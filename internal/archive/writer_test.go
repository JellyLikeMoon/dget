package archive

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/JellyLikeMoon/dget/internal/progress"
	"github.com/JellyLikeMoon/dget/internal/reference"
	"github.com/opencontainers/go-digest"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
)

func TestWriteProducesDeterministicSafeDockerArchive(t *testing.T) {
	image, configRaw, layerRaw := archiveWriterFixture(t)
	destination := filepath.Join(t.TempDir(), "fixture-img.tar.gz")
	result, err := Write(context.Background(), destination, image, progress.Discard())
	if err != nil {
		t.Fatal(err)
	}
	if result.Path != destination || result.Size <= 0 {
		t.Fatalf("%#v", result)
	}
	if _, err := os.Stat(destination + ".part"); !os.IsNotExist(err) {
		t.Fatalf("archive partial remains: %v", err)
	}

	entries := readArchiveEntries(t, destination)
	configName := image.Config.Digest.Encoded() + ".json"
	layerName := image.Layers[0].Descriptor.Digest.Encoded() + ".tar.gz"
	for _, name := range []string{configName, layerName, "manifest.json"} {
		entry, ok := entries[name]
		if !ok {
			t.Fatalf("missing %q in %#v", name, entries)
		}
		if entry.mode != 0o644 || !entry.modTime.Equal(time.Unix(0, 0).UTC()) {
			t.Fatalf("%s mode=%o modtime=%s", name, entry.mode, entry.modTime)
		}
		if strings.ContainsAny(name, `\`) || strings.HasPrefix(name, "/") ||
			strings.Contains(name, "..") {
			t.Fatalf("unsafe entry name %q", name)
		}
	}
	if !bytes.Equal(entries[configName].content, configRaw) {
		t.Fatal("config bytes changed")
	}
	if got := digest.FromBytes(gunzipBytes(t, entries[layerName].content)); got != digest.FromBytes(layerRaw) {
		t.Fatalf("layer diff ID = %s", got)
	}

	var manifest []manifestEntry
	if err := json.Unmarshal(entries["manifest.json"].content, &manifest); err != nil {
		t.Fatal(err)
	}
	if len(manifest) != 1 || manifest[0].Config != configName ||
		len(manifest[0].Layers) != 1 || manifest[0].Layers[0] != layerName {
		t.Fatalf("manifest = %#v", manifest)
	}
}

func TestWriteFailureIsAtomicAndRemovesPartial(t *testing.T) {
	sentinel := errors.New("injected archive failure")
	tests := []struct {
		name   string
		mutate func(*archiveOperations)
	}{
		{
			name: "partial create",
			mutate: func(operations *archiveOperations) {
				operations.create = func(string) (archiveFile, error) {
					return nil, sentinel
				}
			},
		},
		{
			name: "gzip create",
			mutate: func(operations *archiveOperations) {
				operations.newGzip = func(io.Writer) (archiveWriteCloser, error) {
					return nil, sentinel
				}
			},
		},
		{
			name: "tar write",
			mutate: func(operations *archiveOperations) {
				original := operations.newTar
				operations.newTar = func(writer io.Writer) archiveTarWriter {
					return &failHeaderTarWriter{archiveTarWriter: original(writer), err: sentinel}
				}
			},
		},
		{
			name: "tar close",
			mutate: func(operations *archiveOperations) {
				original := operations.newTar
				operations.newTar = func(writer io.Writer) archiveTarWriter {
					return &failCloseTarWriter{archiveTarWriter: original(writer), err: sentinel}
				}
			},
		},
		{
			name: "gzip close",
			mutate: func(operations *archiveOperations) {
				original := operations.newGzip
				operations.newGzip = func(writer io.Writer) (archiveWriteCloser, error) {
					created, err := original(writer)
					if err != nil {
						return nil, err
					}
					return &failCloseWriter{archiveWriteCloser: created, err: sentinel}, nil
				}
			},
		},
		{
			name: "file close",
			mutate: func(operations *archiveOperations) {
				original := operations.create
				operations.create = func(path string) (archiveFile, error) {
					created, err := original(path)
					if err != nil {
						return nil, err
					}
					return &failCloseFile{archiveFile: created, err: sentinel}, nil
				}
			},
		},
		{
			name: "file sync",
			mutate: func(operations *archiveOperations) {
				original := operations.create
				operations.create = func(path string) (archiveFile, error) {
					created, err := original(path)
					if err != nil {
						return nil, err
					}
					return &failSyncFile{archiveFile: created, err: sentinel}, nil
				}
			},
		},
		{
			name: "rename",
			mutate: func(operations *archiveOperations) {
				operations.rename = func(string, string) error { return sentinel }
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			image, _, _ := archiveWriterFixture(t)
			destination := filepath.Join(t.TempDir(), "fixture-img.tar.gz")
			operations := defaultArchiveOperations()
			tt.mutate(&operations)
			_, err := writeArchive(
				context.Background(),
				destination,
				image,
				progress.Discard(),
				operations,
			)
			if !errors.Is(err, sentinel) {
				t.Fatalf("error = %v", err)
			}
			for _, path := range []string{destination, destination + ".part"} {
				if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
					t.Fatalf("%s exists after failure: %v", path, statErr)
				}
			}
		})
	}
}

func TestWriteRejectsStaleReplacementBackup(t *testing.T) {
	image, _, _ := archiveWriterFixture(t)
	directory := t.TempDir()
	destination := filepath.Join(directory, "fixture-img.tar.gz")
	if err := os.WriteFile(destination, []byte("current"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(destination+".old", []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := Write(context.Background(), destination, image, progress.Discard())
	if err == nil || !strings.Contains(err.Error(), "backup already exists") {
		t.Fatalf("error = %v", err)
	}
	if got := string(readFile(t, destination)); got != "current" {
		t.Fatalf("current archive changed to %q", got)
	}
	if _, statErr := os.Stat(destination + ".part"); !os.IsNotExist(statErr) {
		t.Fatalf("partial remains: %v", statErr)
	}
}

func TestWriteReportsReplacementStageAndRestoreFailures(t *testing.T) {
	tests := []struct {
		name      string
		failCalls map[int]error
		want      []string
	}{
		{
			name:      "stage",
			failCalls: map[int]error{1: errors.New("stage sentinel")},
			want:      []string{"stage existing archive", "stage sentinel"},
		},
		{
			name: "restore",
			failCalls: map[int]error{
				2: errors.New("commit sentinel"),
				3: errors.New("restore sentinel"),
			},
			want: []string{"commit sentinel", "restore sentinel"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			image, _, _ := archiveWriterFixture(t)
			destination := filepath.Join(t.TempDir(), "fixture-img.tar.gz")
			if err := os.WriteFile(destination, []byte("current"), 0o600); err != nil {
				t.Fatal(err)
			}
			operations := defaultArchiveOperations()
			originalRename := operations.rename
			call := 0
			operations.rename = func(oldPath, newPath string) error {
				call++
				if err := tt.failCalls[call]; err != nil {
					return err
				}
				return originalRename(oldPath, newPath)
			}

			_, err := writeArchive(
				context.Background(),
				destination,
				image,
				progress.Discard(),
				operations,
			)
			for _, wanted := range tt.want {
				if err == nil || !strings.Contains(err.Error(), wanted) {
					t.Fatalf("error %v does not contain %q", err, wanted)
				}
			}
			if _, statErr := os.Stat(destination + ".part"); !os.IsNotExist(statErr) {
				t.Fatalf("partial remains: %v", statErr)
			}
		})
	}
}

func TestWriteCanceledContextLeavesNoArchive(t *testing.T) {
	image, _, _ := archiveWriterFixture(t)
	destination := filepath.Join(t.TempDir(), "fixture-img.tar.gz")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Write(ctx, destination, image, progress.Discard())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v", err)
	}
	for _, path := range []string{destination, destination + ".part"} {
		if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
			t.Fatalf("%s exists after cancellation: %v", path, statErr)
		}
	}
}

func TestWriteRejectsInvalidLayerAndConfigBeforeCreatingPartial(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Image)
		want   string
	}{
		{
			name: "layer",
			mutate: func(image *Image) {
				image.Layers[0].Descriptor.Size++
			},
			want: "size mismatch",
		},
		{
			name: "config",
			mutate: func(image *Image) {
				image.Config.Size++
			},
			want: "verify image config",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			image, _, _ := archiveWriterFixture(t)
			tt.mutate(&image)
			destination := filepath.Join(t.TempDir(), "fixture-img.tar.gz")
			_, err := Write(context.Background(), destination, image, progress.Discard())
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
			for _, candidate := range []string{destination, destination + ".part"} {
				if _, statErr := os.Stat(candidate); !os.IsNotExist(statErr) {
					t.Fatalf("unexpected archive artifact %q: %v", candidate, statErr)
				}
			}
		})
	}
}

func TestWriteTarPathRejectsUnsafeMissingAndChangedEntries(t *testing.T) {
	t.Run("unsafe name", func(t *testing.T) {
		writer := tar.NewWriter(io.Discard)
		err := writeTarPath(context.Background(), writer, "../escape", "unused", 0)
		if err == nil || !strings.Contains(err.Error(), "unsafe archive entry") {
			t.Fatalf("error = %v", err)
		}
	})

	t.Run("missing source", func(t *testing.T) {
		var output bytes.Buffer
		writer := tar.NewWriter(&output)
		err := writeTarPath(
			context.Background(),
			writer,
			"missing.tar",
			filepath.Join(t.TempDir(), "missing"),
			1,
		)
		if err == nil || !strings.Contains(err.Error(), "open archive entry") {
			t.Fatalf("error = %v", err)
		}
	})

	t.Run("changed size", func(t *testing.T) {
		source := filepath.Join(t.TempDir(), "entry")
		if err := os.WriteFile(source, []byte("abc"), 0o600); err != nil {
			t.Fatal(err)
		}
		var output bytes.Buffer
		writer := tar.NewWriter(&output)
		err := writeTarPath(context.Background(), writer, "entry.tar", source, 4)
		if err == nil || !strings.Contains(err.Error(), "size changed") {
			t.Fatalf("error = %v", err)
		}
	})
}

func TestWriteAtomicallyReplacesExistingArchive(t *testing.T) {
	image, _, _ := archiveWriterFixture(t)
	destination := filepath.Join(t.TempDir(), "fixture-img.tar.gz")
	if err := os.WriteFile(destination, []byte("old archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Write(context.Background(), destination, image, progress.Discard()); err != nil {
		t.Fatal(err)
	}
	if string(readFile(t, destination)) == "old archive" {
		t.Fatal("existing archive was not replaced")
	}
	for _, path := range []string{destination + ".part", destination + ".old"} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("replacement intermediate remains: %s: %v", path, err)
		}
	}
}

func TestWriteReplacementFailureRestoresExistingArchive(t *testing.T) {
	image, _, _ := archiveWriterFixture(t)
	destination := filepath.Join(t.TempDir(), "fixture-img.tar.gz")
	const oldContent = "known-good-old-archive"
	if err := os.WriteFile(destination, []byte(oldContent), 0o600); err != nil {
		t.Fatal(err)
	}
	sentinel := errors.New("replace failed")
	operations := defaultArchiveOperations()
	originalRename := operations.rename
	var renames int
	operations.rename = func(oldPath, newPath string) error {
		renames++
		if renames == 2 {
			return sentinel
		}
		return originalRename(oldPath, newPath)
	}
	_, err := writeArchive(
		context.Background(),
		destination,
		image,
		progress.Discard(),
		operations,
	)
	if !errors.Is(err, sentinel) {
		t.Fatalf("error = %v", err)
	}
	if got := string(readFile(t, destination)); got != oldContent {
		t.Fatalf("restored content = %q", got)
	}
	for _, path := range []string{destination + ".part", destination + ".old"} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("replacement intermediate remains: %s: %v", path, err)
		}
	}
}

type archiveEntry struct {
	content []byte
	mode    int64
	modTime time.Time
}

func readArchiveEntries(t *testing.T, path string) map[string]archiveEntry {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	gzipReader, err := gzip.NewReader(file)
	if err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	tarReader := tar.NewReader(gzipReader)
	entries := make(map[string]archiveEntry)
	for {
		header, err := tarReader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(tarReader)
		if err != nil {
			t.Fatal(err)
		}
		entries[header.Name] = archiveEntry{
			content: content,
			mode:    header.Mode,
			modTime: header.ModTime,
		}
	}
	if err := gzipReader.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return entries
}

func archiveWriterFixture(t *testing.T) (Image, []byte, []byte) {
	t.Helper()
	imageReference, err := reference.ParseImage("ghcr.io/acme/app:v1", "registry-1.docker.io")
	if err != nil {
		t.Fatal(err)
	}
	configRaw := []byte(`{"architecture":"amd64","os":"linux","rootfs":{"type":"layers"}}`)
	configPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(configPath, configRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	layerRaw := archiveLayerTar(t, 64<<10)
	layerCompressed := gzipBytes(t, layerRaw)
	layerPath := filepath.Join(t.TempDir(), "layer.gz")
	if err := os.WriteFile(layerPath, layerCompressed, 0o600); err != nil {
		t.Fatal(err)
	}
	return Image{
		Reference: imageReference,
		Platform:  reference.Platform{OS: "linux", Architecture: "amd64"},
		Config: v1.Descriptor{
			MediaType: v1.MediaTypeImageConfig,
			Digest:    digest.FromBytes(configRaw),
			Size:      int64(len(configRaw)),
		},
		ConfigPath: configPath,
		Layers: []Layer{
			{
				Descriptor: v1.Descriptor{
					MediaType: v1.MediaTypeImageLayerGzip,
					Digest:    digest.FromBytes(layerCompressed),
					Size:      int64(len(layerCompressed)),
				},
				Path: layerPath,
			},
		},
	}, configRaw, layerRaw
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return content
}

type failHeaderTarWriter struct {
	archiveTarWriter
	err error
}

func (w *failHeaderTarWriter) WriteHeader(*tar.Header) error {
	return w.err
}

type failCloseWriter struct {
	archiveWriteCloser
	err error
}

func (w *failCloseWriter) Close() error {
	_ = w.archiveWriteCloser.Close()
	return w.err
}

type failCloseTarWriter struct {
	archiveTarWriter
	err error
}

func (w *failCloseTarWriter) Close() error {
	_ = w.archiveTarWriter.Close()
	return w.err
}

type failSyncFile struct {
	archiveFile
	err error
}

func (f *failSyncFile) Sync() error {
	return f.err
}

type failCloseFile struct {
	archiveFile
	err error
}

func (f *failCloseFile) Close() error {
	_ = f.archiveFile.Close()
	return f.err
}
