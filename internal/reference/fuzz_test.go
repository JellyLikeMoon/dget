package reference

import "testing"

func FuzzParseImage(f *testing.F) {
	for _, seed := range []string{
		"alpine",
		"ghcr.io/a/b:v1",
		"localhost:5000/a@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, input string) {
		_, _ = ParseImage(input, "registry-1.docker.io")
	})
}

func FuzzParsePlatform(f *testing.F) {
	for _, seed := range []string{
		"linux/amd64",
		"linux/arm64/v8",
		"linux/arm/v7",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, input string) {
		_, _ = ParsePlatform(input)
	})
}
