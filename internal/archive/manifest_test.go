package archive

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/JellyLikeMoon/dget/internal/reference"
	"github.com/opencontainers/go-digest"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
)

func TestBuildManifestTaggedImageContract(t *testing.T) {
	imageReference, err := reference.ParseImage("ghcr.io/acme/app:v1", "registry-1.docker.io")
	if err != nil {
		t.Fatal(err)
	}
	config := v1.Descriptor{Digest: digest.FromString("config")}
	raw, err := buildManifest(Image{
		Reference: imageReference,
		Config:    config,
	}, []preparedLayer{
		{Name: digest.FromString("gzip").Encoded() + ".tar.gz"},
		{Name: digest.FromString("zstd-transformed").Encoded() + ".tar.gz"},
		{Name: digest.FromString("raw").Encoded() + ".tar"},
	})
	if err != nil {
		t.Fatal(err)
	}

	var entries []manifestEntry
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %#v", entries)
	}
	entry := entries[0]
	if entry.Config != config.Digest.Encoded()+".json" {
		t.Fatalf("Config = %q", entry.Config)
	}
	if len(entry.RepoTags) != 1 || entry.RepoTags[0] != "ghcr.io/acme/app:v1" {
		t.Fatalf("RepoTags = %#v", entry.RepoTags)
	}
	if len(entry.Layers) != 3 ||
		entry.Layers[0] != digest.FromString("gzip").Encoded()+".tar.gz" ||
		entry.Layers[1] != digest.FromString("zstd-transformed").Encoded()+".tar.gz" ||
		entry.Layers[2] != digest.FromString("raw").Encoded()+".tar" {
		t.Fatalf("Layers = %#v", entry.Layers)
	}
}

func TestBuildManifestDigestImageOmitsRepoTags(t *testing.T) {
	imageReference, err := reference.ParseImage(
		"quay.io/acme/app@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"registry-1.docker.io",
	)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := buildManifest(Image{
		Reference: imageReference,
		Config:    v1.Descriptor{Digest: digest.FromString("config")},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	var decoded []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if _, exists := decoded[0]["RepoTags"]; exists {
		t.Fatalf("RepoTags present in %s", raw)
	}
}

func TestBuildManifestRejectsInvalidConfigAndLayerNames(t *testing.T) {
	_, err := buildManifest(Image{
		Config: v1.Descriptor{Digest: digest.Digest("invalid")},
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "invalid config digest") {
		t.Fatalf("config error = %v", err)
	}

	_, err = buildManifest(Image{
		Config: v1.Descriptor{Digest: digest.FromString("config")},
	}, []preparedLayer{{Name: "../layer.tar"}})
	if err == nil || !strings.Contains(err.Error(), "unsafe archive layer name") {
		t.Fatalf("layer error = %v", err)
	}
}
