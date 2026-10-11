package reference

import (
	"fmt"
	"strings"
	"unicode"

	distributionreference "github.com/distribution/reference"
	"github.com/opencontainers/go-digest"
)

const dockerRegistry = "registry-1.docker.io"

type Image struct {
	Registry         string
	Repository       string
	Tag              string
	Digest           digest.Digest
	ExplicitRegistry bool
	ExplicitTag      bool
	ExplicitDigest   bool
}

func ParseImage(input, defaultRegistry string) (Image, error) {
	registry, err := parseDefaultRegistry(defaultRegistry)
	if err != nil {
		return Image{}, err
	}
	if input == "" {
		return Image{}, fmt.Errorf("image reference is empty")
	}
	if strings.TrimSpace(input) != input {
		return Image{}, fmt.Errorf("image reference %q contains surrounding whitespace", input)
	}

	parsed, err := distributionreference.Parse(input)
	if err != nil {
		return Image{}, fmt.Errorf("parse image reference %q: %w", input, err)
	}
	named, ok := parsed.(distributionreference.Named)
	if !ok {
		return Image{}, fmt.Errorf("image reference %q has no repository name", input)
	}

	explicitRegistry := hasExplicitRegistry(input)
	repository := named.Name()
	if explicitRegistry {
		firstSlash := strings.IndexByte(repository, '/')
		if firstSlash < 1 {
			return Image{}, fmt.Errorf("image reference %q has no repository path", input)
		}
		registry = normalizeRegistry(repository[:firstSlash])
		repository = repository[firstSlash+1:]
	}
	if registry == dockerRegistry && !strings.Contains(repository, "/") {
		repository = "library/" + repository
	}

	image := Image{
		Registry:         registry,
		Repository:       repository,
		ExplicitRegistry: explicitRegistry,
	}
	if tagged, ok := parsed.(distributionreference.Tagged); ok {
		image.Tag = tagged.Tag()
		image.ExplicitTag = true
	}
	if digested, ok := parsed.(distributionreference.Digested); ok {
		image.Digest = digested.Digest()
		image.ExplicitDigest = true
	}
	if image.ExplicitTag && image.ExplicitDigest {
		return Image{}, fmt.Errorf("image reference %q must not combine a tag and digest", input)
	}
	if image.ExplicitDigest {
		if image.Digest.Algorithm() != digest.SHA256 {
			return Image{}, fmt.Errorf("image reference %q uses unsupported digest algorithm %q", input, image.Digest.Algorithm())
		}
		if err := image.Digest.Validate(); err != nil {
			return Image{}, fmt.Errorf("image reference %q has invalid digest: %w", input, err)
		}
	} else if !image.ExplicitTag {
		image.Tag = "latest"
	}

	return image, nil
}

func (i Image) ManifestReference() string {
	if i.ExplicitDigest {
		return i.Digest.String()
	}
	return i.Tag
}

func (i Image) Scope() string {
	return "repository:" + i.Repository + ":pull"
}

func (i Image) ArchiveTag() string {
	name := i.Registry + "/" + i.Repository
	if i.ExplicitDigest {
		return name + "@" + i.Digest.String()
	}
	return name + ":" + i.Tag
}

func (i Image) OutputBase(platform Platform) string {
	return safeOutputBase(i.ArchiveTag() + "_" + platform.String())
}

func parseDefaultRegistry(input string) (string, error) {
	if input == "" {
		return "", fmt.Errorf("default registry is empty")
	}
	if strings.TrimSpace(input) != input || strings.Contains(input, "://") ||
		strings.ContainsAny(input, `/\@`) {
		return "", fmt.Errorf("default registry %q must contain only a registry host and optional port", input)
	}
	_, err := distributionreference.Parse(input + "/dget-validation")
	if err != nil || !hasExplicitRegistry(input+"/dget-validation") {
		return "", fmt.Errorf("invalid default registry %q", input)
	}
	return normalizeRegistry(input), nil
}

func normalizeRegistry(input string) string {
	switch strings.ToLower(input) {
	case "docker.io", "index.docker.io", dockerRegistry:
		return dockerRegistry
	default:
		return strings.ToLower(input)
	}
}

func hasExplicitRegistry(input string) bool {
	firstSlash := strings.IndexByte(input, '/')
	if firstSlash < 0 {
		return false
	}
	first := input[:firstSlash]
	return first == "localhost" || strings.ContainsAny(first, ".:")
}

func safeOutputBase(input string) string {
	var output strings.Builder
	lastUnderscore := false
	for _, r := range input {
		safe := r <= unicode.MaxASCII &&
			(unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("._-", r))
		if safe {
			output.WriteRune(r)
			lastUnderscore = false
			continue
		}
		if !lastUnderscore {
			output.WriteByte('_')
			lastUnderscore = true
		}
	}
	value := strings.TrimLeft(output.String(), ".")
	if value == "" {
		return "image"
	}
	return value
}
