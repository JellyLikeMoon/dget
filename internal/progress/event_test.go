package progress

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestTrackerKeepsManifestLayerOrderMetadataAndState(t *testing.T) {
	start := time.Date(2026, 7, 26, 0, 0, 0, 0, time.UTC)
	tracker := newTracker()
	for index, id := range []string{"sha256:second", "sha256:first"} {
		tracker.apply(Event{
			Phase:      PhaseDownload,
			ID:         id,
			Message:    "layer waiting",
			Total:      100,
			At:         start,
			Repository: "registry-1.docker.io/library/demo:latest",
			OutputPath: `C:\images`,
			ImageSize:  225,
			LayerIndex: index + 1,
		})
	}
	tracker.apply(Event{
		Phase:   PhaseDownload,
		ID:      "sha256:config",
		Message: "config cache_hit=false",
		Total:   25,
		At:      start,
	})
	tracker.apply(Event{
		Phase:     PhaseDownload,
		ID:        "sha256:first",
		Message:   "layer cache_hit=false",
		Completed: 50,
		Total:     100,
		At:        start.Add(time.Second),
	})
	current := tracker.apply(Event{
		Phase:     PhaseDownload,
		ID:        "sha256:second",
		Message:   "layer cache_hit=false",
		Completed: 100,
		Total:     100,
		At:        start.Add(time.Second),
		Done:      true,
	})

	gotOrder := []string{current.layers[0].event.ID, current.layers[1].event.ID}
	if !reflect.DeepEqual(gotOrder, []string{"sha256:second", "sha256:first"}) {
		t.Fatalf("layer order = %#v", gotOrder)
	}
	if current.layers[0].status != layerDone ||
		current.layers[1].status != layerDownloading {
		t.Fatalf("layer states = %#v", current.layers)
	}
	if current.layers[1].bytesPerSecond != 50 {
		t.Fatalf("layer rate = %f", current.layers[1].bytesPerSecond)
	}
	if current.repository != "registry-1.docker.io/library/demo:latest" ||
		current.outputPath != `C:\images` ||
		current.imageSize != 225 {
		t.Fatalf("metadata = %#v", current)
	}
	if current.totalLayers != 2 || current.completedLayers != 1 {
		t.Fatalf(
			"layer counts = %d/%d",
			current.completedLayers,
			current.totalLayers,
		)
	}
}

func TestTrackerAggregatesBytesLayersRateAndETA(t *testing.T) {
	start := time.Date(2026, 7, 26, 0, 0, 0, 0, time.UTC)
	tracker := newTracker()
	tracker.apply(Event{Phase: PhaseDownload, ID: "layer-1", Message: "layer", Total: 100, At: start})
	tracker.apply(Event{Phase: PhaseDownload, ID: "layer-2", Message: "layer", Total: 100, At: start})

	first := tracker.apply(Event{
		Phase: PhaseDownload, ID: "layer-1", Message: "layer",
		Completed: 50, Total: 100, At: start.Add(time.Second),
	})
	if first.completed != 50 || first.total != 200 ||
		first.completedLayers != 0 || first.totalLayers != 2 {
		t.Fatalf("first snapshot = %#v", first)
	}
	if first.bytesPerSecond != 50 || first.eta != 3*time.Second {
		t.Fatalf("rate=%v eta=%v", first.bytesPerSecond, first.eta)
	}

	final := tracker.apply(Event{
		Phase: PhaseDownload, ID: "layer-1", Message: "layer",
		Completed: 100, Total: 100, At: start.Add(2 * time.Second), Done: true,
	})
	if final.completed != 100 || final.completedLayers != 1 ||
		final.bytesPerSecond != 50 || final.eta != 2*time.Second {
		t.Fatalf("final snapshot = %#v", final)
	}
}

func TestTrackerFailedLayerIsNotCountedAsDownloaded(t *testing.T) {
	start := time.Date(2026, 7, 26, 0, 0, 0, 0, time.UTC)
	tracker := newTracker()
	tracker.apply(Event{
		Phase:      PhaseDownload,
		ID:         "sha256:failed",
		Message:    "layer waiting",
		Total:      100,
		At:         start,
		LayerIndex: 1,
	})
	current := tracker.apply(Event{
		Phase:   PhaseDownload,
		ID:      "sha256:failed",
		Message: "layer cache_hit=false",
		Total:   100,
		At:      start.Add(time.Second),
		Err:     errors.New("download failed"),
		Done:    true,
	})

	if current.completedLayers != 0 || current.totalLayers != 1 {
		t.Fatalf(
			"layer counts = %d/%d",
			current.completedLayers,
			current.totalLayers,
		)
	}
	if current.layers[0].status != layerFailed {
		t.Fatalf("layer status = %s", current.layers[0].status)
	}
}

func TestTrackerAcceptsImageMetadataWithoutLayers(t *testing.T) {
	current := newTracker().apply(Event{
		Phase:      PhaseDownload,
		ID:         "sha256:config",
		Message:    "downloading image config",
		At:         time.Date(2026, 7, 26, 0, 0, 0, 0, time.UTC),
		Repository: "registry-1.docker.io/library/empty:latest",
		OutputPath: `C:\images`,
		ImageSize:  25,
	})

	if current.repository != "registry-1.docker.io/library/empty:latest" ||
		current.outputPath != `C:\images` ||
		current.imageSize != 25 ||
		current.totalLayers != 0 ||
		len(current.layers) != 0 {
		t.Fatalf("snapshot = %#v", current)
	}
}

func TestTrackerUnknownTotalHasNoFalsePercentageOrETA(t *testing.T) {
	tracker := newTracker()
	snapshot := tracker.apply(Event{
		Phase:     PhaseDownload,
		ID:        "unknown",
		Message:   "layer",
		Completed: 128,
		Total:     0,
		At:        time.Date(2026, 7, 26, 0, 0, 0, 0, time.UTC),
	})
	if snapshot.percentageKnown || snapshot.eta != 0 {
		t.Fatalf("snapshot = %#v", snapshot)
	}
}

func TestTrackerNeverRegressesCompletedBytes(t *testing.T) {
	start := time.Date(2026, 7, 26, 0, 0, 0, 0, time.UTC)
	tracker := newTracker()
	tracker.apply(Event{Phase: PhaseDownload, ID: "layer", Message: "layer", Completed: 80, Total: 100, At: start})
	snapshot := tracker.apply(Event{
		Phase: PhaseDownload, ID: "layer", Message: "layer",
		Completed: 20, Total: 100, At: start.Add(time.Second),
	})
	if snapshot.completed != 80 {
		t.Fatalf("completed regressed to %d", snapshot.completed)
	}
}
