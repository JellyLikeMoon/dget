package cli

import (
	"errors"
	"strings"
	"testing"
)

func TestParseLongOptions(t *testing.T) {
	got, err := Parse([]string{
		"--arch", "linux/arm64/v8",
		"--registry=ghcr.io",
		"--proxy", "socks5://user:pass@127.0.0.1:1080",
		"--username", "octocat",
		"--password", "token",
		"--sync", "6",
		"--debug",
		"org/app:v1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Arch != "linux/arm64/v8" || got.Registry != "ghcr.io" || got.Sync != 6 ||
		got.Proxy != "socks5://user:pass@127.0.0.1:1080" ||
		got.Username != "octocat" || got.Password != "token" ||
		!got.Debug || got.Image != "org/app:v1" {
		t.Fatalf("%#v", got)
	}
}

func TestParseUsesDocumentedDefaults(t *testing.T) {
	got, err := Parse([]string{"alpine"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Arch != "linux/amd64" || got.Registry != "registry-1.docker.io" || got.Sync != 3 {
		t.Fatalf("%#v", got)
	}
}

func TestParseAllowsOptionsAfterImage(t *testing.T) {
	got, err := Parse([]string{"alpine", "--arch=linux/arm64", "--debug"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Image != "alpine" || got.Arch != "linux/arm64" || !got.Debug {
		t.Fatalf("%#v", got)
	}
}

func TestParseRejectsSingleDash(t *testing.T) {
	for _, args := range [][]string{
		{"-arch", "linux/amd64", "alpine"},
		{"-h"},
	} {
		t.Run(args[0], func(t *testing.T) {
			_, err := Parse(args)
			var usage *UsageError
			if !errors.As(err, &usage) || !strings.Contains(err.Error(), "--") {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestParseRejectsInvalidOptions(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"unknown", []string{"--unknown", "alpine"}, "unknown option"},
		{"missing value", []string{"--arch"}, "requires a value"},
		{"empty value", []string{"--registry=", "alpine"}, "requires a value"},
		{"boolean value", []string{"--debug=true", "alpine"}, "does not accept a value"},
		{"zero sync", []string{"--sync=0", "alpine"}, "positive integer"},
		{"negative sync", []string{"--sync=-1", "alpine"}, "positive integer"},
		{"non-number sync", []string{"--sync=many", "alpine"}, "positive integer"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse(tt.args)
			assertUsageError(t, err, tt.want)
		})
	}
}

func TestParseRequiresPairedCredentials(t *testing.T) {
	for _, args := range [][]string{
		{"--username", "user", "alpine"},
		{"--password", "token", "alpine"},
	} {
		_, err := Parse(args)
		assertUsageError(t, err, "--username and --password")
	}
}

func TestParseValidatesModes(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"tags with tag", []string{"--tags", "alpine:3.20"}, "untagged image"},
		{
			"tags with digest",
			[]string{"--tags", "alpine@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
			"untagged image",
		},
		{"tags with print", []string{"--tags", "--print", "alpine"}, "mutually exclusive"},
		{"no image", nil, "exactly one image"},
		{"extra image", []string{"alpine", "busybox"}, "exactly one image"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse(tt.args)
			assertUsageError(t, err, tt.want)
		})
	}
}

func TestParseHelpDoesNotRequireImage(t *testing.T) {
	got, err := Parse([]string{"--help"})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Help || got.Image != "" {
		t.Fatalf("%#v", got)
	}
}

func TestParseDoubleDashTerminatesOptions(t *testing.T) {
	got, err := Parse([]string{"--debug", "--", "--literal-image"})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Debug || got.Image != "--literal-image" {
		t.Fatalf("%#v", got)
	}
}

func assertUsageError(t *testing.T, err error, contains string) {
	t.Helper()
	var usage *UsageError
	if !errors.As(err, &usage) {
		t.Fatalf("error = %v, want *UsageError", err)
	}
	if !strings.Contains(err.Error(), contains) {
		t.Fatalf("error = %q, want substring %q", err, contains)
	}
}
