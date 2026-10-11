package progress

import (
	"strings"
	"testing"
)

func TestFormatViewPreservesDownloadPageStructure(t *testing.T) {
	const unit = int64(1 << 20)
	current := snapshot{
		repository:      "registry-1.docker.io/library/alpine:latest",
		imageSize:       4 * unit,
		completedLayers: 1,
		totalLayers:     2,
		outputPath:      `C:\images`,
		layers: []layerSnapshot{
			{
				index: 1,
				event: Event{
					ID:        "sha256:aaaaaaaaaaaa",
					Completed: 2 * unit,
					Total:     2 * unit,
				},
				bytesPerSecond: float64(unit),
				status:         layerDone,
			},
			{
				index: 2,
				event: Event{
					ID:        "sha256:bbbbbbbbbbbb",
					Completed: unit,
					Total:     2 * unit,
				},
				bytesPerSecond: float64(unit / 2),
				status:         layerDownloading,
			},
		},
	}
	want := strings.Join([]string{
		"Repository: registry-1.docker.io/library/alpine:latest",
		"Image size: 4.0 MiB",
		"Layers: 1 / 2",
		`Output: C:\images`,
		"",
		"Layers:",
		"  01  aaaaaaaaaaaa  100%  2.0 MiB / 2.0 MiB  1.0 MiB/s  Done",
		"  02  bbbbbbbbbbbb   50%  1.0 MiB / 2.0 MiB  512.0 KiB/s  Downloading",
	}, "\n")

	got := formatView(current, 180)
	if got != want {
		t.Fatalf("view mismatch\nwant:\n%s\n\ngot:\n%s", want, got)
	}
	if strings.Contains(got, "\x1b") || strings.HasSuffix(got, "\n") {
		t.Fatalf("view contains terminal control state: %q", got)
	}
}
