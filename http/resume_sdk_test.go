package http

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/steviebps/realm/client"
	realm "github.com/steviebps/realm/pkg"
)

// breakable is a client's transport whose event streams a test breaks.
type breakable struct {
	http.RoundTripper

	mu sync.Mutex
	// cancel breaks the last stream opened.
	cancel context.CancelFunc
	// limit returns how many bytes of the next stream arrive before it breaks;
	// a nil one breaks none.
	limit func() int
}

func (b *breakable) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Query().Get("watch") == "" {
		return b.RoundTripper.RoundTrip(req)
	}
	ctx, cancel := context.WithCancel(req.Context())
	b.mu.Lock()
	b.cancel = cancel
	limit := b.limit
	b.mu.Unlock()
	res, err := b.RoundTripper.RoundTrip(req.WithContext(ctx))
	if err != nil {
		cancel()
		return nil, err
	}
	if limit != nil {
		res.Body = struct {
			io.Reader
			io.Closer
		}{io.LimitReader(res.Body, int64(limit())), res.Body}
	}
	return res, nil
}

// breakNow breaks the open stream, if any.
func (b *breakable) breakNow() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cancel != nil {
		b.cancel()
	}
}

// breakAfter has the streams opened from now on break after limit bytes each.
func (b *breakable) breakAfter(limit func() int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.limit = limit
}

// contextFor returns the context of a request that a template of placeholders
// named level0, level1, and so on, below root, resolves to path, or to the
// nearest chamber above it.
func contextFor(rlm *realm.Realm, root, path string) context.Context {
	attributes := map[string]string{}
	for i, name := range strings.Split(strings.Trim(strings.TrimPrefix(path, root), "/"), "/") {
		attributes[fmt.Sprint("level", i)] = name
	}
	return rlm.NewContextWithEvaluation(context.Background(), realm.EvaluationContext{Attributes: attributes})
}

// served describes, as subtreeView.describe does, the view rlm serves with
// ctx.
func served(ctx context.Context, rlm *realm.Realm) string {
	var flags []string
	if v, err := rlm.Bool(ctx, "beta", false); err == nil {
		flags = append(flags, fmt.Sprint("beta:", v))
	}
	if v, err := rlm.Float64(ctx, "limit", 0); err == nil {
		flags = append(flags, fmt.Sprint("limit:", v))
	}
	if v, err := rlm.String(ctx, "theme", ""); err == nil {
		flags = append(flags, fmt.Sprint("theme:", v))
	}
	return rlm.ChamberPath(ctx) + "={" + strings.Join(flags, " ") + "}"
}

// TestSDKResumesRandomly has the Go SDK follow a subtree while what
// TestResumeRandomly does happens to its storage, and its streams break at
// any byte. Whenever it has had time to catch up, it must serve what a read
// returns; and it must never go back to values older than those it served.
func TestSDKResumesRandomly(t *testing.T) {
	const seeds, steps = 5, 200
	old := maxDirtyPaths
	maxDirtyPaths = 4
	t.Cleanup(func() { maxDirtyPaths = old })
	before := resumes(t)
	for seed := range uint64(seeds) {
		t.Run(fmt.Sprint("seed ", seed), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rnd := rand.New(rand.NewPCG(seed, 1))
				root := []string{"/prod/tenants/", "/"}[seed%2]
				s := newHistoryStore(t)
				direct := serveHistory(t, s, nil)
				conn := &breakable{RoundTripper: direct.Transport}
				c, err := client.NewHttpClient(&client.HttpClientConfig{Address: "http://realm.test", Transport: conn})
				if err != nil {
					t.Fatal(err)
				}
				rlm, err := realm.NewRealm(realm.WithHttpClient(c), realm.WithPathTemplate(root+"{level0}/{level1}/{level2}/{level3}/{level4}/"),
					realm.WithPollingInterval(10*time.Second), realm.WithLogger(zerolog.Nop()))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(rlm.Stop)

				// check compares what the SDK serves with a read, once it has had
				// the time to catch up.
				check := func(step int) {
					t.Helper()
					s.release(false)
					conn.breakAfter(nil)
					time.Sleep(2 * time.Minute)
					resp, err := direct.Get("http://realm.test/v1/chambers" + root + "?subtree=true")
					if err != nil {
						t.Fatal(err)
					}
					views, _ := decodeSubtree(t, resp)
					for _, path := range shaken {
						if !strings.HasPrefix(path, root) {
							continue
						}
						want := ""
						for _, v := range views { // parents first
							if strings.HasPrefix(path, v.Path) {
								want = v.describe()
							}
						}
						if got := served(contextFor(rlm, root, path), rlm); got != want {
							t.Fatalf("step %d: %s is served %s, want %s", step, path, got, want)
						}
					}
				}

				if err := rlm.Start(); err != nil {
					t.Fatal(err)
				}
				written, last := 0, 0.0
				for step := range steps {
					switch n := rnd.IntN(100); {
					case n < 60:
						s.shake(t, rnd)
					case n < 70:
						written++
						mustPutRaw(t, s, "/prod/tenants/count/", fmt.Sprintf(`{"rules":{"count":{"type":"number","value":%d}}}`, written))
					case n < 80:
						conn.breakNow()
					case n < 84:
						size := 1 + rnd.IntN(2000)
						conn.breakAfter(func() int { return size })
					case n < 88:
						conn.breakAfter(nil)
					case n < 90:
						// The SDK must reconnect before the storage has passed the
						// position it holds (see "After a restore" in
						// docs/design/subtree.md).
						s.restore(t, rnd)
						conn.breakNow()
						check(step)
					case n < 91:
						s.release(false) // or the SDK asks in vain all that time
						time.Sleep(DefaultResumeStreamsFor)
					case n < 96:
						check(step)
					default:
						time.Sleep(time.Duration(rnd.IntN(60)) * time.Second)
					}
					time.Sleep(time.Duration(rnd.IntN(3000)) * time.Millisecond)
					synctest.Wait()
					count, _ := rlm.Float64(contextFor(rlm, root, "/prod/tenants/count/"), "count", 0)
					if count < last {
						t.Fatalf("step %d: the count went back from %v to %v", step, last, count)
					}
					last = count
				}
				check(steps)
			})
		})
	}
	after := resumes(t)
	for _, outcome := range []resumeOutcome{outcomeResumed, outcomeBehind, outcomeExpired, outcomeAhead, outcomeHistoryGone, outcomeTooManyChanges, outcomeRootChanged} {
		if after[outcome] == before[outcome] {
			t.Errorf("no stream had the outcome %s: the test does not reach it", outcome)
		}
	}
}
