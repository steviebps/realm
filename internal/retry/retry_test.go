package retry

import (
	"net/http"
	"testing"
	"time"
)

// TestAfter verifies how a Retry-After header is read.
func TestAfter(t *testing.T) {
	tests := []struct {
		name   string
		status int
		header string
		min    time.Duration
		max    time.Duration
	}{
		{"seconds", 503, "5", 5 * time.Second, 5 * time.Second},
		{"too many requests", 429, "3", 3 * time.Second, 3 * time.Second},
		{"none", 503, "", 0, 0},
		{"negative", 503, "-3", 0, 0},
		{"capped", 503, "999999999999", MaxAfter, MaxAfter},
		{"a date", 503, time.Now().Add(time.Minute).UTC().Format(http.TimeFormat), 55 * time.Second, time.Minute},
		{"a past date", 503, time.Now().Add(-time.Minute).UTC().Format(http.TimeFormat), 0, 0},
		{"garbage", 503, "soon", 0, 0},
		{"another status", 500, "5", 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := &http.Response{StatusCode: tt.status, Header: http.Header{}}
			if tt.header != "" {
				res.Header.Set("Retry-After", tt.header)
			}
			if d := After(res); d < tt.min || d > tt.max {
				t.Errorf("After = %v, want within [%v, %v]", d, tt.min, tt.max)
			}
		})
	}
}

// TestFailureLog verifies which failures, and recoveries, are logged.
func TestFailureLog(t *testing.T) {
	start := time.Now()
	type step struct {
		ok  bool          // a success, else a failure
		at  time.Duration // when a failure happens, after start
		log bool          // whether it is logged
	}
	tests := []struct {
		name  string
		steps []step
	}{
		{"the first of a run, and its end", []step{{at: 0, log: true}, {at: time.Second}, {at: 2 * time.Second}, {ok: true, log: true}}},
		{"again after the interval", []step{{at: 0, log: true}, {at: RepeatLogInterval, log: true}, {at: RepeatLogInterval + time.Second}}},
		{"coming and going", []step{{at: 0, log: true}, {ok: true, log: true}, {at: time.Second}, {ok: true}, {at: RepeatLogInterval, log: true}, {ok: true, log: true}}},
		{"no failures", []step{{ok: true}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var l FailureLog
			for i, s := range tt.steps {
				var logged bool
				if s.ok {
					_, logged = l.OK()
				} else {
					logged, _ = l.Fail(start.Add(s.at))
				}
				if logged != s.log {
					t.Errorf("step %d logged = %v, want %v", i, logged, s.log)
				}
			}
		})
	}
}
