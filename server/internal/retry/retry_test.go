package retry

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func TestIsRetryableStatus(t *testing.T) {
	tests := []struct {
		status int
		want   bool
	}{
		{http.StatusOK, false},
		{http.StatusBadRequest, false},
		{http.StatusUnauthorized, false},
		{http.StatusForbidden, false},
		{http.StatusNotFound, false},
		{http.StatusRequestTimeout, true},
		{http.StatusUnprocessableEntity, false},
		{http.StatusTooManyRequests, true},
		{http.StatusInternalServerError, true},
		{http.StatusNotImplemented, false},
		{http.StatusBadGateway, true},
		{http.StatusServiceUnavailable, true},
		{http.StatusGatewayTimeout, true},
	}
	for _, tt := range tests {
		if got := IsRetryableStatus(tt.status); got != tt.want {
			t.Errorf("IsRetryableStatus(%d) = %v, want %v", tt.status, got, tt.want)
		}
	}
}

func TestBackoffBoundsAndCap(t *testing.T) {
	base := 100 * time.Millisecond
	capDelay := 300 * time.Millisecond

	for i := 0; i < 20; i++ {
		d0 := Backoff(0, base, capDelay)
		if d0 < 75*time.Millisecond || d0 > 125*time.Millisecond {
			t.Fatalf("attempt 0 backoff = %v, want [75ms, 125ms]", d0)
		}
		d5 := Backoff(5, base, capDelay)
		if d5 < 225*time.Millisecond || d5 > 375*time.Millisecond {
			t.Fatalf("capped backoff = %v, want [225ms, 375ms]", d5)
		}
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		val  string
		want time.Duration
	}{
		{"", 0},
		{"0", 0},
		{"-5", 0},
		{"12", 12 * time.Second},
		{"  3 ", 3 * time.Second},
		{now.Add(15 * time.Second).Format(http.TimeFormat), 15 * time.Second},
		{now.Add(-5 * time.Second).Format(http.TimeFormat), 0},
		{"not-a-date", 0},
	}
	for _, tt := range tests {
		if got := ParseRetryAfter(tt.val, now); got != tt.want {
			t.Errorf("ParseRetryAfter(%q) = %v, want %v", tt.val, got, tt.want)
		}
	}
}

func TestSleep(t *testing.T) {
	if !Sleep(context.Background(), time.Millisecond) {
		t.Fatal("Sleep returned false for normal delay")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if Sleep(ctx, 5*time.Second) {
		t.Fatal("Sleep returned true when delay exceeded deadline")
	}
	if time.Since(start) > 30*time.Millisecond {
		t.Fatalf("Sleep should return immediately when delay exceeds deadline, took %v", time.Since(start))
	}

	cctx, ccancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(10 * time.Millisecond)
		ccancel()
	}()
	if Sleep(cctx, 5*time.Second) {
		t.Fatal("Sleep returned true on canceled context")
	}
}
