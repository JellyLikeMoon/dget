package registry

import (
	"strings"
	"testing"
)

func TestParseChallenges(t *testing.T) {
	values := []string{`Bearer realm="https://auth.example/token",service="registry.example",scope="repository:org/app:pull", Basic realm="registry"`}
	got, err := parseChallenges(values)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Scheme != "bearer" ||
		got[0].Parameters["realm"] != "https://auth.example/token" ||
		got[0].Parameters["service"] != "registry.example" ||
		got[0].Parameters["scope"] != "repository:org/app:pull" ||
		got[1].Scheme != "basic" || got[1].Parameters["realm"] != "registry" {
		t.Fatalf("%#v", got)
	}
}

func TestParseChallengesHandlesEscapesLinesAndParameterOrder(t *testing.T) {
	values := []string{
		`Basic realm="registry \"edge\""`,
		`Bearer service="registry.example", scope="repository:org/app:pull", realm="https://auth.example/token?source=a,b"`,
	}
	got, err := parseChallenges(values)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("%#v", got)
	}
	if got[0].Parameters["realm"] != `registry "edge"` {
		t.Fatalf("basic realm = %q", got[0].Parameters["realm"])
	}
	if got[1].Parameters["realm"] != "https://auth.example/token?source=a,b" ||
		got[1].Parameters["service"] != "registry.example" {
		t.Fatalf("%#v", got[1])
	}
}

func TestParseChallengesRejectsMalformedOrUnsafeHeaders(t *testing.T) {
	tests := []struct {
		name   string
		values []string
	}{
		{"unterminated quote", []string{`Bearer realm="https://auth.example`}},
		{"missing realm", []string{`Bearer service="registry.example"`}},
		{"invalid parameter", []string{`Bearer realm "registry"`}},
		{"duplicate parameter", []string{`Bearer realm="one", realm="two"`}},
		{"control character", []string{"Bearer realm=\"registry\"\rmalicious"}},
		{"oversized", []string{"Bearer realm=\"" + strings.Repeat("a", (64<<10)+1) + `"`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := parseChallenges(tt.values); err == nil {
				t.Fatalf("parseChallenges(%q) succeeded", tt.values)
			}
		})
	}
}

func FuzzParseChallenges(f *testing.F) {
	for _, seed := range []string{
		`Bearer realm="https://auth.example/token",service="registry"`,
		`Basic realm="registry"`,
		`Bearer realm="a,b",scope="repository:a/b:pull", Basic realm="fallback"`,
		`Bearer realm="escaped\\\"quote"`,
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, input string) {
		_, _ = parseChallenges([]string{input})
	})
}
