package pull

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	maxRetryAttempts = 4
	baseRetryDelay   = 250 * time.Millisecond
	maxRetryDelay    = 5 * time.Second
	maxRetryAfter    = 30 * time.Second
)

type retryDecision struct {
	Retry      bool
	RetryAfter string
}

type retrySleep func(context.Context, time.Duration) error

func retryDelay(now time.Time, retryAfter string, attempt int) time.Duration {
	if delay, ok := parseRetryAfter(now, retryAfter); ok {
		return delay
	}
	if attempt < 0 {
		attempt = 0
	}
	delay := baseRetryDelay
	for step := 0; step < attempt && delay < maxRetryDelay; step++ {
		delay *= 2
	}
	if delay > maxRetryDelay {
		return maxRetryDelay
	}
	return delay
}

func parseRetryAfter(now time.Time, value string) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		if seconds < 0 {
			return 0, false
		}
		delay := time.Duration(seconds) * time.Second
		if delay > maxRetryAfter {
			delay = maxRetryAfter
		}
		return delay, true
	}
	when, err := http.ParseTime(value)
	if err != nil {
		return 0, false
	}
	delay := when.Sub(now)
	if delay < 0 {
		delay = 0
	}
	if delay > maxRetryAfter {
		delay = maxRetryAfter
	}
	return delay, true
}

func isRetryableStatus(statusCode int) bool {
	switch statusCode {
	case http.StatusRequestTimeout,
		http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

func retryOperation[T any](
	ctx context.Context,
	operation func(attempt int) (T, retryDecision, error),
	sleep retrySleep,
	jitter func(time.Duration) time.Duration,
	now func() time.Time,
) (T, error) {
	var zero T
	for attempt := 0; attempt < maxRetryAttempts; attempt++ {
		value, decision, err := operation(attempt)
		if err == nil {
			return value, nil
		}
		if !decision.Retry || attempt == maxRetryAttempts-1 {
			return zero, err
		}

		delay, fromHeader := parseRetryAfter(now(), decision.RetryAfter)
		if !fromHeader {
			delay = retryDelay(now(), "", attempt)
			if jitter != nil {
				delay = jitter(delay)
				if delay < 0 {
					delay = 0
				}
				if delay > maxRetryDelay {
					delay = maxRetryDelay
				}
			}
		}
		if err := sleep(ctx, delay); err != nil {
			return zero, err
		}
	}
	return zero, context.Canceled
}

func sleepContext(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-timer.C:
		return nil
	}
}
