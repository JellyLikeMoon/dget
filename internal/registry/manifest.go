package registry

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"github.com/JellyLikeMoon/dget/internal/reference"
	"github.com/opencontainers/go-digest"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
)

const (
	maxManifestBytes       = 16 << 20
	maxManifestIndexDepth  = 4
	dockerManifestListType = "application/vnd.docker.distribution.manifest.list.v2+json"
	dockerManifestType     = "application/vnd.docker.distribution.manifest.v2+json"
	dockerImageConfigType  = "application/vnd.docker.container.image.v1+json"
)

const manifestAccept = v1.MediaTypeImageIndex + ", " +
	dockerManifestListType + ", " +
	v1.MediaTypeImageManifest + ", " +
	dockerManifestType

type ResolvedImage struct {
	Reference         reference.Image
	Platform          reference.Platform
	ManifestRaw       []byte
	ManifestDigest    digest.Digest
	ManifestMediaType string
	Config            v1.Descriptor
	Layers            []v1.Descriptor
}

func (c *Client) Resolve(
	ctx context.Context,
	image reference.Image,
	platform reference.Platform,
) (ResolvedImage, error) {
	var expectedDigest digest.Digest
	if image.ExplicitDigest {
		expectedDigest = image.Digest
	}
	return c.resolveManifest(
		ctx,
		image,
		platform,
		image.ManifestReference(),
		expectedDigest,
		-1,
		0,
	)
}

func (c *Client) resolveManifest(
	ctx context.Context,
	image reference.Image,
	platform reference.Platform,
	manifestReference string,
	expectedDigest digest.Digest,
	expectedSize int64,
	depth int,
) (ResolvedImage, error) {
	requestURL := url.URL{
		Scheme: "https",
		Host:   image.Registry,
		Path:   "/v2/" + image.Repository + "/manifests/" + manifestReference,
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL.String(), nil)
	if err != nil {
		return ResolvedImage{}, fmt.Errorf("create manifest request: %w", err)
	}
	request.Header.Set("Accept", manifestAccept)
	response, err := c.do(ctx, request, image.Scope())
	if err != nil {
		return ResolvedImage{}, fmt.Errorf("resolve manifest %s: %w", manifestReference, err)
	}
	raw, err := readBoundedBody(response.Body, maxManifestBytes, "manifest")
	if err != nil {
		return ResolvedImage{}, err
	}

	actualDigest := digest.FromBytes(raw)
	if expectedDigest != "" && actualDigest != expectedDigest {
		return ResolvedImage{}, fmt.Errorf(
			"manifest digest mismatch: expected %s, got %s",
			expectedDigest,
			actualDigest,
		)
	}
	if expectedSize >= 0 && int64(len(raw)) != expectedSize {
		return ResolvedImage{}, fmt.Errorf(
			"manifest size mismatch for %s: expected %d, got %d",
			manifestReference,
			expectedSize,
			len(raw),
		)
	}
	if headerDigest := response.Header.Get("Docker-Content-Digest"); headerDigest != "" {
		parsedDigest, parseErr := digest.Parse(headerDigest)
		if parseErr != nil {
			return ResolvedImage{}, fmt.Errorf("invalid Docker-Content-Digest %q: %w", headerDigest, parseErr)
		}
		if parsedDigest != actualDigest {
			return ResolvedImage{}, fmt.Errorf(
				"Docker-Content-Digest mismatch: expected %s, got %s",
				parsedDigest,
				actualDigest,
			)
		}
	}

	mediaType, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil {
		return ResolvedImage{}, fmt.Errorf("parse manifest Content-Type: %w", err)
	}
	var envelope struct {
		SchemaVersion int    `json:"schemaVersion"`
		MediaType     string `json:"mediaType"`
	}
	if err := unmarshalJSON(raw, &envelope, "manifest envelope"); err != nil {
		return ResolvedImage{}, err
	}
	if envelope.SchemaVersion != 2 {
		return ResolvedImage{}, fmt.Errorf("manifest schemaVersion must be 2, got %d", envelope.SchemaVersion)
	}

	switch mediaType {
	case v1.MediaTypeImageIndex, dockerManifestListType:
		if depth >= maxManifestIndexDepth {
			return ResolvedImage{}, fmt.Errorf("manifest index depth exceeds %d", maxManifestIndexDepth)
		}
		var index v1.Index
		if err := unmarshalJSON(raw, &index, "manifest index"); err != nil {
			return ResolvedImage{}, err
		}
		for _, candidate := range index.Manifests {
			c.logger.Debug(
				"manifest candidate",
				"candidate_platform", platformString(candidate.Platform),
				"digest", candidate.Digest.String(),
			)
		}
		selected, err := reference.SelectPlatform(platform, index.Manifests)
		if err != nil {
			return ResolvedImage{}, err
		}
		selectedPlatform, err := descriptorPlatform(selected, platform)
		if err != nil {
			return ResolvedImage{}, err
		}
		return c.resolveManifest(
			ctx,
			image,
			selectedPlatform,
			selected.Digest.String(),
			selected.Digest,
			selected.Size,
			depth+1,
		)

	case v1.MediaTypeImageManifest, dockerManifestType:
		var manifest v1.Manifest
		if err := unmarshalJSON(raw, &manifest, "image manifest"); err != nil {
			return ResolvedImage{}, err
		}
		if manifest.Config.MediaType != v1.MediaTypeImageConfig &&
			manifest.Config.MediaType != dockerImageConfigType {
			return ResolvedImage{}, fmt.Errorf(
				"unsupported image config media type %q",
				manifest.Config.MediaType,
			)
		}
		return ResolvedImage{
			Reference:         image,
			Platform:          platform,
			ManifestRaw:       raw,
			ManifestDigest:    actualDigest,
			ManifestMediaType: mediaType,
			Config:            manifest.Config,
			Layers:            append([]v1.Descriptor(nil), manifest.Layers...),
		}, nil

	default:
		return ResolvedImage{}, fmt.Errorf("unsupported manifest media type %q", mediaType)
	}
}

func platformString(platform *v1.Platform) string {
	if platform == nil {
		return "unspecified"
	}
	value := strings.Join([]string{platform.OS, platform.Architecture}, "/")
	if platform.Variant != "" {
		value += "/" + platform.Variant
	}
	return value
}

func readBoundedBody(body io.ReadCloser, maximum int64, description string) ([]byte, error) {
	defer body.Close()
	raw, err := io.ReadAll(io.LimitReader(body, maximum+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", description, err)
	}
	if int64(len(raw)) > maximum {
		return nil, fmt.Errorf("%s exceeds %d bytes", description, maximum)
	}
	return raw, nil
}

func unmarshalJSON(raw []byte, destination interface{}, description string) error {
	if err := json.Unmarshal(raw, destination); err != nil {
		return fmt.Errorf("decode %s: %w", description, err)
	}
	return nil
}

func descriptorPlatform(
	descriptor v1.Descriptor,
	fallback reference.Platform,
) (reference.Platform, error) {
	if descriptor.Platform == nil {
		return fallback, nil
	}
	value := strings.Join(
		[]string{descriptor.Platform.OS, descriptor.Platform.Architecture},
		"/",
	)
	if descriptor.Platform.Variant != "" {
		value += "/" + descriptor.Platform.Variant
	}
	platform, err := reference.ParsePlatform(value)
	if err != nil {
		return reference.Platform{}, fmt.Errorf("invalid selected descriptor platform %q: %w", value, err)
	}
	return platform, nil
}
