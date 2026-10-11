package progress

import (
	"fmt"
	"strings"
)

func formatView(current snapshot, width int) string {
	lines := []string{
		"Repository: " + current.repository,
		"Image size: " + formatBytes(current.imageSize),
		fmt.Sprintf(
			"Layers: %d / %d",
			current.completedLayers,
			current.totalLayers,
		),
		"Output: " + current.outputPath,
		"",
		"Layers:",
	}
	for _, layer := range current.layers {
		percentage := "0%"
		if layer.event.Total > 0 {
			value := layer.event.Completed * 100 / layer.event.Total
			if value > 100 {
				value = 100
			}
			percentage = fmt.Sprintf("%d%%", value)
		}
		lines = append(lines, fmt.Sprintf(
			"  %02d  %-12s  %4s  %s / %s  %s  %s",
			layer.index,
			shortID(layer.event.ID),
			percentage,
			formatBytes(layer.event.Completed),
			formatBytes(layer.event.Total),
			formatRate(layer.bytesPerSecond),
			layer.status,
		))
	}
	for index := range lines {
		lines[index] = truncateLine(lines[index], width)
	}
	return strings.Join(lines, "\n")
}

func truncateLine(value string, width int) string {
	if width <= 0 || len(value) <= width {
		return value
	}
	if width <= 3 {
		return strings.Repeat(".", width)
	}
	return value[:width-3] + "..."
}
