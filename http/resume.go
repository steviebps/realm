package http

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/steviebps/realm/helper/logging"
	"github.com/steviebps/realm/pkg/storage"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// DefaultResumeStreamsFor is how long clients resume subtree streams before
// they are sent every view again, by default (see
// [HandlerConfig.ResumeStreamsFor]).
const DefaultResumeStreamsFor = 6 * time.Hour

// resumeWait is how long a stream that asks to resume waits for this server
// to hear of every change the storage holds.
const resumeWait = 3 * time.Second

// positionFormat starts every position. A change to what the rest holds, or
// means, takes another.
const positionFormat = "1"

// position is how far through the storage's changes a client's views of a
// subtree are complete (see docs/design/subtree.md).
type position struct {
	// rev is the storage revision up to which the views reflect every change.
	rev uint64
	// full is when the client was last sent every view, in Unix seconds.
	full int64
	// views identifies which views they are (see positions.views).
	views string
}

// String returns p as clients are given it, and send it back.
func (p position) String() string {
	return fmt.Sprintf("%s.%d.%d.%s", positionFormat, p.rev, p.full, p.views)
}

// parsePosition returns the position that String returns as s; ok is false
// when there is none.
func parsePosition(s string) (p position, ok bool) {
	parts := strings.Split(s, ".")
	if len(parts) != 4 {
		return position{}, false
	}
	rev, revErr := strconv.ParseUint(parts[1], 10, 64)
	full, fullErr := strconv.ParseInt(parts[2], 10, 64)
	p = position{rev: rev, full: full, views: parts[3]}
	return p, revErr == nil && fullErr == nil && p.String() == s
}

// positions gives clients their positions, and reads those they send back. A
// nil *positions gives none: this server does not resume streams.
type positions struct {
	// history tells what changed after a position.
	history storage.Resumable
	// maxAge is how long a client may go without being sent every view.
	maxAge time.Duration
	// version and inheritable are how this server builds views. Those of a
	// server that differs in either may differ.
	version     string
	inheritable bool
}

// newPositions returns the positions of the server hc configures, or nil when
// its streams do not resume: its storage keeps no history of its changes, or
// hc turns resuming off.
func newPositions(hc HandlerConfig) *positions {
	history, ok := storage.History(hc.Chambers.Store())
	if !ok || hc.ResumeStreamsFor <= 0 {
		return nil
	}
	return &positions{history: history, maxAge: hc.ResumeStreamsFor, version: hc.Version, inheritable: hc.Chambers.Inheritable()}
}

// views identifies the views of the subtree at root, as this server builds
// them.
func (ps *positions) views(root string) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%q %t %q", ps.version, ps.inheritable, root))
	return hex.EncodeToString(sum[:4])
}

// at returns the position of a client whose views of the subtree at root are
// complete up to the storage revision rev, and which was last sent them all at
// full. It returns "", no position, when rev is 0: the revision is not known,
// or the storage was emptied.
func (ps *positions) at(root string, rev uint64, full time.Time) string {
	if ps == nil || rev == 0 {
		return ""
	}
	return position{rev: rev, full: full.Unix(), views: ps.views(root)}.String()
}

// resumeOutcome is what came of a stream opened with a position: it resumed,
// it was refused until later, or the client was sent every view, for the
// reason the outcome names.
type resumeOutcome string

const (
	outcomeResumed resumeOutcome = "resumed"
	// outcomeBehind refuses the stream: this server has yet to hear of
	// changes the storage holds (see errBehind).
	outcomeBehind resumeOutcome = "behind"
	// outcomeOff is any position's on a server that does not resume streams.
	outcomeOff resumeOutcome = "off"
	// outcomeInvalid is that of a position no server of this format gave.
	outcomeInvalid resumeOutcome = "invalid"
	// outcomeMismatch is that of a position in views this server would not
	// have built: another root's, or another version's.
	outcomeMismatch resumeOutcome = "mismatch"
	// outcomeExpired is that of a client last sent every view longer ago than
	// HandlerConfig.ResumeStreamsFor.
	outcomeExpired resumeOutcome = "expired"
	// outcomeAhead is that of a position the storage is not at yet: it went
	// back to an earlier revision, as when it is restored from a backup.
	outcomeAhead resumeOutcome = "ahead"
	// outcomeHistoryGone is that of a position older than the history of its
	// changes that the storage still has.
	outcomeHistoryGone resumeOutcome = "history_gone"
	// outcomeHistoryFailed is that of a position when the storage failed to
	// say what changed after it.
	outcomeHistoryFailed resumeOutcome = "history_failed"
	// outcomeTooManyChanges is that of a position with more changes after it
	// than maxDirtyPaths.
	outcomeTooManyChanges resumeOutcome = "too_many_changes"
	// outcomeRootChanged is that of a position before a change at or above
	// the root, which may have changed every view.
	outcomeRootChanged resumeOutcome = "root_changed"
	// outcomeMissedChanges is any position's while this server may have
	// missed changes itself.
	outcomeMissedChanges resumeOutcome = "missed_changes"
)

var streamResumes, _ = meter.Int64Counter(
	"realm.server.streams.resumes",
	metric.WithDescription("Subtree streams opened with a position to resume from, by outcome: resumed, behind (refused, for the client to try again), or why every view was sent."),
	metric.WithUnit("{stream}"))

func countResume(ctx context.Context, outcome resumeOutcome) {
	streamResumes.Add(ctx, 1, metric.WithAttributes(attribute.String("outcome", string(outcome))))
}

// errBehind refuses to open a stream that asks to resume while this server
// has yet to hear of changes the storage holds: the views it would send may
// be older than those the client has.
var errBehind = withStatus(http.StatusServiceUnavailable, errors.New("this server has yet to hear of the latest changes; try again later"))

// read returns the position s, which a client that watches the subtree at
// root sent, or the outcome of one that cannot be resumed from.
func (ps *positions) read(root, s string) (position, resumeOutcome) {
	p, ok := parsePosition(s)
	switch {
	case !ok:
		return position{}, outcomeInvalid
	case p.views != ps.views(root):
		return position{}, outcomeMismatch
	case time.Since(time.Unix(p.full, 0)).Abs() > ps.maxAge:
		// one from the future has no age, so it has no limit either
		return position{}, outcomeExpired
	}
	return p, ""
}

// resume readies the stream to continue from since, the position its client
// sent, so that update sends what changed after it. When it cannot continue
// from there, update sends every view. stored are the chambers of the subtree,
// as listed after every change announced before the stream subscribed. It
// returns errBehind when this server is not up to date.
func (s *subtreeStream) resume(ctx context.Context, since string, stored []string) error {
	outcome, err := s.resumeFrom(ctx, since, stored)
	if err != nil {
		return err
	}
	countResume(ctx, outcome)
	if outcome == outcomeBehind {
		return errBehind
	}
	s.resuming = outcome == outcomeResumed
	s.resyncDue = !s.resuming
	return nil
}

func (s *subtreeStream) resumeFrom(ctx context.Context, since string, stored []string) (resumeOutcome, error) {
	p, unusable := s.positions.read(s.root, since)
	var changes storage.Changes
	var err error
	if unusable == "" {
		// asked after the subtree was listed, so that the answer covers
		// every change the listing saw
		changes, err = s.positions.history.ChangedSince(ctx, p.rev, s.root, maxDirtyPaths)
		if err != nil && ctx.Err() == nil {
			logging.Ctx(ctx).WarnCtx(ctx).Str("path", s.root).Str("error", err.Error()).Msg("could not read what changed since a client's position, so its stream cannot resume")
			unusable = outcomeHistoryFailed
		}
	}
	if unusable != "" {
		changes.Head, err = s.positions.history.Head(ctx)
	}
	if err != nil {
		return "", err
	}
	// Whatever is sent, it must not be older than what the client has. A
	// server that has heard of more than the storage holds has yet to hear
	// that the storage went back.
	wait, cancel := context.WithTimeout(ctx, resumeWait)
	defer cancel()
	if s.heard > changes.Head || !s.brk.Await(wait, changes.Head) {
		if ctx.Err() != nil {
			return "", ctx.Err() // the client left
		}
		return outcomeBehind, nil
	}
	s.take()
	for _, key := range changes.Keys {
		s.changed(key)
	}
	switch {
	case unusable != "":
		return unusable, nil
	case changes.Head < p.rev:
		return outcomeAhead, nil
	case changes.Unknown:
		return outcomeHistoryGone, nil
	case s.relistDue:
		return outcomeMissedChanges, nil
	case changes.TooMany || s.resyncDue:
		return outcomeTooManyChanges, nil
	}
	if _, ok := s.pending[s.root]; ok {
		return outcomeRootChanged, nil
	}
	s.held = make(map[string]heldView, len(stored)+1)
	s.held[s.root] = heldView{}
	for _, path := range stored {
		s.held[path] = heldView{}
	}
	s.full = time.Unix(p.full, 0)
	return outcomeResumed, nil
}
