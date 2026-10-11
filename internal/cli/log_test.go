package cli

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestNewLoggerOnlyEmitsDebugWhenEnabled(t *testing.T) {
	for _, debug := range []bool{false, true} {
		var output bytes.Buffer
		logger := newLogger(&output, debug)
		logger.Debug("diagnostic", slog.String("status", "ok"))
		if strings.Contains(output.String(), "diagnostic") != debug {
			t.Fatalf("debug=%v output=%q", debug, output.String())
		}
	}
}
