package cli

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/JellyLikeMoon/dget/internal/registry"
	"github.com/JellyLikeMoon/dget/internal/testutil"
)

func BenchmarkInstallFixture(b *testing.B) {
	fixture := testutil.NewRegistry(b, testutil.Options{
		Layers:        64,
		LayerRawBytes: 256 << 10,
		Bearer:        &testutil.BearerAuth{Token: "fixture-token"},
	})
	dependencies := benchmarkDependencies(fixture)
	b.ReportAllocs()
	b.SetBytes(16 << 20)
	b.ResetTimer()
	for index := 0; index < b.N; index++ {
		var stdout bytes.Buffer
		dependencies.WorkDir = b.TempDir()
		dependencies.Stdout = &stdout
		if code := Run(
			context.Background(),
			[]string{"--sync", "3", fixture.Image("fixture:latest")},
			dependencies,
		); code != 0 {
			b.Fatalf("exit code %d", code)
		}
		b.StopTimer()
		archivePath := strings.TrimSpace(stdout.String())
		info, err := os.Stat(archivePath)
		if err != nil {
			b.Fatal(err)
		}
		b.ReportMetric(float64(info.Size()), "archive-B")
		b.StartTimer()
	}
}

func benchmarkDependencies(fixture *testutil.Registry) Dependencies {
	return Dependencies{
		Stdout:     io.Discard,
		Stderr:     io.Discard,
		IsTerminal: func() bool { return false },
		Now:        time.Now,
		NewHTTPClient: func(string) (*http.Client, registry.ProxyInfo, error) {
			return fixture.Client(), registry.ProxyInfo{Source: "fixture"}, nil
		},
	}
}
