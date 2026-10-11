package reference

import (
	"fmt"
	"strings"
	"unicode"

	v1 "github.com/opencontainers/image-spec/specs-go/v1"
)

type Platform struct {
	OS           string
	Architecture string
	Variant      string
}

func ParsePlatform(input string) (Platform, error) {
	if input == "" || strings.TrimSpace(input) != input {
		return Platform{}, fmt.Errorf("platform must use OS/ARCH or OS/ARCH/VARIANT")
	}
	parts := strings.Split(input, "/")
	if len(parts) < 2 || len(parts) > 3 {
		return Platform{}, fmt.Errorf("platform %q must use OS/ARCH or OS/ARCH/VARIANT", input)
	}
	for _, part := range parts {
		if !validPlatformPart(part) {
			return Platform{}, fmt.Errorf("platform %q contains an invalid empty or unsafe component", input)
		}
	}

	platform := Platform{
		OS:           strings.ToLower(parts[0]),
		Architecture: strings.ToLower(parts[1]),
	}
	if len(parts) == 3 {
		platform.Variant = normalizeVariant(platform.Architecture, parts[2])
	}
	return platform, nil
}

func SelectPlatform(want Platform, manifests []v1.Descriptor) (v1.Descriptor, error) {
	want = normalizePlatform(want)
	if want.Variant != "" {
		for _, descriptor := range manifests {
			if platformMatches(want, descriptor.Platform, true) {
				return descriptor, nil
			}
		}
		return v1.Descriptor{}, platformSelectionError(want, manifests)
	}

	if want.Architecture == "arm64" {
		for _, preferredVariant := range []string{"v8", ""} {
			preferred := want
			preferred.Variant = preferredVariant
			for _, descriptor := range manifests {
				if platformMatches(preferred, descriptor.Platform, true) {
					return descriptor, nil
				}
			}
		}
		return v1.Descriptor{}, platformSelectionError(want, manifests)
	}

	for _, descriptor := range manifests {
		if platformMatches(want, descriptor.Platform, false) {
			return descriptor, nil
		}
	}
	return v1.Descriptor{}, platformSelectionError(want, manifests)
}

func (p Platform) String() string {
	parts := []string{p.OS, p.Architecture}
	if p.Variant != "" {
		parts = append(parts, p.Variant)
	}
	return strings.Join(parts, "/")
}

func normalizePlatform(platform Platform) Platform {
	platform.OS = strings.ToLower(platform.OS)
	platform.Architecture = strings.ToLower(platform.Architecture)
	platform.Variant = normalizeVariant(platform.Architecture, platform.Variant)
	return platform
}

func normalizeVariant(architecture, variant string) string {
	variant = strings.ToLower(variant)
	if architecture == "arm64" && variant == "8" {
		return "v8"
	}
	return variant
}

func platformMatches(want Platform, candidate *v1.Platform, matchVariant bool) bool {
	if candidate == nil {
		return false
	}
	got := normalizePlatform(Platform{
		OS:           candidate.OS,
		Architecture: candidate.Architecture,
		Variant:      candidate.Variant,
	})
	if got.OS != want.OS || got.Architecture != want.Architecture {
		return false
	}
	return !matchVariant || got.Variant == want.Variant
}

func platformSelectionError(want Platform, manifests []v1.Descriptor) error {
	available := make([]string, 0, len(manifests))
	for _, descriptor := range manifests {
		if descriptor.Platform == nil {
			available = append(available, "unknown")
			continue
		}
		available = append(available, normalizePlatform(Platform{
			OS:           descriptor.Platform.OS,
			Architecture: descriptor.Platform.Architecture,
			Variant:      descriptor.Platform.Variant,
		}).String())
	}
	if len(available) == 0 {
		available = append(available, "none")
	}
	return fmt.Errorf("no manifest matches platform %s; available platforms: %s", want.String(), strings.Join(available, ", "))
}

func validPlatformPart(input string) bool {
	if input == "" {
		return false
	}
	for _, r := range input {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' || r == '_' || r == '-' {
			continue
		}
		return false
	}
	return true
}
