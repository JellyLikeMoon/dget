package reference

import (
	"strings"
	"testing"

	"github.com/opencontainers/go-digest"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
)

func TestParsePlatformNormalizesARMVariants(t *testing.T) {
	tests := []struct {
		input string
		want  Platform
	}{
		{"linux/amd64", Platform{OS: "linux", Architecture: "amd64"}},
		{"LINUX/ARM64/V8", Platform{OS: "linux", Architecture: "arm64", Variant: "v8"}},
		{"linux/arm64/8", Platform{OS: "linux", Architecture: "arm64", Variant: "v8"}},
		{"linux/arm/v7", Platform{OS: "linux", Architecture: "arm", Variant: "v7"}},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got, err := ParsePlatform(tt.input)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("ParsePlatform(%q) = %#v, want %#v", tt.input, got, tt.want)
			}
			if got.String() != strings.ToLower(strings.ReplaceAll(tt.input, "/8", "/v8")) {
				t.Fatalf("String() = %q", got.String())
			}
		})
	}
}

func TestParsePlatformRejectsInvalidValues(t *testing.T) {
	for _, input := range []string{
		"",
		"linux",
		"linux/amd64/extra/value",
		"/amd64",
		"linux/",
		"linux/amd64/",
		"linux\\amd64",
	} {
		t.Run(input, func(t *testing.T) {
			if _, err := ParsePlatform(input); err == nil {
				t.Fatalf("ParsePlatform(%q) succeeded", input)
			}
		})
	}
}

func TestSelectPlatformARM64V8(t *testing.T) {
	candidates := []v1.Descriptor{
		{Digest: digest.FromString("arm64-empty"), Platform: &v1.Platform{OS: "linux", Architecture: "arm64"}},
		{Digest: digest.FromString("amd64"), Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}},
		{Digest: digest.FromString("arm64-v8"), Platform: &v1.Platform{OS: "linux", Architecture: "arm64", Variant: "v8"}},
	}
	want, err := ParsePlatform("linux/arm64")
	if err != nil {
		t.Fatal(err)
	}
	got, err := SelectPlatform(want, candidates)
	if err != nil {
		t.Fatal(err)
	}
	if got.Platform == nil || got.Platform.Variant != "v8" {
		t.Fatalf("selected %#v", got.Platform)
	}
}

func TestSelectPlatformRequiresExplicitVariant(t *testing.T) {
	candidates := []v1.Descriptor{
		{Digest: digest.FromString("arm64-empty"), Platform: &v1.Platform{OS: "linux", Architecture: "arm64"}},
		{Digest: digest.FromString("arm64-v8"), Platform: &v1.Platform{OS: "linux", Architecture: "arm64", Variant: "V8"}},
		{Digest: digest.FromString("arm64-v8.1"), Platform: &v1.Platform{OS: "linux", Architecture: "arm64", Variant: "v8.1"}},
	}
	want, err := ParsePlatform("linux/arm64/v8")
	if err != nil {
		t.Fatal(err)
	}
	got, err := SelectPlatform(want, candidates)
	if err != nil {
		t.Fatal(err)
	}
	if got.Digest != digest.FromString("arm64-v8") {
		t.Fatalf("selected %s", got.Digest)
	}
}

func TestSelectPlatformUsesManifestOrderForOtherOmittedVariants(t *testing.T) {
	candidates := []v1.Descriptor{
		{Digest: digest.FromString("arm-v6"), Platform: &v1.Platform{OS: "linux", Architecture: "arm", Variant: "v6"}},
		{Digest: digest.FromString("arm-v7"), Platform: &v1.Platform{OS: "linux", Architecture: "arm", Variant: "v7"}},
	}
	want, err := ParsePlatform("linux/arm")
	if err != nil {
		t.Fatal(err)
	}
	got, err := SelectPlatform(want, candidates)
	if err != nil {
		t.Fatal(err)
	}
	if got.Digest != digest.FromString("arm-v6") {
		t.Fatalf("selected %s", got.Digest)
	}
}

func TestSelectPlatformErrorListsEveryAvailablePlatform(t *testing.T) {
	candidates := []v1.Descriptor{
		{Digest: digest.FromString("amd64"), Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}},
		{Digest: digest.FromString("arm64-v8"), Platform: &v1.Platform{OS: "linux", Architecture: "arm64", Variant: "v8"}},
		{Digest: digest.FromString("unknown")},
	}
	want, err := ParsePlatform("windows/amd64")
	if err != nil {
		t.Fatal(err)
	}
	_, err = SelectPlatform(want, candidates)
	if err == nil {
		t.Fatal("SelectPlatform succeeded")
	}
	for _, platform := range []string{"linux/amd64", "linux/arm64/v8", "unknown"} {
		if !strings.Contains(err.Error(), platform) {
			t.Fatalf("error %q does not contain %q", err, platform)
		}
	}
}
