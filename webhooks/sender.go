package webhooks

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/steviebps/realm/helper/logging"
	"github.com/steviebps/realm/internal/panics"
	"github.com/steviebps/realm/internal/retry"
	"github.com/steviebps/realm/pkg/storage"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sync/errgroup"
)

const (
	// maxPaths is the most paths one call holds.
	maxPaths = 500
	// deleteBatch is the most notes deleted in one transaction, well below
	// the changes etcd allows (--max-txn-ops, 128 by default).
	deleteBatch = 50
	// storageTimeout bounds each request to the storage (a delete has
	// storage.UpdateGrace more on some backends). A sender that waited
	// for one that is never answered would make no more calls, and hold up
	// the writes that change the notes it is deleting.
	storageTimeout = 30 * time.Second
	// maxReads is how many notes the sender reads at a time.
	maxReads = 10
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
	// the changes remembered leave out the notes saved before this server
	// started, and those its last run as the sender had read
	s.wakeAll()
	relist := time.NewTicker(s.timing.relist)
	defer relist.Stop()
	reads := retry.NewBackoff(time.Second, time.Minute)
	for ctx.Err() == nil {
		if err := s.refresh(ctx); err != nil {
			s.wakeAll()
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
		case <-relist.C:
			s.wakeAll()
		case <-timer:
		}
	}
}

// refresh reads the notes that changed since it last did.
func (s *sender) refresh(ctx context.Context) (err error) {
	defer panics.Catch(&err)
	paths, all := s.take()
	if all {
		return s.list(ctx)
	}
	return s.readAll(ctx, paths)
}

// readAll takes in the notes stored for paths, and forgets those that are
// gone.
func (s *sender) readAll(ctx context.Context, paths []string) error {
	read := make([]*storage.StorageEntry, len(paths))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(maxReads)
	for i, path := range paths {
		g.Go(func() (err error) {
			defer panics.Catch(&err)
			read[i], err = s.read(gctx, path)
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}
	for i, path := range paths {
		if read[i] == nil {
			delete(s.notes, path)
		} else {
			s.see(path, read[i])
		}
	}
	return nil
}

// read returns the note stored for path, or nil. The change it is about is
// stored by then.
func (s *sender) read(ctx context.Context, path string) (entry *storage.StorageEntry, err error) {
	ctx, cancel := context.WithTimeout(ctx, storageTimeout)
	defer cancel()
	key := noteKey(s.name, path)
	if s.transactional() {
		return storage.GetOptional(ctx, s.store, key)
	}
	// An Update of this storage saves the note, then the chamber, and holds
	// the note's lock until both are: wait for it by taking the lock. A write
	// normally ends well within storageTimeout; if one does not, this read
	// fails, and run reads every note again.
	err = storage.Update(ctx, s.store, []string{key}, func(cur map[string]*storage.StorageEntry) ([]storage.Op, error) {
		entry = cur[key]
		return nil, nil
	})
	return entry, err
}

// transactional reports whether a note and the change it is about are stored
// together.
func (s *sender) transactional() bool {
	_, ok := s.store.(storage.Transactional)
	return ok
}

// list reads every note afresh.
func (s *sender) list(ctx context.Context) error {
	listed := map[string]bool{}
	var changed []string // the notes whose changes may not be stored yet
	for entry, err := range scan(ctx, s.store, notesKey(s.name)) {
		if err != nil {
			return err
		}
		name, path, ok := parseNoteKey(entry.Key)
		if !ok || !s.sends(name, path) {
			continue
		}
		listed[path] = true
		if s.transactional() {
			s.see(path, entry)
		} else if n := s.notes[path]; n == nil || n.value != string(entry.Value) {
			changed = append(changed, path)
		}
	}
	maps.DeleteFunc(s.notes, func(path string, _ *pending) bool { return !listed[path] })
	return s.readAll(ctx, changed)
}

// scan yields the entries at and below prefix, or an error, at the latest
// once the storage has yielded none for storageTimeout: how long a scan takes
// depends on how many there are.
func scan(ctx context.Context, store storage.Storage, prefix string) iter.Seq2[*storage.StorageEntry, error] {
	return func(yield func(*storage.StorageEntry, error) bool) {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		timeout := time.AfterFunc(storageTimeout, cancel)
		defer timeout.Stop()
		for entry, err := range storage.Entries(ctx, store, prefix) {
			timeout.Reset(storageTimeout)
			if !yield(entry, err) {
				return
			}
		}
	}
}

// see takes in the note stored for path.
func (s *sender) see(path string, entry *storage.StorageEntry) {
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
	if json.Unmarshal(entry.Value, &stored) != nil || stored.Time.IsZero() || stored.Time.UTC().Year() > 9999 {
		// not a note realm wrote, which costs a refresh and is then deleted
		// (JSON cannot hold a later year)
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
		logging.Ctx(ctx).InfoCtx(ctx).Str("webhook", s.name).Int("paths", len(b.paths)).Int("failures", n).Msg("webhook call succeeded after earlier failures")
	} else {
		logging.Ctx(ctx).InfoCtx(ctx).Str("webhook", s.name).Int("paths", len(b.paths)).Msg("webhook call succeeded")
	}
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
	size := deleteBatch
	if !s.transactional() {
		// a batch would save no requests, and lock its notes for all of them
		size = 1
	}
	for chunk := range slices.Chunk(settled, size) {
		replaced, err := s.delete(ctx, chunk)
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

// delete deletes notes from the storage, except those that a change has
// replaced since they were read, whose paths it returns.
func (s *sender) delete(ctx context.Context, notes []*pending) (replaced []string, err error) {
	defer panics.Catch(&err)
	ctx, cancel := context.WithTimeout(ctx, storageTimeout)
	defer cancel()
	keys := make([]string, len(notes))
	for i, n := range notes {
		keys[i] = noteKey(s.name, n.path)
	}
	err = storage.Update(ctx, s.store, keys, func(cur map[string]*storage.StorageEntry) ([]storage.Op, error) {
		replaced = nil
		var ops []storage.Op
		for i, n := range notes {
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
	return replaced, err
}

// unreachable returns why http.Client failed to call a URL on host with err,
// without what says where the URL is, which may hold a token even in its
// host, or quotes the answer, which may repeat it.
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
	// net/http puts what it repeats of an answer in quotation marks
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); !ok && strings.Contains(err.Error(), `"`) {
		return errors.New("the website's answer could not be read")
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
			outcome, err, retryAfter = "refused", fmt.Errorf("the website answered %d %s", res.StatusCode, http.StatusText(res.StatusCode)), retry.After(res)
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
