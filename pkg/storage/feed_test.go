package storage

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// fakeSession is a feedSession whose runs a test scripts: each run calls
// step with its number (from 0), and returns step's error.
type fakeSession struct {
	mu     sync.Mutex
	starts []time.Time
	step   func(ctx context.Context, n int, w *feedWatch) error
	// w is its Watch, set by start.
	w *feedWatch
}

// start is the start function to give changeFeed.watch.
func (s *fakeSession) start(_ context.Context, w *feedWatch) feedSession {
	s.w = w
	return s
}

func (s *fakeSession) run(ctx context.Context) error {
	s.mu.Lock()
	n := len(s.starts)
	s.starts = append(s.starts, time.Now())
	s.mu.Unlock()
	return s.step(ctx, n, s.w)
}

func (s *fakeSession) runs() []time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]time.Time(nil), s.starts...)
}

func testFeed(t *testing.T, retry, maxRetry, stale time.Duration) *changeFeed {
	t.Helper()
	f := newChangeFeed(feedConfig{name: "test", retry: &retry, maxRetry: &maxRetry, staleAfter: &stale})
	t.Cleanup(func() { _ = f.close(func() error { return nil }) })
	return f
}

// TestChangeFeedRestartsWithBackoff checks that a session that fails is run
// again, after a wait that doubles up to the maximum, and that what each run
// sends reaches the Watch.
func TestChangeFeedRestartsWithBackoff(t *testing.T) {
	f := testFeed(t, 20*time.Millisecond, 80*time.Millisecond, time.Minute)
	sess := &fakeSession{step: func(ctx context.Context, n int, w *feedWatch) error {
		if err := w.send(ctx, Revision{Rev: uint64(n), Missed: true}); err != nil {
			return err
		}
		if n == 5 {
			<-ctx.Done()
			return ctx.Err()
		}
		return errors.New("connection lost")
	}}
	ctx, cancel := context.WithCancel(context.Background())
	out := f.watch(ctx, sess.start)

	for want := range uint64(6) {
		select {
		case c := <-out:
			if c.Rev != want {
				t.Fatalf("change %d = %+v", want, c)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("change %d never arrived", want)
		}
	}
	starts := sess.runs()
	// waits before runs 1..5: 20, 40, 80, 80, 80 ms
	for i, want := range []time.Duration{20, 40, 80, 80, 80} {
		if gap := starts[i+1].Sub(starts[i]); gap < want*time.Millisecond {
			t.Errorf("wait before run %d = %v, want at least %v", i+1, gap, want*time.Millisecond)
		}
	}
	cancel()
	select {
	case _, open := <-out:
		if open {
			t.Error("a change after the Watch was canceled")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the Watch's channel was not closed after it was canceled")
	}
}

// TestChangeFeedBackoffStartsOverAfterAHeldSession checks that a session
// that held longer than the maximum wait resets the backoff.
func TestChangeFeedBackoffStartsOverAfterAHeldSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const first, maxWait, held = 30 * time.Millisecond, 60 * time.Millisecond, 100 * time.Millisecond
		f := testFeed(t, first, maxWait, time.Minute)
		sess := &fakeSession{step: func(ctx context.Context, n int, _ *feedWatch) error {
			switch {
			case n == 2:
				time.Sleep(held) // longer than the maximum wait
			case n >= 4:
				<-ctx.Done()
				return ctx.Err()
			}
			return errors.New("ended")
		}}
		_ = f.watch(context.Background(), sess.start)
		time.Sleep(time.Second)
		starts := sess.runs()
		if len(starts) != 5 {
			t.Fatalf("%d runs in a second, want 5", len(starts))
		}
		// the wait had grown to the maximum before the held run (2)
		if gap := starts[3].Sub(starts[2].Add(held)); gap != first {
			t.Errorf("wait after a held session = %v, want the first wait again (%v)", gap, first)
		}
	})
}

// TestChangeFeedHealth checks that Health fails while a Watch has not caught
// up within staleAfter, and recovers once it does. It runs on synctest's
// clock: on the host's, a slow machine can delay a check past staleAfter, so
// that it sees a feed that has just caught up as stale again.
func TestChangeFeedHealth(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const stale = 50 * time.Millisecond
		f := testFeed(t, 10*time.Millisecond, 10*time.Millisecond, stale)
		if err := f.health(); err != nil {
			t.Fatalf("Health without a Watch = %v", err)
		}
		catchUp := make(chan struct{})
		sess := &fakeSession{step: func(ctx context.Context, _ int, w *feedWatch) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-catchUp:
			}
			w.caughtUp()
			<-ctx.Done()
			return ctx.Err()
		}}
		_ = f.watch(context.Background(), sess.start)
		time.Sleep(stale - time.Millisecond)
		if err := f.health(); err != nil {
			t.Fatalf("Health of a Watch started %v ago = %v", stale-time.Millisecond, err)
		}
		time.Sleep(2 * time.Millisecond)
		if f.health() == nil {
			t.Fatalf("Health passes for a Watch that has not caught up in %v", stale+time.Millisecond)
		}
		close(catchUp)
		synctest.Wait() // until the session has caught up
		if err := f.health(); err != nil {
			t.Fatalf("Health of a Watch that has just caught up = %v", err)
		}
	})
}

// TestChangeFeedClose checks that close stops every Watch, waits for them,
// and releases the backend once however often it is called.
func TestChangeFeedClose(t *testing.T) {
	retry := 10 * time.Millisecond
	f := newChangeFeed(feedConfig{name: "test", retry: &retry, maxRetry: &retry, staleAfter: &retry})
	running, ended := make(chan struct{}), make(chan struct{})
	sess := &fakeSession{step: func(ctx context.Context, _ int, _ *feedWatch) error {
		close(running)
		<-ctx.Done()
		close(ended)
		return ctx.Err()
	}}
	out := f.watch(context.Background(), sess.start)
	<-running

	releases := 0
	release := func() error {
		select {
		case <-ended:
		default:
			t.Error("released before the Watch ended")
		}
		releases++
		return errors.New("released")
	}
	if err := f.close(release); err == nil || err.Error() != "released" {
		t.Errorf("close = %v, want release's error", err)
	}
	if err := f.close(release); err != nil || releases != 1 {
		t.Errorf("a second close = %v after %d releases, want nil after 1", err, releases)
	}
	if _, open := <-out; open {
		t.Error("the Watch's channel is open after close")
	}
	if _, ok := f.age(); ok {
		t.Error("a Watch is still registered after close")
	}
}

// metricReader returns a reader of the global meter provider, which its
// first call installs. The instruments the package creates at init move to
// the first provider a process installs and stay there, so every test here
// that collects metrics must share this one.
var metricReader = sync.OnceValue(func() *sdkmetric.ManualReader {
	reader := sdkmetric.NewManualReader()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	return reader
})

// collectGauge returns the value of the gauge name, which has no attributes,
// and whether it was reported at all.
func collectGauge(t *testing.T, reader *sdkmetric.ManualReader, name string) (value float64, ok bool) {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			gauge, isGauge := m.Data.(metricdata.Gauge[float64])
			if !isGauge || len(gauge.DataPoints) != 1 {
				t.Fatalf("%s = %+v, want one float64 gauge point", name, m.Data)
			}
			return gauge.DataPoints[0].Value, true
		}
	}
	return 0, false
}

// TestChangeFeedAgeMetric checks that each backend's feed age is reported by
// a feed created after the meter provider is installed, as the server does
// it, while a Watch runs.
func TestChangeFeedAgeMetric(t *testing.T) {
	reader := metricReader()
	for name, gauge := range map[string]metric.Float64ObservableGauge{
		"realm.postgres.feed.age": feedAgeGauge,
		"realm.etcd.feed.age":     etcdFeedAgeGauge,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				wait := time.Minute
				f := newChangeFeed(feedConfig{name: "test", retry: &wait, maxRetry: &wait, staleAfter: &wait, age: gauge})
				closeFeed := func() { _ = f.close(func() error { return nil }) }
				t.Cleanup(closeFeed)
				if age, ok := collectGauge(t, reader, name); ok {
					t.Errorf("age without a Watch = %vs, want none", age)
				}

				sess := &fakeSession{step: func(ctx context.Context, _ int, _ *feedWatch) error {
					<-ctx.Done()
					return ctx.Err()
				}}
				_ = f.watch(t.Context(), sess.start)
				time.Sleep(3 * time.Second)
				if age, ok := collectGauge(t, reader, name); !ok || age != 3 {
					t.Errorf("age 3s after the Watch started = %vs (reported: %v), want 3s", age, ok)
				}

				closeFeed()
				if age, ok := collectGauge(t, reader, name); ok {
					t.Errorf("age after close = %vs, want none", age)
				}
			})
		})
	}
}

// TestSharedBackendsReportFeedAge checks that a real backend opened after
// the meter provider is installed reports its feed's age.
func TestSharedBackendsReportFeedAge(t *testing.T) {
	reader := metricReader()
	for name, prepare := range sharedBackends() {
		t.Run(name, func(t *testing.T) {
			_ = prepare(t)().(Watchable).Watch(t.Context())
			metricName := "realm." + name + ".feed.age"
			if _, ok := collectGauge(t, reader, metricName); !ok {
				t.Errorf("%s was not reported while a Watch runs", metricName)
			}
		})
	}
}
