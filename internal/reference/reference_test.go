package reference

import (
	"strings"
	"testing"
)

func TestParseImage(t *testing.T) {
	tests := []struct {
		input, registry, repository, tag, digest      string
		explicitRegistry, explicitTag, explicitDigest bool
	}{
		{"alpine", "registry-1.docker.io", "library/alpine", "latest", "", false, false, false},
		{"library/alpine:3.20", "registry-1.docker.io", "library/alpine", "3.20", "", false, true, false},
		{"ghcr.io/acme/app:v1", "ghcr.io", "acme/app", "v1", "", true, true, false},
		{"registry.example:5000/team/app:v2", "registry.example:5000", "team/app", "v2", "", true, true, false},
		{
			"quay.io/acme/app@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			"quay.io", "acme/app", "", "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			true, false, true,
		},
		{"docker.io/alpine", "registry-1.docker.io", "library/alpine", "latest", "", true, false, false},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got, err := ParseImage(tt.input, "registry-1.docker.io")
			if err != nil {
				t.Fatalf("%q: %v", tt.input, err)
			}
			if got.Registry != tt.registry || got.Repository != tt.repository || got.Tag != tt.tag ||
				got.Digest.String() != tt.digest || got.ExplicitRegistry != tt.explicitRegistry ||
				got.ExplicitTag != tt.explicitTag || got.ExplicitDigest != tt.explicitDigest {
				t.Fatalf("%q: %#v", tt.input, got)
			}
		})
	}
}

func TestParseImageRejectsAmbiguousOrUnsafeInputs(t *testing.T) {
	tests := []struct {
		name, input, defaultRegistry string
	}{
		{"uppercase repository", "Example/Alpine", "registry-1.docker.io"},
		{"scheme", "https://ghcr.io/acme/app", "registry-1.docker.io"},
		{"empty name", "", "registry-1.docker.io"},
		{"invalid tag", "alpine:bad tag", "registry-1.docker.io"},
		{
			"tag and digest",
			"alpine:latest@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			"registry-1.docker.io",
		},
		{"default registry scheme", "alpine", "https://registry.example"},
		{"default registry path", "alpine", "registry.example/team"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := ParseImage(tt.input, tt.defaultRegistry); err == nil {
				t.Fatalf("ParseImage(%q, %q) succeeded", tt.input, tt.defaultRegistry)
			}
		})
	}
}

func TestImageDerivedValues(t *testing.T) {
	image, err := ParseImage("ghcr.io/acme/widget:v1.2.3", "registry-1.docker.io")
	if err != nil {
		t.Fatal(err)
	}

	if got := image.ManifestReference(); got != "v1.2.3" {
		t.Fatalf("ManifestReference() = %q", got)
	}
	if got := image.Scope(); got != "repository:acme/widget:pull" {
		t.Fatalf("Scope() = %q", got)
	}
	if got := image.ArchiveTag(); got != "ghcr.io/acme/widget:v1.2.3" {
		t.Fatalf("ArchiveTag() = %q", got)
	}

	base := image.OutputBase(Platform{OS: "linux", Architecture: "arm64", Variant: "v8"})
	if base != "ghcr.io_acme_widget_v1.2.3_linux_arm64_v8" {
		t.Fatalf("OutputBase() = %q", base)
	}
	if strings.ContainsAny(base, `:/\`) || strings.HasPrefix(base, ".") {
		t.Fatalf("OutputBase() is not Windows-safe: %q", base)
	}
}

func TestDigestImageDerivedValues(t *testing.T) {
	const value = "quay.io/acme/app@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	image, err := ParseImage(value, "registry-1.docker.io")
	if err != nil {
		t.Fatal(err)
	}

	if got := image.ManifestReference(); got != "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Fatalf("ManifestReference() = %q", got)
	}
	if got := image.ArchiveTag(); got != value {
		t.Fatalf("ArchiveTag() = %q", got)
	}
}
