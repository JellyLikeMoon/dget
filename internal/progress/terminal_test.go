package progress

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestTerminalObserverUsesAlternateScreenAndEmitsOneFinalView(t *testing.T) {
	var output bytes.Buffer
	observer := NewTerminal(&output, 180, 2)
	start := time.Date(2026, 7, 26, 0, 0, 0, 0, time.UTC)
	observeTerminalLayer(observer, start, false)
	observeTerminalMetadata(observer, start)
	observeTerminalLayer(observer, start.Add(time.Second), true)

	active := output.String()
	if strings.Count(active, enterAlternateScreen) != 1 ||
		strings.Count(active, hideCursor) != 1 ||
		!strings.Contains(active, cursorHome+clearScreen) ||
		strings.Contains(active, "\x1b[1A") {
		t.Fatalf("active TUI output = %q", active)
	}
	if err := observer.Close(); err != nil {
		t.Fatal(err)
	}

	closed := output.String()
	leave := strings.LastIndex(closed, leaveAlternateScreen)
	if leave < 0 || !strings.Contains(closed[:leave], showCursor) {
		t.Fatalf("TUI was not restored: %q", closed)
	}
	mainScreen := closed[leave+len(leaveAlternateScreen):]
	if strings.Count(mainScreen, "Repository:") != 1 ||
		!strings.Contains(mainScreen, "Layers: 1 / 1") ||
		!strings.Contains(mainScreen, "Done") {
		t.Fatalf("main-screen final view = %q", mainScreen)
	}

	beforeSecondClose := output.Len()
	if err := observer.Close(); err != nil || output.Len() != beforeSecondClose {
		t.Fatalf("second close changed output: err=%v output=%q", err, output.String())
	}
}

func TestTerminalObserverCloseWithoutEventsWritesNothing(t *testing.T) {
	var output bytes.Buffer
	observer := NewTerminal(&output, 80, 3)
	if err := observer.Close(); err != nil {
		t.Fatal(err)
	}
	if output.Len() != 0 {
		t.Fatalf("close without events wrote %q", output.String())
	}
}

func TestTerminalObserverWaitsForCompleteLayerMetadata(t *testing.T) {
	var output bytes.Buffer
	observer := NewTerminal(&output, 120, 2)
	start := time.Date(2026, 7, 26, 0, 0, 0, 0, time.UTC)
	for index, id := range []string{"sha256:first", "sha256:second"} {
		observer.Observe(Event{
			Phase:      PhaseDownload,
			ID:         id,
			Message:    "layer waiting",
			Total:      100,
			At:         start,
			Repository: "registry-1.docker.io/library/alpine:latest",
			OutputPath: `C:\images`,
			ImageSize:  225,
			LayerIndex: index + 1,
		})
	}
	if output.Len() != 0 {
		t.Fatalf("TUI opened before layer metadata was complete: %q", output.String())
	}

	observeTerminalMetadata(observer, start)
	if !strings.Contains(output.String(), "Layers: 0 / 2") {
		t.Fatalf("complete initial view = %q", output.String())
	}
}

func TestTerminalObserverRestoresAfterWriteError(t *testing.T) {
	injected := errors.New("injected write failure")
	writer := &recoverableErrorWriter{failAt: 2, err: injected}
	observer := NewTerminal(writer, 120, 1)
	observeTerminalLayer(
		observer,
		time.Date(2026, 7, 26, 0, 0, 0, 0, time.UTC),
		false,
	)
	observeTerminalMetadata(
		observer,
		time.Date(2026, 7, 26, 0, 0, 0, 0, time.UTC),
	)

	if err := observer.Close(); !errors.Is(err, injected) {
		t.Fatalf("close error = %v", err)
	}
	attempted := writer.attemptedOutput()
	if !strings.Contains(attempted, showCursor+leaveAlternateScreen) {
		t.Fatalf("terminal restoration was not attempted: %q", attempted)
	}
}

func observeTerminalLayer(observer Observer, at time.Time, done bool) {
	completed := int64(0)
	message := "layer waiting"
	layerIndex := 1
	if done {
		completed = 100
		message = "layer cache_hit=false"
		layerIndex = 0
	}
	observer.Observe(Event{
		Phase:      PhaseDownload,
		ID:         "sha256:layer",
		Message:    message,
		Completed:  completed,
		Total:      100,
		At:         at,
		Done:       done,
		Repository: "registry-1.docker.io/library/alpine:latest",
		OutputPath: `C:\images`,
		ImageSize:  125,
		LayerIndex: layerIndex,
	})
}

func observeTerminalMetadata(observer Observer, at time.Time) {
	observer.Observe(Event{
		Phase:      PhaseDownload,
		ID:         "sha256:config",
		Message:    "downloading image config",
		Total:      25,
		At:         at,
		Repository: "registry-1.docker.io/library/alpine:latest",
		OutputPath: `C:\images`,
		ImageSize:  125,
	})
}

type recoverableErrorWriter struct {
	failAt   int
	err      error
	attempts []string
}

func (w *recoverableErrorWriter) Write(content []byte) (int, error) {
	w.attempts = append(w.attempts, string(content))
	if len(w.attempts) == w.failAt {
		return 0, w.err
	}
	return len(content), nil
}

func (w *recoverableErrorWriter) attemptedOutput() string {
	return strings.Join(w.attempts, "")
}
