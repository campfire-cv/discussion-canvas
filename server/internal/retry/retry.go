// Package retry provides shared backoff, Retry-After parsing, and HTTP status
// classification helpers for retrying transient upstream API failures.
package retry

import (
	"context"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// IsRetryableStatus reports whether an HTTP status code represents a transient
// upstream failure that is safe to retry.
func IsRetryableStatus(status int) bool {
	if status == http.StatusRequestTimeout || status == http.StatusTooManyRequests {
		return true
	}
	return status >= 500 && status <= 599 && status != http.StatusNotImplemented
}

// Backoff returns an exponential backoff duration for the given zero-based
// retry attempt with +/- 25% jitter, optionally capped at maxDelay.
func Backoff(attempt int, base, maxDelay time.Duration) time.Duration {
	if base <= 0 {
		base = 250 * time.Millisecond
	}
	if attempt < 0 {
		attempt = 0
	}
	d := base
	for i := 0; i < attempt; i++ {
		if maxDelay > 0 && d >= maxDelay {
			d = maxDelay
			break
		}
		d *= 2
	}
	if maxDelay > 0 && d > maxDelay {
		d = maxDelay
	}
	// +/- 25% jitter.
	factor := 0.75 + rand.Float64()*0.5
	return time.Duration(float64(d) * factor)
}

// ParseRetryAfter parses an HTTP Retry-After header value (either integer
// seconds or an HTTP-date) relative to now. Returns 0 when absent, invalid, or
// not in the future.
func ParseRetryAfter(val string, now time.Time) time.Duration {
	val = strings.TrimSpace(val)
	if val == "" {
		return 0
	}
	if secs, err := strconv.Atoi(val); err == nil {
		if secs <= 0 {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	if when, err := http.ParseTime(val); err == nil {
		if d := when.Sub(now); d > 0 {
			return d
		}
	}
	return 0
}

// Sleep waits for delay or until ctx is done. It returns false immediately if
// ctx already has a deadline with remaining time <= delay, or if ctx is done
// before delay elapses.
func Sleep(ctx context.Context, delay time.Duration) bool {
	if ctx.Err() != nil {
		return false
	}
	if delay <= 0 {
		return true
	}
	if deadline, ok := ctx.Deadline(); ok {
		if time.Until(deadline) <= delay {
			return false
		}
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}
