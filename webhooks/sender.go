package webhooks

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/steviebps/realm/helper/logging"
	"github.com/steviebps/realm/internal/retry"
	"github.com/steviebps/realm/pkg/storage"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

const (
	// maxPaths is the most paths one call holds.
	maxPaths = 500
	// maxBatch is the most notes one transaction changes, well below the
	// changes etcd allows (--max-txn-ops, 128 by default).
	maxBatch = 50
	// storageTimeout bounds each request to the storage. A sender that waited
	// for one that is never answered would make no more calls, and hold up
	// the writes that change the notes it is deleting.
	storageTimeout = 30 * time.Second
	// maxResponse is how much of a response is read, so that its connection
	// can be used again.
	maxResponse = 64 << 10
)

// pending is a note the sender still has to send.
type pending struct {
	path string
	// value is the note as stored, which tells it from one that replaced it.
	value string
	// saved is when its change was saved, by the clock of the server that
	// saved it.
	saved time.Time
	// seen is when this sender first saw the note, and since when it first
	// saw a note for the path that no call has carried successfully.
	seen, since time.Time
}

// settled reports whether the note has gone settle without being replaced.
func (p *pending) settled(now time.Time, settle time.Duration) bool {
	return now.Sub(p.seen) >= settle
}

// sender makes one webhook's calls, one at a time, while this server is the
// sender.
type sender struct {
	*hook
	store     storage.Storage
	timing    timing
	client    *http.Client
	notes     map[string]*pending // by path
	backoff   *retry.Backoff
	notBefore time.Time // when the wait after a failed call ends

	callFailures, readFailures retry.FailureLog
}

func newSender(w *Webhooks, h *hook) *sender {
	return &sender{
		hook:   h,
		store:  w.chambers.Store(),
		timing: w.timing,
		client: &http.Client{
			Transport: w.transport,
			// a redirect is a failure: following one would send the call
			// where the config does not say
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		notes:   map[string]*pending{},
		backoff: retry.NewBackoff(w.timing.retry, w.timing.maxRetry),
	}
}

func (s *sender) run(ctx context.Context) {
	defer s.report(false, time.Time{})
	// what changed while another server was the sender was not remembered
	s.wakeAll()
	reads := retry.NewBackoff(time.Second, time.Minute)
	for ctx.Err() == nil {
		if err := s.refresh(ctx); err != nil {
			// a sender that was stopped is no failure of the storage
			if ctx.Err() == nil {
				if log, n := s.readFailures.Fail(time.Now()); log {
					logging.Ctx(ctx).ErrorCtx(ctx).Str("webhook", s.name).Err(err).Int("failures", n).Msg("could not read a webhook's notes; trying again")
				}
			}
			retry.Sleep(ctx, reads.Wait())
			continue
		}
		reads.Reset()
		if n, reported := s.readFailures.OK(); reported {
			logging.Ctx(ctx).InfoCtx(ctx).Str("webhook", s.name).Int("failures", n).Msg("read a webhook's notes after earlier failures")
		}
		s.report(true, s.oldestNote())

		at, any := s.due()
		wait := time.Until(at)
		if any && wait <= 0 {
			s.call(ctx)
			continue
		}
		var timer <-chan time.Time
		if any {
			timer = time.After(wait)
		}
		select {
		case <-ctx.Done():
		case <-s.signal:
		case <-timer:
		}
	}
}

// refresh reads the notes that changed since it last did.
func (s *sender) refresh(ctx context.Context) error {
	return s.drain(func(path string) error {
		entry, err := s.read(ctx, path)
		if err != nil {
			return err
		}
		if entry == nil {
			delete(s.notes, path)
		} else {
			s.see(path, entry)
		}
		return nil
	}, func() error { return s.list(ctx) })
}

// read returns the note stored for path, or nil.
func (s *sender) read(ctx context.Context, path string) (*storage.StorageEntry, error) {
	ctx, cancel := context.WithTimeout(ctx, storageTimeout)
	defer cancel()
	return storage.GetOptional(ctx, s.store, noteKey(s.name, path))
}

// withIdleTimeout yields what read does, canceling its context once it has
// waited storageTimeout for the next: how long them all take depends on how
// many there are.
func withIdleTimeout[T any](ctx context.Context, read func(context.Context) iter.Seq2[T, error]) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		timeout := time.AfterFunc(storageTimeout, cancel)
		defer timeout.Stop()
		for v, err := range read(ctx) {
			if !yield(v, err) {
				return
			}
			timeout.Reset(storageTimeout)
		}
	}
}

// list reads every note afresh.
func (s *sender) list(ctx context.Context) error {
	stored := map[string]bool{}
	for entry, err := range withIdleTimeout(ctx, func(ctx context.Context) iter.Seq2[*storage.StorageEntry, error] {
		return storage.Entries(ctx, s.store, notesKey(s.name))
	}) {
		if err != nil {
			return err
		}
		if _, path, ok := parseNoteKey(entry.Key); ok {
			stored[path] = true
			s.see(path, entry)
		}
	}
	for p := range s.notes {
		if !stored[p] {
			delete(s.notes, p)
		}
	}
	return nil
}

// see takes in the note stored for path.
func (s *sender) see(path string, entry *storage.StorageEntry) {
	// A note the webhook would not hear of is left alone: a replica that has
	// a newer config than this one's may have saved it.
	if !s.hears(path, true) {
		return
	}
	n, now := s.notes[path], time.Now()
	if n == nil {
		n = &pending{path: path, since: now}
		s.notes[path] = n
	}
	if n.value == string(entry.Value) {
		return
	}
	n.value, n.seen = string(entry.Value), now
	var stored note
	if json.Unmarshal(entry.Value, &stored) != nil || stored.Time.IsZero() {
		// not a note realm wrote, which costs a refresh and is then deleted
		stored.Time = now
	}
	n.saved = stored.Time
}

func (s *sender) oldestNote() time.Time {
	var oldest time.Time
	for _, n := range s.notes {
		if oldest.IsZero() || n.since.Before(oldest) {
			oldest = n.since
		}
	}
	return oldest
}

// due returns when to make the next call: once every note has settled, so
// that a burst of changes shares a call, or maxDelay after the oldest was
// first seen, so that changes without pause cannot hold it back; and not
// before the wait after a failure ends. ok is false when there are no notes.
func (s *sender) due() (at time.Time, ok bool) {
	if len(s.notes) == 0 {
		return time.Time{}, false
	}
	var last time.Time
	for _, n := range s.notes {
		if n.seen.After(last) {
			last = n.seen
		}
	}
	at = last.Add(s.timing.settle)
	if limit := s.oldestNote().Add(s.timing.maxDelay); limit.Before(at) {
		at = limit
	}
	if at.Before(s.notBefore) {
		at = s.notBefore
	}
	return at, true
}

// ready returns the notes a call made at now may carry, sorted by path: those
// that have settled, or have waited maxDelay to.
func (s *sender) ready(now time.Time) []*pending {
	var notes []*pending
	for _, n := range s.notes {
		if n.settled(now, s.timing.settle) || now.Sub(n.since) >= s.timing.maxDelay {
			notes = append(notes, n)
		}
	}
	slices.SortFunc(notes, func(a, b *pending) int { return strings.Compare(a.path, b.path) })
	return notes
}

// call makes one call. When it succeeds, it deletes the settled notes the
// call carried; when it fails, it sets when to call again.
func (s *sender) call(ctx context.Context) {
	now := time.Now()
	b := newBatch(s.ready(now), maxPaths, s.sent)
	retryAfter, err := s.post(ctx, b, now)
	if err == nil {
		if err = s.finish(ctx, b, now); err != nil {
			err = fmt.Errorf("the website answered, but realm could not delete the notes of the call: %w", err)
		}
	}
	if ctx.Err() != nil {
		return // abandoned: the notes stay for the next sender
	}
	if err != nil {
		wait := max(s.backoff.Wait(), retryAfter)
		s.notBefore = time.Now().Add(wait)
		if log, n := s.callFailures.Fail(time.Now()); log {
			logging.Ctx(ctx).WarnCtx(ctx).Str("webhook", s.name).Err(err).Int("failures", n).Dur("retry_in", wait).Msg("webhook call failed; calling again until one succeeds")
		}
		return
	}
	s.backoff.Reset()
	if n, reported := s.callFailures.OK(); reported {
		logging.Ctx(ctx).InfoCtx(ctx).Str("webhook", s.name).Int("failures", n).Msg("webhook call succeeded after earlier failures")
	}
}

// batchSize is how many notes to change in one storage.Update.
func batchSize(s storage.Storage) int {
	if _, ok := s.(storage.Transactional); !ok {
		// more would save no requests, and lock the notes for all of them
		return 1
	}
	return maxBatch
}

// finish deletes the notes that b, a call that succeeded, carried at now,
// except each that had not settled then or that a change has replaced since.
func (s *sender) finish(ctx context.Context, b batch, now time.Time) error {
	var settled []*pending
	for _, n := range b.notes {
		if n.settled(now, s.timing.settle) {
			settled = append(settled, n)
		} else {
			// sent again once it settles: the website may have refreshed
			// before its SDK had the change
			n.since = time.Now()
		}
	}
	for chunk := range slices.Chunk(settled, batchSize(s.store)) {
		keys := make([]string, len(chunk))
		for i, n := range chunk {
			keys[i] = noteKey(s.name, n.path)
		}
		var replaced []string
		updateCtx, cancel := context.WithTimeout(ctx, storageTimeout)
		err := storage.Update(updateCtx, s.store, keys, func(cur map[string]*storage.StorageEntry) ([]storage.Op, error) {
			replaced = nil
			var ops []storage.Op
			for i, n := range chunk {
				switch entry := cur[keys[i]]; {
				case entry == nil: // another sender deleted it
				case string(entry.Value) == n.value:
					ops = append(ops, storage.Op{Key: keys[i]})
				default:
					replaced = append(replaced, n.path)
				}
			}
			return ops, nil
		})
		cancel()
		if err != nil {
			return err
		}
		for _, n := range chunk {
			delete(s.notes, n.path)
		}
		for _, p := range replaced {
			s.wake(p)
		}
	}
	return nil
}

// unreachable returns why http.Client failed to call a URL on host with err,
// without what says where the URL is, which may hold a token even in its
// host.
func unreachable(err error, host string) error {
	if e, ok := errors.AsType[*url.Error](err); ok {
		err = e.Err
	}
	if e, ok := errors.AsType[*net.DNSError](err); ok {
		return errors.New("the website's host could not be looked up: " + e.Err)
	}
	if _, ok := errors.AsType[x509.HostnameError](err); ok {
		return errors.New("the website's certificate is for another host")
	}
	if e, ok := errors.AsType[*net.OpError](err); ok {
		err = fmt.Errorf("%s: %w", e.Op, e.Err)
	}
	if strings.Contains(strings.ToLower(err.Error()), strings.ToLower(host)) {
		return errors.New("the website could not be reached")
	}
	return err
}

// post calls the webhook for b. A failure's retryAfter is how long the
// website asked realm to wait. Its errors do not hold the URL.
func (s *sender) post(ctx context.Context, b batch, now time.Time) (retryAfter time.Duration, err error) {
	ctx, span := otel.Tracer("github.com/steviebps/realm").Start(ctx, "webhook call", trace.WithAttributes(attribute.String("realm.webhook", s.name), attribute.Int("realm.webhook.paths", len(b.paths))))
	defer span.End()
	ctx, cancel := context.WithTimeout(ctx, s.timing.call)
	defer cancel()

	body, err := json.Marshal(b.message())
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url, bytes.NewReader(body))
	if err != nil {
		return 0, errors.New("the URL does not make a request") // err would hold it
	}
	id := b.id(now, s.timing.settle)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "realm-webhooks")
	req.Header.Set("webhook-id", id)
	req.Header.Set("webhook-timestamp", strconv.FormatInt(now.Unix(), 10))
	req.Header.Set("webhook-signature", sign(s.keys, id, now, body))

	outcome := "ok"
	res, err := s.client.Do(req)
	if err != nil {
		outcome = "unreachable"
		err = unreachable(err, req.URL.Hostname())
		if ctx.Err() == context.DeadlineExceeded {
			err = fmt.Errorf("the website did not answer within %v", s.timing.call)
		}
	} else {
		_, _ = io.CopyN(io.Discard, res.Body, maxResponse) // only for the connection's sake
		res.Body.Close()
		if res.StatusCode < 200 || res.StatusCode > 299 {
			outcome, err, retryAfter = "refused", errors.New("the website answered "+res.Status), retry.After(res)
		}
	}
	if err != nil {
		span.SetStatus(codes.Error, err.Error())
	}
	if ctx.Err() != context.Canceled {
		calls.Add(ctx, 1, metric.WithAttributes(attribute.String("webhook", s.name), attribute.String("outcome", outcome)))
	}
	return retryAfter, err
}
