package progress

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

type lineObserver struct {
	mu      sync.Mutex
	writer  io.Writer
	tracker *tracker
	closed  bool
	err     error
}

func NewLine(writer io.Writer) Observer {
	return &lineObserver{
		writer:  writer,
		tracker: newTracker(),
	}
}

func (o *lineObserver) Observe(event Event) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed || o.err != nil {
		return
	}
	current := o.tracker.apply(event)
	completed := formatBytes(event.Completed)
	total := "unknown"
	if event.Total > 0 {
		total = formatBytes(event.Total)
	}
	rate := formatRate(current.bytesPerSecond)
	status := safeEventStatus(event.Message)
	if status != "" {
		status = " " + status
	}
	_, o.err = fmt.Fprintf(
		o.writer,
		"%s id=%s %s/%s rate=%s%s\n",
		event.Phase,
		shortID(event.ID),
		completed,
		total,
		rate,
		status,
	)
}

func (o *lineObserver) Close() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return o.err
	}
	o.closed = true
	return o.err
}

func shortID(value string) string {
	if index := strings.LastIndexByte(value, ':'); index >= 0 {
		value = value[index+1:]
	}
	if len(value) > 12 {
		return value[:12]
	}
	return value
}

func safeEventStatus(message string) string {
	var statuses []string
	for _, field := range strings.Fields(message) {
		lower := strings.ToLower(field)
		for _, prefix := range []string{"cache_hit=", "resumed=", "attempt=", "status="} {
			if strings.HasPrefix(lower, prefix) {
				statuses = append(statuses, lower)
				break
			}
		}
	}
	return strings.Join(statuses, " ")
}

func formatRate(value float64) string {
	if value <= 0 {
		return "0 B/s"
	}
	return formatBytes(int64(value)) + "/s"
}

func formatBytes(value int64) string {
	const (
		kib = int64(1 << 10)
		mib = int64(1 << 20)
		gib = int64(1 << 30)
	)
	switch {
	case value >= gib:
		return fmt.Sprintf("%.1f GiB", float64(value)/float64(gib))
	case value >= mib:
		return fmt.Sprintf("%.1f MiB", float64(value)/float64(mib))
	case value >= kib:
		return fmt.Sprintf("%.1f KiB", float64(value)/float64(kib))
	default:
		return fmt.Sprintf("%d B", value)
	}
}

func formatDuration(value time.Duration) string {
	if value <= 0 {
		return "--"
	}
	if value < time.Minute {
		return value.Round(time.Second).String()
	}
	return value.Round(time.Minute).String()
}
