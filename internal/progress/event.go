package progress

import (
	"sort"
	"strings"
	"time"
)

type Phase string

const (
	PhaseResolve  Phase = "resolve"
	PhaseAuth     Phase = "auth"
	PhaseDownload Phase = "download"
	PhaseVerify   Phase = "verify"
	PhaseArchive  Phase = "archive"
	PhaseDone     Phase = "done"
)

type Event struct {
	Phase      Phase
	ID         string
	Message    string
	Completed  int64
	Total      int64
	At         time.Time
	Err        error
	Done       bool
	Repository string
	OutputPath string
	ImageSize  int64
	LayerIndex int
}

type Sink interface {
	Observe(Event)
}

type Observer interface {
	Sink
	Close() error
}

type discardSink struct{}

func (discardSink) Observe(Event) {}

func Discard() Sink {
	return discardSink{}
}

type itemState struct {
	event                Event
	total                int64
	current              int64
	isLayer              bool
	done                 bool
	layerIndex           int
	layerStarted         bool
	lastLayerSampleAt    time.Time
	lastLayerSampleBytes int64
	layerBytesPerSecond  float64
}

type layerStatus string

const (
	layerWaiting     layerStatus = "Waiting"
	layerDownloading layerStatus = "Downloading"
	layerDone        layerStatus = "Done"
	layerFailed      layerStatus = "Failed"
)

type layerSnapshot struct {
	event          Event
	index          int
	bytesPerSecond float64
	status         layerStatus
}

type snapshot struct {
	completed       int64
	total           int64
	completedLayers int
	totalLayers     int
	bytesPerSecond  float64
	eta             time.Duration
	percentage      int
	percentageKnown bool
	active          []Event
	repository      string
	outputPath      string
	imageSize       int64
	layers          []layerSnapshot
	err             error
}

type tracker struct {
	items               map[string]itemState
	completed           int64
	total               int64
	completedLayers     int
	totalLayers         int
	lastSampleAt        time.Time
	lastSampleCompleted int64
	bytesPerSecond      float64
	repository          string
	outputPath          string
	imageSize           int64
	err                 error
}

func newTracker() *tracker {
	return &tracker{items: make(map[string]itemState)}
}

func (t *tracker) apply(event Event) snapshot {
	if event.ID == "" {
		event.ID = string(event.Phase)
	}
	item, exists := t.items[event.ID]
	if event.Repository != "" {
		t.repository = event.Repository
	}
	if event.OutputPath != "" {
		t.outputPath = event.OutputPath
	}
	if event.Repository != "" || event.OutputPath != "" {
		t.imageSize = event.ImageSize
	}
	if !exists {
		item.isLayer = event.LayerIndex > 0 ||
			strings.Contains(strings.ToLower(event.Message), "layer")
		if item.isLayer {
			t.totalLayers++
		}
	}
	if event.LayerIndex > 0 {
		item.isLayer = true
		item.layerIndex = event.LayerIndex
		item.lastLayerSampleAt = event.At
		item.lastLayerSampleBytes = item.current
	} else if item.layerIndex > 0 {
		item.layerStarted = true
	}
	if event.Total > item.total {
		t.total += event.Total - item.total
		item.total = event.Total
	}
	if event.Completed > item.current {
		t.completed += event.Completed - item.current
		item.current = event.Completed
	}
	if item.layerIndex > 0 &&
		!item.lastLayerSampleAt.IsZero() &&
		event.At.After(item.lastLayerSampleAt) {
		elapsed := event.At.Sub(item.lastLayerSampleAt).Seconds()
		delta := item.current - item.lastLayerSampleBytes
		if elapsed > 0 && delta > 0 {
			instantaneous := float64(delta) / elapsed
			if item.layerBytesPerSecond == 0 {
				item.layerBytesPerSecond = instantaneous
			} else {
				const smoothing = 0.3
				item.layerBytesPerSecond = smoothing*instantaneous +
					(1-smoothing)*item.layerBytesPerSecond
			}
		}
		item.lastLayerSampleAt = event.At
		item.lastLayerSampleBytes = item.current
	}
	if event.Done && !item.done {
		item.done = true
		if item.isLayer && event.Err == nil {
			t.completedLayers++
		}
	}
	item.event = event
	item.event.Completed = item.current
	item.event.Total = item.total
	t.items[event.ID] = item
	if event.Err != nil && t.err == nil {
		t.err = event.Err
	}

	if t.lastSampleAt.IsZero() {
		t.lastSampleAt = event.At
		t.lastSampleCompleted = t.completed
	} else if event.At.After(t.lastSampleAt) {
		elapsed := event.At.Sub(t.lastSampleAt).Seconds()
		delta := t.completed - t.lastSampleCompleted
		if elapsed > 0 && delta > 0 {
			instantaneous := float64(delta) / elapsed
			if t.bytesPerSecond == 0 {
				t.bytesPerSecond = instantaneous
			} else {
				const smoothing = 0.3
				t.bytesPerSecond = smoothing*instantaneous + (1-smoothing)*t.bytesPerSecond
			}
		}
		t.lastSampleAt = event.At
		t.lastSampleCompleted = t.completed
	}
	return t.currentSnapshot()
}

func (t *tracker) currentSnapshot() snapshot {
	current := snapshot{
		completed:       t.completed,
		total:           t.total,
		completedLayers: t.completedLayers,
		totalLayers:     t.totalLayers,
		bytesPerSecond:  t.bytesPerSecond,
		repository:      t.repository,
		outputPath:      t.outputPath,
		imageSize:       t.imageSize,
		err:             t.err,
	}
	if t.total > 0 {
		current.percentageKnown = true
		current.percentage = int(t.completed * 100 / t.total)
		if current.percentage > 100 {
			current.percentage = 100
		}
	}
	if t.bytesPerSecond > 0 && t.total > t.completed {
		current.eta = time.Duration(float64(t.total-t.completed) / t.bytesPerSecond * float64(time.Second))
	}
	for _, item := range t.items {
		if item.isLayer && !item.done {
			current.active = append(current.active, item.event)
		}
		if item.layerIndex <= 0 {
			continue
		}
		status := layerWaiting
		switch {
		case item.event.Err != nil:
			status = layerFailed
		case item.done:
			status = layerDone
		case item.layerStarted || item.current > 0:
			status = layerDownloading
		}
		current.layers = append(current.layers, layerSnapshot{
			event:          item.event,
			index:          item.layerIndex,
			bytesPerSecond: item.layerBytesPerSecond,
			status:         status,
		})
	}
	sort.Slice(current.layers, func(left, right int) bool {
		return current.layers[left].index < current.layers[right].index
	})
	return current
}
