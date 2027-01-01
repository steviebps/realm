package realm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"testing"
	"time"
)

// TestRefreshLog verifies which failures, and recoveries, of loads and streams
// are logged when they follow one another.
func TestRefreshLog(t *testing.T) {
	refused := &statusError{code: 503, status: "503 Service Unavailable"}
	revoked := &statusError{code: 401, status: "401 Unauthorized"}
	down := &url.Error{Op: "Get", URL: "http://realm.test", Err: errors.New("connection refused")}
	type step struct {
		name string
		do   func(l *refreshLog, now time.Time) bool
		log  bool
	}
	load := func(err error, log bool) step {
		return step{fmt.Sprintf("load: %v", err), func(l *refreshLog, now time.Time) bool {
			if err == nil {
				_, log := l.loaded()
				return log
			}
			log, _ := l.loadFailed(now, err)
			return log
		}, log}
	}
	stream := func(err error, log bool) step {
		return step{fmt.Sprintf("stream: %v", err), func(l *refreshLog, now time.Time) bool {
			if err == nil {
				_, log := l.delivered()
				return log
			}
			log, _ := l.streamFailed(now, err)
			return log
		}, log}
	}
	silent := func(log bool) step {
		return step{"a silent stream", func(l *refreshLog, now time.Time) bool {
			l.setStreamOpen(true)
			defer l.setStreamOpen(false)
			return l.streamSilent(now)
		}, log}
	}
	tests := []struct {
		name  string
		steps []step // ten seconds apart
	}{
		{"an outage that cuts an open stream", []step{stream(io.ErrUnexpectedEOF, true), stream(down, false), load(down, false), load(nil, true)}},
		{"a network that goes quiet", []step{stream(errStreamIdle, true), stream(context.DeadlineExceeded, false), load(context.DeadlineExceeded, false)}},
		{"a key refused after another failure", []step{stream(refused, true), stream(revoked, false), load(revoked, true)}},
		{"an outage after a silent stream", []step{silent(true), stream(errStreamIdle, false), load(down, true), stream(down, false)}},
		{"a stream that opens silent after a failure", []step{stream(io.ErrUnexpectedEOF, true), silent(true), silent(false)}},
		{"a server that comes and goes", []step{
			load(refused, true), stream(nil, true),
			stream(refused, true), stream(nil, true),
			stream(refused, false), stream(nil, false),
			load(refused, false), load(nil, false),
		}},
		{"loads that worked while the stream failed", []step{load(nil, false), stream(refused, true), load(nil, false), load(refused, true)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var l refreshLog
			now := time.Now()
			for i, s := range tt.steps {
				if got := s.do(&l, now.Add(time.Duration(i)*10*time.Second)); got != s.log {
					t.Errorf("step %d (%s) logged = %v, want %v", i+1, s.name, got, s.log)
				}
			}
		})
	}
}
