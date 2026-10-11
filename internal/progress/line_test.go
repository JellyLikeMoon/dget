package progress

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestLineObserverWritesStableRedactedRecords(t *testing.T) {
	var output bytes.Buffer
	observer := NewLine(&output)
	start := time.Date(2026, 7, 26, 0, 0, 0, 0, time.UTC)
	id := "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	observer.Observe(Event{
		Phase: PhaseDownload, ID: id,
		Message:   "cache_hit=false resumed=true Authorization=Bearer topsecret password=hunter2",
		Completed: 1 << 20, Total: 2 << 20, At: start,
	})
	observer.Observe(Event{
		Phase: PhaseDownload, ID: id,
		Message:   "cache_hit=false resumed=true Authorization=Bearer topsecret password=hunter2",
		Completed: 2 << 20, Total: 2 << 20, At: start.Add(time.Second), Done: true,
	})
	if err := observer.Close(); err != nil {
		t.Fatal(err)
	}

	text := output.String()
	for _, wanted := range []string{
		"download",
		"aaaaaaaaaaaa",
		"2.0 MiB/2.0 MiB",
		"MiB/s",
		"cache_hit=false",
		"resumed=true",
	} {
		if !strings.Contains(text, wanted) {
			t.Errorf("output is missing %q: %s", wanted, text)
		}
	}
	for _, secret := range []string{"topsecret", "hunter2", "Authorization", "password"} {
		if strings.Contains(text, secret) {
			t.Errorf("output leaked %q: %s", secret, text)
		}
	}
	if lines := strings.Count(text, "\n"); lines != 2 {
		t.Fatalf("newline count = %d, output=%q", lines, text)
	}
}

func TestLineObserverCloseIsIdempotent(t *testing.T) {
	observer := NewLine(&bytes.Buffer{})
	if err := observer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := observer.Close(); err != nil {
		t.Fatal(err)
	}
}
