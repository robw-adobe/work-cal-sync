//go:build darwin

package eventkit

import (
	"testing"
	"time"
)

// TestUnixToTimeZero verifies the "no date" sentinel: a bridge double of 0
// must round-trip to the zero time.Time, which is how the rest of the code
// detects missing EventKit dates.
func TestUnixToTimeZero(t *testing.T) {
	got := unixToTime(0)
	if !got.IsZero() {
		t.Fatalf("unixToTime(0) = %v, want zero time", got)
	}
}

// TestUnixDoubleRoundTrip exercises a few representative instants through
// timeToUnixDouble → unixToTime and confirms the result is within 1µs of
// the original. The 1µs tolerance accounts for float64 precision loss when
// representing modern unix-second values (~1.7e9) plus a nanosecond
// fraction.
func TestUnixDoubleRoundTrip(t *testing.T) {
	cases := []struct {
		name string
		t    time.Time
	}{
		{"epoch+1s", time.Unix(1, 0).UTC()},
		{"recent whole second", time.Date(2024, 5, 15, 12, 30, 45, 0, time.UTC)},
		{"recent with nanos", time.Date(2024, 5, 15, 12, 30, 45, 123_456_789, time.UTC)},
		{"future", time.Date(2030, 1, 1, 0, 0, 0, 500_000_000, time.UTC)},
	}
	const tolerance = time.Microsecond

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := timeToUnixDouble(tc.t)
			got := unixToTime(d)
			diff := got.Sub(tc.t)
			if diff < 0 {
				diff = -diff
			}
			if diff > tolerance {
				t.Fatalf("round-trip drift %v exceeds tolerance %v (in=%v out=%v)",
					diff, tolerance, tc.t, got)
			}
		})
	}
}
