package pull

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	archivepkg "github.com/JellyLikeMoon/dget/internal/archive"
	"github.com/JellyLikeMoon/dget/internal/progress"
	"github.com/JellyLikeMoon/dget/internal/registry"
	"github.com/opencontainers/go-digest"
)

const maxImageConfigBytes = 16 << 20

type Puller struct {
	downloader *blobDownloader
	options    Options
	now        func() time.Time
}

type imageConfig struct {
	RootFS struct {
		DiffIDs []digest.Digest `json:"diff_ids"`
	} `json:"rootfs"`
}

type layerJobResult struct {
	index    int
	download downloadResult
	err      error
}

func New(source Registry, options Options) (*Puller, error) {
	if source == nil {
		return nil, fmt.Errorf("registry is nil")
	}
	if options.Concurrency <= 0 {
		return nil, fmt.Errorf("concurrency must be a positive integer")
	}
	if options.CacheDir == "" {
		return nil, fmt.Errorf("cache directory is empty")
	}
	if options.OutputDir == "" {
		return nil, fmt.Errorf("output directory is empty")
	}
	if err := os.MkdirAll(options.OutputDir, 0o755); err != nil {
		return nil, fmt.Errorf("create output directory: %w", err)
	}
	if options.Observer == nil {
		options.Observer = progress.Discard()
	}
	if options.Logger == nil {
		options.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	downloader, err := newBlobDownloader(source, options.CacheDir)
	if err != nil {
		return nil, err
	}
	downloader.observer = options.Observer
	return &Puller{
		downloader: downloader,
		options:    options,
		now:        time.Now,
	}, nil
}

func (p *Puller) Pull(ctx context.Context, image registry.ResolvedImage) (Result, error) {
	started := p.now()
	imageSize := image.Config.Size
	for _, layer := range image.Layers {
		imageSize += layer.Size
	}
	for index, layer := range image.Layers {
		p.options.Observer.Observe(progress.Event{
			Phase:      progress.PhaseDownload,
			ID:         layer.Digest.String(),
			Message:    "layer waiting",
			Total:      layer.Size,
			At:         started,
			Repository: image.Reference.ArchiveTag(),
			OutputPath: p.options.OutputDir,
			ImageSize:  imageSize,
			LayerIndex: index + 1,
		})
	}
	p.options.Observer.Observe(progress.Event{
		Phase:      progress.PhaseDownload,
		ID:         image.Config.Digest.String(),
		Message:    "downloading image config",
		Total:      image.Config.Size,
		At:         started,
		Repository: image.Reference.ArchiveTag(),
		OutputPath: p.options.OutputDir,
		ImageSize:  imageSize,
	})
	configDownload, err := p.downloader.download(ctx, image.Reference, image.Config)
	if err != nil {
		return Result{}, fmt.Errorf("download image config %s: %w", image.Config.Digest, err)
	}
	config, err := readImageConfig(configDownload.Path, image.Config.Size)
	if err != nil {
		return Result{}, err
	}
	if len(config.RootFS.DiffIDs) != len(image.Layers) {
		return Result{}, fmt.Errorf(
			"image config contains %d diff IDs for %d layers",
			len(config.RootFS.DiffIDs),
			len(image.Layers),
		)
	}

	workContext, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	workerCount := p.options.Concurrency
	if workerCount > len(image.Layers) {
		workerCount = len(image.Layers)
	}
	layers := make([]pulledLayer, len(image.Layers))
	jobs := make(chan int)
	results := make(chan layerJobResult, workerCount)
	var (
		workers    sync.WaitGroup
		firstError sync.Once
	)
	workers.Add(workerCount)
	for worker := 0; worker < workerCount; worker++ {
		go func() {
			defer workers.Done()
			for {
				select {
				case <-workContext.Done():
					return
				case index, ok := <-jobs:
					if !ok {
						return
					}
					descriptor := image.Layers[index]
					layerStarted := p.now()
					download, downloadErr := p.downloader.download(
						workContext,
						image.Reference,
						descriptor,
					)
					if downloadErr == nil {
						downloadErr = verifyDiffID(
							download.Path,
							descriptor.MediaType,
							config.RootFS.DiffIDs[index],
						)
					}
					if downloadErr != nil {
						operationError := fmt.Errorf(
							"download layer %s: %w",
							descriptor.Digest,
							downloadErr,
						)
						firstError.Do(func() {
							cancel(operationError)
						})
						results <- layerJobResult{index: index, err: operationError}
						return
					}
					p.options.Logger.Debug(
						"layer complete",
						"layer_digest", descriptor.Digest.String(),
						"cache_hit", download.Cached,
						"downloaded_bytes", download.DownloadedBytes,
						"duration", p.now().Sub(layerStarted),
					)
					results <- layerJobResult{
						index:    index,
						download: download,
					}
				}
			}
		}()
	}

	go func() {
		defer close(jobs)
		for index := range image.Layers {
			select {
			case jobs <- index:
			case <-workContext.Done():
				return
			}
		}
	}()
	go func() {
		workers.Wait()
		close(results)
	}()

	result := Result{
		image:      image,
		configPath: configDownload.Path,
		layers:     layers,
	}
	if configDownload.Cached {
		result.CachedBlobs++
	}
	result.DownloadedBytes += configDownload.DownloadedBytes
	for workerResult := range results {
		if workerResult.err != nil {
			continue
		}
		descriptor := image.Layers[workerResult.index]
		result.layers[workerResult.index] = pulledLayer{
			Descriptor: descriptor,
			DiffID:     config.RootFS.DiffIDs[workerResult.index],
			Path:       workerResult.download.Path,
		}
		result.DownloadedBytes += workerResult.download.DownloadedBytes
		if workerResult.download.Cached {
			result.CachedBlobs++
		}
	}
	if cause := context.Cause(workContext); cause != nil {
		return Result{}, cause
	}
	archiveLayers := make([]archivepkg.Layer, len(result.layers))
	for index, layer := range result.layers {
		archiveLayers[index] = archivepkg.Layer{
			Descriptor: layer.Descriptor,
			Path:       layer.Path,
		}
	}
	destination := filepath.Join(
		p.options.OutputDir,
		image.Reference.OutputBase(image.Platform)+"-img.tar.gz",
	)
	archiveResult, err := archivepkg.Write(
		ctx,
		destination,
		archivepkg.Image{
			Reference:  image.Reference,
			Platform:   image.Platform,
			Config:     image.Config,
			ConfigPath: result.configPath,
			Layers:     archiveLayers,
		},
		p.options.Observer,
	)
	if err != nil {
		return Result{}, fmt.Errorf("write image archive: %w", err)
	}
	result.Path = archiveResult.Path
	result.Size = archiveResult.Size
	result.Duration = p.now().Sub(started)
	return result, nil
}

func readImageConfig(path string, declaredSize int64) (imageConfig, error) {
	if declaredSize < 0 || declaredSize > maxImageConfigBytes {
		return imageConfig{}, fmt.Errorf(
			"image config size %d exceeds limit %d",
			declaredSize,
			maxImageConfigBytes,
		)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return imageConfig{}, fmt.Errorf("read image config: %w", err)
	}
	if len(raw) > maxImageConfigBytes {
		return imageConfig{}, fmt.Errorf("image config exceeds %d bytes", maxImageConfigBytes)
	}
	var config imageConfig
	if err := json.Unmarshal(raw, &config); err != nil {
		return imageConfig{}, fmt.Errorf("decode image config: %w", err)
	}
	return config, nil
}
