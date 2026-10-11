package pull

import (
	"context"
	"log/slog"
	"time"

	"github.com/JellyLikeMoon/dget/internal/progress"
	"github.com/JellyLikeMoon/dget/internal/reference"
	"github.com/JellyLikeMoon/dget/internal/registry"
	"github.com/opencontainers/go-digest"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
)

type Registry interface {
	OpenBlob(context.Context, reference.Image, v1.Descriptor, int64) (registry.BlobResponse, error)
}

type Options struct {
	Concurrency int
	CacheDir    string
	OutputDir   string
	Observer    progress.Sink
	Logger      *slog.Logger
}

type Result struct {
	Path            string
	Size            int64
	DownloadedBytes int64
	CachedBlobs     int
	Duration        time.Duration

	image      registry.ResolvedImage
	configPath string
	layers     []pulledLayer
}

type pulledLayer struct {
	Descriptor v1.Descriptor
	DiffID     digest.Digest
	Path       string
}
