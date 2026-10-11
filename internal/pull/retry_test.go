package pull

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

func TestRetryAfterSeconds(t *testing.T) {
	now := time.Date(2026, 7, 26, 0, 0, 0, 0, time.UTC)
	if got := retryDelay(now, "3", 0); got != 3*time.Second {
		t.Fatalf("delay = %v", got)
	}
}

func TestRetryAfterHTTPDateAndCaps(t *testing.T) {
	now := time.Date(2026, 7, 26, 0, 0, 0, 0, time.UTC)
	header := now.Add(7 * time.Second).Format(http.TimeFormat)
	if got := retryDelay(now, header, 0); got != 7*time.Second {
		t.Fatalf("date delay = %v", got)
	}
	if got := retryDelay(now, "60", 0); got != 30*time.Second {
		t.Fatalf("Retry-After cap = %v", got)
	}
}

func TestRetryDelayFallsBackToBoundedExponential(t *testing.T) {
	now := time.Date(2026, 7, 26, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		attempt int
		want    time.Duration
	}{
		{0, 250 * time.Millisecond},
		{1, 500 * time.Millisecond},
		{2, time.Second},
		{20, 5 * time.Second},
	}
	for _, tt := range tests {
		if got := retryDelay(now, "malformed", tt.attempt); got != tt.want {
			t.Fatalf("attempt %d delay = %v, want %v", tt.attempt, got, tt.want)
		}
	}
}

func TestRetryableHTTPStatuses(t *testing.T) {
	for _, status := range []int{408, 429, 500, 502, 503, 504} {
		if !isRetryableStatus(status) {
			t.Errorf("status %d is not retryable", status)
		}
	}
	for _, status := range []int{400, 401, 403, 404} {
		if isRetryableStatus(status) {
			t.Errorf("status %d is retryable", status)
		}
	}
}

func TestRetryOperationStopsAfterFourAttempts(t *testing.T) {
	var attempts int
	wantErr := errors.New("still unavailable")
	var delays []time.Duration
	_, err := retryOperation(
		context.Background(),
		func(attempt int) (struct{}, retryDecision, error) {
			attempts++
			return struct{}{}, retryDecision{Retry: true}, wantErr
		},
		func(_ context.Context, delay time.Duration) error {
			delays = append(delays, delay)
			return nil
		},
		func(delay time.Duration) time.Duration { return delay },
		time.Now,
	)
	if !errors.Is(err, wantErr) {
		t.Fatalf("error = %v", err)
	}
	if attempts != 4 || len(delays) != 3 {
		t.Fatalf("attempts=%d delays=%d", attempts, len(delays))
	}
}

func TestRetryOperationHonorsContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	wantErr := errors.New("temporary")
	var attempts int
	_, err := retryOperation(
		ctx,
		func(attempt int) (struct{}, retryDecision, error) {
			attempts++
			cancel()
			return struct{}{}, retryDecision{Retry: true}, wantErr
		},
		sleepContext,
		func(delay time.Duration) time.Duration { return delay },
		time.Now,
	)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v", err)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d", attempts)
	}
}

func TestRetryOperationUsesRetryAfterWithoutJitter(t *testing.T) {
	now := time.Date(2026, 7, 26, 0, 0, 0, 0, time.UTC)
	var delay time.Duration
	var attempts int
	_, err := retryOperation(
		context.Background(),
		func(attempt int) (string, retryDecision, error) {
			attempts++
			if attempt == 0 {
				return "", retryDecision{Retry: true, RetryAfter: "3"}, errors.New("rate limited")
			}
			return "ok", retryDecision{}, nil
		},
		func(_ context.Context, got time.Duration) error {
			delay = got
			return nil
		},
		func(got time.Duration) time.Duration { return got + time.Second },
		func() time.Time { return now },
	)
	if err != nil {
		t.Fatal(err)
	}
	if attempts != 2 || delay != 3*time.Second {
		t.Fatalf("attempts=%d delay=%v", attempts, delay)
	}
}
