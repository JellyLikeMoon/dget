package registry

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/JellyLikeMoon/dget/internal/reference"
)

const (
	maxTagPageBytes = 16 << 20
	maxTagPages     = 10_000
)

func (c *Client) ListTags(ctx context.Context, image reference.Image) ([]string, error) {
	path := "/v2/" + image.Repository + "/tags/list"
	current := &url.URL{
		Scheme: "https",
		Host:   image.Registry,
		Path:   path,
	}
	query := current.Query()
	query.Set("n", "100")
	current.RawQuery = query.Encode()

	visited := make(map[string]struct{})
	tags := make(map[string]struct{})
	for page := 0; page < maxTagPages; page++ {
		normalized := normalizePageURL(current)
		if _, exists := visited[normalized]; exists {
			return nil, fmt.Errorf("tag pagination loop detected at %s", RedactURL(normalized))
		}
		visited[normalized] = struct{}{}

		request, err := http.NewRequestWithContext(ctx, http.MethodGet, current.String(), nil)
		if err != nil {
			return nil, fmt.Errorf("create tag request: %w", err)
		}
		request.Header.Set("Accept", "application/json")
		response, err := c.do(ctx, request, image.Scope())
		if err != nil {
			return nil, fmt.Errorf("list tags: %w", err)
		}
		raw, err := readBoundedBody(response.Body, maxTagPageBytes, "tag page")
		if err != nil {
			return nil, err
		}
		var payload struct {
			Name string   `json:"name"`
			Tags []string `json:"tags"`
		}
		if err := unmarshalJSON(raw, &payload, "tag page"); err != nil {
			return nil, err
		}
		if payload.Name != "" && payload.Name != image.Repository {
			return nil, fmt.Errorf(
				"tag response repository %q does not match requested repository %q",
				payload.Name,
				image.Repository,
			)
		}
		for _, tag := range payload.Tags {
			if tag != "" {
				tags[tag] = struct{}{}
			}
		}

		nextValue := nextLink(response.Header.Values("Link"))
		if nextValue == "" {
			result := make([]string, 0, len(tags))
			for tag := range tags {
				result = append(result, tag)
			}
			sort.Strings(result)
			return result, nil
		}
		nextReference, err := url.Parse(nextValue)
		if err != nil {
			return nil, fmt.Errorf("parse next tag page link: %w", err)
		}
		next := current.ResolveReference(nextReference)
		if !strings.EqualFold(next.Scheme, current.Scheme) {
			return nil, fmt.Errorf("next tag page changed scheme from %q to %q", current.Scheme, next.Scheme)
		}
		if !strings.EqualFold(next.Host, current.Host) {
			return nil, fmt.Errorf("next tag page changed host from %q to %q", current.Host, next.Host)
		}
		if next.Path != path {
			return nil, fmt.Errorf("next tag page changed repository path from %q to %q", path, next.Path)
		}
		current = next
	}
	return nil, fmt.Errorf("tag pagination exceeded %d pages", maxTagPages)
}

func normalizePageURL(value *url.URL) string {
	copy := *value
	copy.RawQuery = copy.Query().Encode()
	copy.Fragment = ""
	return copy.String()
}

func nextLink(values []string) string {
	for _, value := range values {
		for _, entry := range splitLinkHeader(value) {
			end := strings.IndexByte(entry, '>')
			if len(entry) < 3 || entry[0] != '<' || end < 2 {
				continue
			}
			target := entry[1:end]
			for _, parameter := range strings.Split(entry[end+1:], ";") {
				name, parameterValue, found := strings.Cut(strings.TrimSpace(parameter), "=")
				if !found || !strings.EqualFold(name, "rel") {
					continue
				}
				parameterValue = strings.Trim(strings.TrimSpace(parameterValue), `"`)
				for _, relation := range strings.Fields(parameterValue) {
					if strings.EqualFold(relation, "next") {
						return target
					}
				}
			}
		}
	}
	return ""
}

func splitLinkHeader(value string) []string {
	var result []string
	start := 0
	inQuotes := false
	inAngle := false
	for index := 0; index < len(value); index++ {
		switch value[index] {
		case '"':
			if index == 0 || value[index-1] != '\\' {
				inQuotes = !inQuotes
			}
		case '<':
			if !inQuotes {
				inAngle = true
			}
		case '>':
			if !inQuotes {
				inAngle = false
			}
		case ',':
			if !inQuotes && !inAngle {
				result = append(result, strings.TrimSpace(value[start:index]))
				start = index + 1
			}
		}
	}
	result = append(result, strings.TrimSpace(value[start:]))
	return result
}
