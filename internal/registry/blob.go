package registry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/JellyLikeMoon/dget/internal/reference"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
)

type BlobResponse struct {
	Body         io.ReadCloser
	StatusCode   int
	ContentRange string
	Length       int64
}

func (c *Client) OpenBlob(
	ctx context.Context,
	image reference.Image,
	descriptor v1.Descriptor,
	offset int64,
) (BlobResponse, error) {
	if offset < 0 {
		return BlobResponse{}, fmt.Errorf("blob offset must not be negative")
	}
	registryURL := url.URL{
		Scheme: "https",
		Host:   image.Registry,
		Path:   "/v2/" + image.Repository + "/blobs/" + descriptor.Digest.String(),
	}
	request, err := newBlobRequest(ctx, registryURL.String(), descriptor.MediaType, offset)
	if err != nil {
		return BlobResponse{}, err
	}
	response, registryErr := c.do(ctx, request, image.Scope())
	if registryErr == nil {
		return blobResponse(response, "registry blob")
	}

	var typedError *RegistryError
	if !errors.As(registryErr, &typedError) || typedError.StatusCode != http.StatusNotFound ||
		len(descriptor.URLs) == 0 {
		return BlobResponse{}, registryErr
	}

	var externalErr error
	for _, rawURL := range descriptor.URLs {
		externalResponse, err := c.openExternalBlob(ctx, rawURL, descriptor.MediaType, offset)
		if err == nil {
			return externalResponse, nil
		}
		externalErr = err
	}
	if externalErr != nil {
		return BlobResponse{}, fmt.Errorf(
			"registry blob %s was not found and external download failed: %w",
			descriptor.Digest,
			externalErr,
		)
	}
	return BlobResponse{}, registryErr
}

func (c *Client) openExternalBlob(
	ctx context.Context,
	rawURL, mediaType string,
	offset int64,
) (BlobResponse, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return BlobResponse{}, fmt.Errorf("parse external blob URL: %w", err)
	}
	if !strings.EqualFold(parsed.Scheme, "https") {
		return BlobResponse{}, fmt.Errorf("external blob URL must use HTTPS")
	}
	if parsed.Host == "" || parsed.Hostname() == "" {
		return BlobResponse{}, fmt.Errorf("external blob URL must include a host")
	}
	if parsed.User != nil {
		return BlobResponse{}, fmt.Errorf("external blob URL must not include user information")
	}
	parsed.Fragment = ""
	request, err := newBlobRequest(ctx, parsed.String(), mediaType, offset)
	if err != nil {
		return BlobResponse{}, err
	}
	c.logger.Debug("external blob request", "url", RedactURL(parsed.String()), "offset", offset)
	response, err := c.httpClient.Do(request)
	if err != nil {
		return BlobResponse{}, fmt.Errorf("download external blob from %s: %w", RedactURL(parsed.String()), err)
	}
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusPartialContent {
		return BlobResponse{}, registryResponseError("download external blob", response)
	}
	return blobResponse(response, "external blob")
}

func newBlobRequest(
	ctx context.Context,
	rawURL, mediaType string,
	offset int64,
) (*http.Request, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create blob request: %w", err)
	}
	if mediaType == "" {
		mediaType = "application/octet-stream"
	}
	request.Header.Set("Accept", mediaType)
	request.Header.Set("User-Agent", "dget")
	if offset > 0 {
		request.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	return request, nil
}

func blobResponse(response *http.Response, description string) (BlobResponse, error) {
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusPartialContent {
		return BlobResponse{}, registryResponseError("download "+description, response)
	}
	return BlobResponse{
		Body:         response.Body,
		StatusCode:   response.StatusCode,
		ContentRange: response.Header.Get("Content-Range"),
		Length:       response.ContentLength,
	}, nil
}
