package progress

import (
	"io"
	"sync"
	"time"
)

const (
	renderInterval       = 100 * time.Millisecond
	enterAlternateScreen = "\x1b[?1049h"
	leaveAlternateScreen = "\x1b[?1049l"
	hideCursor           = "\x1b[?25l"
	showCursor           = "\x1b[?25h"
	cursorHome           = "\x1b[H"
	clearScreen          = "\x1b[2J"
)

type terminalObserver struct {
	mu         sync.Mutex
	writer     io.Writer
	width      int
	tracker    *tracker
	lastRender time.Time
	started    bool
	closed     bool
	err        error
}

func NewTerminal(writer io.Writer, width, _ int) Observer {
	if width <= 0 {
		width = 80
	}
	return &terminalObserver{
		writer:  writer,
		width:   width,
		tracker: newTracker(),
	}
}

func (o *terminalObserver) Observe(event Event) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed || o.err != nil {
		return
	}
	current := o.tracker.apply(event)
	headerReady := event.LayerIndex == 0 && event.Repository != ""
	if !o.started && !headerReady {
		return
	}
	urgent := event.Done || event.Err != nil ||
		headerReady
	if !urgent && !o.lastRender.IsZero() &&
		event.At.Sub(o.lastRender) < renderInterval {
		return
	}
	o.render(current)
	o.lastRender = event.At
}

func (o *terminalObserver) Close() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed {
		return o.err
	}
	o.closed = true
	if !o.started {
		return o.err
	}

	current := o.tracker.currentSnapshot()
	finalView := formatView(current, o.width)
	if o.err == nil {
		o.write(cursorHome + clearScreen + finalView)
	}
	o.write(showCursor + leaveAlternateScreen)
	o.write(finalView + "\n")
	return o.err
}

func (o *terminalObserver) render(current snapshot) {
	if !o.started {
		o.started = true
		o.write(enterAlternateScreen + hideCursor)
		if o.err != nil {
			return
		}
	}
	o.write(cursorHome + clearScreen + formatView(current, o.width))
}

func (o *terminalObserver) write(value string) {
	if _, err := io.WriteString(o.writer, value); err != nil && o.err == nil {
		o.err = err
	}
}
