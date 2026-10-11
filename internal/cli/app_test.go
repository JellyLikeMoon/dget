package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JellyLikeMoon/dget/internal/registry"
	"github.com/JellyLikeMoon/dget/internal/testutil"
	v1 "github.com/opencontainers/image-spec/specs-go/v1"
)

func TestRunHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	dependencies := testDependencies(t, &stdout, &stderr, nil)
	if code := Run(context.Background(), []string{"--help"}, dependencies); code != 0 {
		t.Fatalf("exit code = %d", code)
	}
	if stdout.String() != HelpText() || stderr.Len() != 0 {
		t.Fatalf("stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
}

func TestRunReportsHelpWriteFailure(t *testing.T) {
	var stderr bytes.Buffer
	dependencies := testDependencies(t, errorWriter{}, &stderr, nil)
	if code := Run(context.Background(), []string{"--help"}, dependencies); code != 1 {
		t.Fatalf("exit code = %d", code)
	}
	if !strings.Contains(stderr.String(), "write help") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestDependencyDefaultsAreUsable(t *testing.T) {
	dependencies := normalizeDependencies(Dependencies{})
	if dependencies.Stdout == nil || dependencies.Stderr == nil ||
		dependencies.WorkDir != "." || dependencies.IsTerminal == nil ||
		dependencies.Now == nil || dependencies.NewHTTPClient == nil {
		t.Fatalf("incomplete defaults: %#v", dependencies)
	}
	if dependencies.IsTerminal() {
		t.Fatal("default terminal detection must be false")
	}

	system := SystemDependencies()
	if system.Stdout == nil || system.Stderr == nil || system.WorkDir == "" ||
		system.IsTerminal == nil || system.Now == nil || system.NewHTTPClient == nil {
		t.Fatalf("incomplete system dependencies: %#v", system)
	}
}

func TestRunUsageError(t *testing.T) {
	var stdout, stderr bytes.Buffer
	dependencies := testDependencies(t, &stdout, &stderr, nil)
	if code := Run(context.Background(), []string{"-h"}, dependencies); code != 2 {
		t.Fatalf("exit code = %d", code)
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), `use "--help"`) ||
		!strings.Contains(stderr.String(), "Try 'dget --help'") {
		t.Fatalf("stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
}

func TestRunTagsPrintAndPullBranches(t *testing.T) {
	fixture := testutil.NewRegistry(t, testutil.Options{
		Layers: 2,
		Tags:   []string{"v2", "latest", "v1"},
	})
	tests := []struct {
		name        string
		args        []string
		wantOutput  []string
		wantArchive bool
	}{
		{
			name:       "tags",
			args:       []string{"--tags", fixture.Image("fixture")},
			wantOutput: []string{"latest\nv1\nv2\n"},
		},
		{
			name:       "print",
			args:       []string{"--print", fixture.Image("fixture:latest")},
			wantOutput: []string{`"schemaVersion": 2`, `"layers"`},
		},
		{
			name:        "pull",
			args:        []string{fixture.Image("fixture:latest")},
			wantOutput:  []string{"-img.tar.gz"},
			wantArchive: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			dependencies := testDependencies(t, &stdout, &stderr, fixture.Client())
			beforeBlobs := fixture.BlobRequests()
			if code := Run(context.Background(), tt.args, dependencies); code != 0 {
				t.Fatalf("exit code=%d stderr=%s", code, stderr.String())
			}
			for _, wanted := range tt.wantOutput {
				if !strings.Contains(stdout.String(), wanted) {
					t.Errorf("stdout is missing %q: %s", wanted, stdout.String())
				}
			}
			if !tt.wantArchive && fixture.BlobRequests() != beforeBlobs {
				t.Fatalf("%s requested blobs", tt.name)
			}
			if tt.wantArchive && fixture.BlobRequests() == beforeBlobs {
				t.Fatal("pull requested no blobs")
			}
		})
	}
}

func TestRunTerminalPullRestoresTUIBeforeArchivePath(t *testing.T) {
	fixture := testutil.NewRegistry(t, testutil.Options{Layers: 2})
	var terminal bytes.Buffer
	dependencies := testDependencies(t, &terminal, &terminal, fixture.Client())
	dependencies.IsTerminal = func() bool { return true }

	code := Run(
		context.Background(),
		[]string{fixture.Image("fixture:latest")},
		dependencies,
	)
	if code != 0 {
		t.Fatalf("code=%d output=%q", code, terminal.String())
	}

	output := terminal.String()
	const leaveAlternateScreen = "\x1b[?1049l"
	leave := strings.LastIndex(output, leaveAlternateScreen)
	archive := strings.LastIndex(output, "-img.tar.gz")
	if leave < 0 || archive < leave {
		t.Fatalf("archive path was written before TUI exit: %q", output)
	}
	mainScreen := output[leave+len(leaveAlternateScreen):]
	if strings.Count(mainScreen, "Repository:") != 1 ||
		archive <= strings.LastIndex(output, "Done") {
		t.Fatalf("main screen output order is invalid: %q", mainScreen)
	}
}

func TestRunTerminalNonDownloadCommandsDoNotStartTUI(t *testing.T) {
	fixture := testutil.NewRegistry(t, testutil.Options{
		Layers: 2,
		Tags:   []string{"latest", "v1"},
	})
	tests := []struct {
		name string
		args []string
	}{
		{
			name: "tags",
			args: []string{"--tags", fixture.Image("fixture")},
		},
		{
			name: "print",
			args: []string{"--print", fixture.Image("fixture:latest")},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var terminal bytes.Buffer
			dependencies := testDependencies(
				t,
				&terminal,
				&terminal,
				fixture.Client(),
			)
			dependencies.IsTerminal = func() bool { return true }

			if code := Run(context.Background(), tt.args, dependencies); code != 0 {
				t.Fatalf("code=%d output=%q", code, terminal.String())
			}
			output := terminal.String()
			if strings.Contains(output, "\x1b[?1049h") ||
				strings.Contains(output, "Repository:") {
				t.Fatalf("non-download command started TUI: %q", output)
			}
		})
	}
}

func TestRunOperationalErrorAndCancellationExitCodes(t *testing.T) {
	t.Run("network error", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("fixture network unavailable")
		})}
		dependencies := testDependencies(t, &stdout, &stderr, client)
		code := Run(context.Background(), []string{"registry.example/acme/app:latest"}, dependencies)
		if code != 1 || !strings.Contains(stderr.String(), "fixture network unavailable") {
			t.Fatalf("code=%d stderr=%q", code, stderr.String())
		}
	})

	t.Run("canceled", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			<-request.Context().Done()
			return nil, context.Cause(request.Context())
		})}
		dependencies := testDependencies(t, &stdout, &stderr, client)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if code := Run(ctx, []string{"registry.example/acme/app:latest"}, dependencies); code != 130 {
			t.Fatalf("exit code = %d, stderr=%q", code, stderr.String())
		}
	})
}

func TestRunDebugOutputIsUsefulAndRedacted(t *testing.T) {
	fixture := testutil.NewRegistry(t, testutil.Options{
		Layers: 2,
		Bearer: &testutil.BearerAuth{
			Username: "alice",
			Password: "fixture-password",
			Token:    "fixture-token",
		},
		IndexPlatforms: []v1.Platform{
			{OS: "linux", Architecture: "amd64"},
			{OS: "linux", Architecture: "arm64", Variant: "v8"},
		},
	})
	var stdout, stderr bytes.Buffer
	dependencies := testDependencies(t, &stdout, &stderr, fixture.Client())
	code := Run(context.Background(), []string{
		"--debug",
		"--arch", "linux/arm64/v8",
		"--proxy", "http://proxy-user:proxy-password@127.0.0.1:8080",
		"--username", "alice",
		"--password", "fixture-password",
		fixture.Image("fixture:latest"),
	}, dependencies)
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr.String())
	}
	debug := stderr.String()
	for _, wanted := range []string{
		"registry",
		"scope",
		"manifest_media_type",
		"candidate_platform",
		"selected_platform=linux/arm64/v8",
		"layer_digest",
		"cache_hit=false",
		"attempt=",
		"status=",
		"duration=",
		"archive_path",
	} {
		if !strings.Contains(debug, wanted) {
			t.Errorf("debug output is missing %q:\n%s", wanted, debug)
		}
	}
	for _, secret := range []string{
		"fixture-password",
		"fixture-token",
		"Authorization",
		"proxy-user",
		"proxy-password",
		"access_token=",
	} {
		if strings.Contains(debug, secret) {
			t.Errorf("debug output leaked %q:\n%s", secret, debug)
		}
	}
}

func TestRunDebugSerializesStderrWrites(t *testing.T) {
	fixture := testutil.NewRegistry(t, testutil.Options{Layers: 8})
	var stdout bytes.Buffer
	stderr := &concurrentWriteDetector{}
	dependencies := testDependencies(t, &stdout, stderr, fixture.Client())

	if code := Run(
		context.Background(),
		[]string{"--debug", fixture.Image("fixture:latest")},
		dependencies,
	); code != 0 {
		t.Fatalf("exit code = %d", code)
	}
	if stderr.overlapped.Load() {
		t.Fatal("debug logger and progress observer wrote to stderr concurrently")
	}
}

func testDependencies(
	t *testing.T,
	stdout, stderr io.Writer,
	client *http.Client,
) Dependencies {
	t.Helper()
	return Dependencies{
		Stdout:     stdout,
		Stderr:     stderr,
		WorkDir:    t.TempDir(),
		IsTerminal: func() bool { return false },
		Now: func() time.Time {
			return time.Date(2026, 7, 26, 0, 0, 0, 0, time.UTC)
		},
		NewHTTPClient: func(string) (*http.Client, registry.ProxyInfo, error) {
			if client == nil {
				return http.DefaultClient, registry.ProxyInfo{Source: "direct"}, nil
			}
			return client, registry.ProxyInfo{
				Source: "flag",
				Scheme: "http",
				Host:   "127.0.0.1:8080",
			}, nil
		},
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

type errorWriter struct{}

type concurrentWriteDetector struct {
	active     atomic.Int32
	overlapped atomic.Bool
}

func (w *concurrentWriteDetector) Write(data []byte) (int, error) {
	if w.active.Add(1) > 1 {
		w.overlapped.Store(true)
	}
	defer w.active.Add(-1)
	time.Sleep(time.Millisecond)
	return len(data), nil
}

func (errorWriter) Write([]byte) (int, error) {
	return 0, errors.New("injected write failure")
}
