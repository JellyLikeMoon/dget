package archive

import (
	"encoding/json"
	"fmt"
	"path"
	"strings"

	"github.com/JellyLikeMoon/dget/internal/reference"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
)

type Layer struct {
	Descriptor v1.Descriptor
	Path       string
}

type Image struct {
	Reference  reference.Image
	Platform   reference.Platform
	Config     v1.Descriptor
	ConfigPath string
	Layers     []Layer
}

type Result struct {
	Path string
	Size int64
}

type manifestEntry struct {
	Config   string   `json:"Config"`
	RepoTags []string `json:"RepoTags,omitempty"`
	Layers   []string `json:"Layers"`
}

func buildManifest(image Image, layers []preparedLayer) ([]byte, error) {
	if err := image.Config.Digest.Validate(); err != nil {
		return nil, fmt.Errorf("invalid config digest: %w", err)
	}
	entry := manifestEntry{
		Config: image.Config.Digest.Encoded() + ".json",
		Layers: make([]string, 0, len(layers)),
	}
	if !image.Reference.ExplicitDigest {
		entry.RepoTags = []string{image.Reference.ArchiveTag()}
	}
	for _, layer := range layers {
		if !safeArchiveName(layer.Name) {
			return nil, fmt.Errorf("unsafe archive layer name %q", layer.Name)
		}
		entry.Layers = append(entry.Layers, layer.Name)
	}
	raw, err := json.Marshal([]manifestEntry{entry})
	if err != nil {
		return nil, fmt.Errorf("encode Docker archive manifest: %w", err)
	}
	return raw, nil
}

func safeArchiveName(name string) bool {
	return name != "" &&
		path.Base(name) == name &&
		!strings.ContainsAny(name, `/\`) &&
		name != "." && name != ".." &&
		!strings.HasPrefix(name, ".")
}
