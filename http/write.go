package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	realm "github.com/steviebps/realm/pkg"
	"github.com/steviebps/realm/pkg/storage"
	"github.com/steviebps/realm/webhooks"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// chamberWriter is the one place chambers are added, changed, and deleted.
// It enforces everything a write must respect beyond its own body: the
// seals and constraints of the chambers above (refusing a PUT or PATCH below
// a chamber that cannot be parsed, as reads fail below one), the constraints
// it adds or changes, and those of the flags it stops sealing, against the
// chambers below, and the caller's preconditions; it records each change in
// the chamber's history, and leaves the webhooks' notes of it, in the same
// storage.Update, and announces it to the broker. Its interface takes no request: handlers turn requests into a
// writeRequest, and answer its errors with respondErr.
type chamberWriter struct {
	// chambers are the server's chambers; their storage holds their
	// history too.
	chambers *storage.Chambers
	// hooks are the server's webhooks, whose notes are saved with each
	// change, or nil.
	hooks *webhooks.Webhooks
	// notify announces the storage keys one write changed, together: its
	// chambers' and its webhooks' notes' (see announcer).
	notify func(keys ...string)
	// limit caps the chambers below the path of a write that reads them all
	// (see HandlerConfig.MaxSubtreeChambers); 0 means no cap.
	limit int
}

// newChamberWriter returns the chamberWriter of the server's chambers,
// leaving the notes of hooks (nil for none), announcing changes with notify,
// and reading at most limit chambers below a write's path.
func newChamberWriter(chambers *storage.Chambers, hooks *webhooks.Webhooks, notify func(keys ...string), limit int) *chamberWriter {
	return &chamberWriter{chambers: chambers, hooks: hooks, notify: notify, limit: limit}
}

// writeRequest is one write of a chamber.
type writeRequest struct {
	// Path is the chamber's canonical path.
	Path string
	// Operation is PutOperation, PatchOperation, or DeleteOperation.
	Operation Operation
	// Body is the chamber a PUT stores, or a PATCH merges into the stored
	// one, as realm.ParseChamber returned it.
	Body *realm.Chamber
	// Recursive deletes every chamber below Path too.
	Recursive bool
	// Preconditions are checked against the chamber at Path as stored.
	Preconditions preconditions
	// Actor is recorded in the history as who made the change.
	Actor string
	// OnBehalfOf is recorded in the history as the user the actor said it
	// made the change for (see auth.Principal.CanNameUser), or is empty.
	OnBehalfOf string
}

// revision returns the history entry of the change req makes at t, which
// is op: who made it (and for whom) come from req alone.
func (req writeRequest) revision(t time.Time, op Operation) Revision {
	return Revision{Time: t, Actor: req.Actor, OnBehalfOf: req.OnBehalfOf, Operation: op}
}

// preconditions are a write's conditions on the ETag of the chamber as
// stored (see etagOf): the values of If-Match and If-None-Match, or empty.
type preconditions struct {
	IfMatch     string
	IfNoneMatch string
}

// check refuses with a preconditionError a write the preconditions reject,
// given the chamber as stored (nil when there is none).
func (p preconditions) check(stored *storage.StorageEntry) error {
	current := ""
	if stored != nil {
		current = etagOf(stored.Value)
	}
	if (p.IfMatch != "" && !etagMatches(p.IfMatch, current)) || (p.IfNoneMatch != "" && etagMatches(p.IfNoneMatch, current)) {
		return &preconditionError{current: current}
	}
	return nil
}

// writeResult is what a write did.
type writeResult struct {
	// ETag is the chamber's ETag after a PUT or PATCH.
	ETag string
	// Deleted lists the chambers a recursive delete removed, sorted.
	Deleted []string
}

// Write applies req. It refuses a write before anything is written with an
// error errorStatus maps to a 4xx status (409 for a PUT or PATCH when a chamber
// it inherits from cannot be parsed); any other error may come after part of the write
// landed. Every change that may have landed is announced.
func (cw *chamberWriter) Write(ctx context.Context, req writeRequest) (writeResult, error) {
	recursive := req.Operation == DeleteOperation && req.Recursive
	notes := cw.hooks.Notes(req.Path, recursive)
	var res writeResult
	var err error
	if recursive {
		res, err = cw.deleteTree(ctx, req, notes)
	} else {
		res, err = cw.write(ctx, req, notes)
	}
	var broken *storage.ChamberError
	switch {
	case errors.Is(err, storage.ErrConflict):
		err = &busyError{recursive: recursive}
	case errors.As(err, &broken) && errorStatus(err) == http.StatusInternalServerError:
		// a chamber above is broken, which reads below it name too: the
		// write is refused, not failed
		err = withStatus(http.StatusConflict, err)
	}

	// Backends without transactions apply a write's changes one at a time,
	// so part of a failed one may have landed: let streams look.
	landed := errorStatus(err) >= http.StatusInternalServerError
	var changed []string
	if (err == nil && !recursive) || landed {
		changed = append(changed, req.Path)
	}
	// each deleted chamber is announced, as a change feed announces each
	// key, so subtree streams learn which went: all at once, as one change
	changed = append(changed, res.Deleted...)
	if len(changed) > 0 {
		cw.notify(append(changed, notes.Keys()...)...)
	}
	return res, err
}

// busyError refuses a write that kept conflicting with concurrent changes
// (storage.ErrConflict), so the caller may retry it.
type busyError struct {
	recursive bool
}

func (e *busyError) Error() string {
	if e.recursive {
		return "the chambers are being changed by others; try again"
	}
	return "the chamber is being changed by others; try again"
}

func (e *busyError) Unwrap() error { return storage.ErrConflict }

// write applies a PUT, PATCH, or DELETE of req.Path, records it in the
// chamber's history, and leaves notes, in one storage.Update. Preconditions
// are checked against the chamber as stored, and a PATCH merges into it rather
// than its inherited view, so inherited rules are never copied into the child.
// The write is checked against the chambers above and below it first (see
// prepare), and again within the Update (see writeGuard.check).
func (cw *chamberWriter) write(ctx context.Context, req writeRequest, notes webhooks.Notes) (writeResult, error) {
	switch req.Operation {
	case PutOperation, PatchOperation:
		if req.Body == nil {
			return writeResult{}, errors.New("a PUT or PATCH needs a chamber")
		}
	case DeleteOperation:
	default:
		return writeResult{}, fmt.Errorf("cannot write a chamber with %s", req.Operation)
	}
	guard, err := cw.prepare(ctx, req)
	if err != nil {
		return writeResult{}, err
	}

	var etag string
	keys := slices.Concat([]string{req.Path}, historyKeys(req.Path), notes.Keys())
	err = storage.Update(ctx, cw.chambers.Store(), keys, func(cur map[string]*storage.StorageEntry) ([]storage.Op, error) {
		stored := cur[req.Path]
		if err := req.Preconditions.check(stored); err != nil {
			return nil, err
		}

		var layer storage.Layer
		if stored != nil {
			layer = storage.ParseLayer(req.Path, stored)
		}
		switch {
		case req.Operation == PatchOperation && stored == nil:
			return nil, fmt.Errorf("%w: %w", errPatchMissing, &storage.NotFoundError{Key: req.Path})
		case req.Operation == PatchOperation && layer.Err != nil:
			return nil, fmt.Errorf("could not unmarshal current chamber while patching: %w", layer.Err)
		case req.Operation == DeleteOperation && stored == nil:
			return nil, &storage.NotFoundError{Key: req.Path}
		}
		// a PUT or DELETE may replace a chamber that cannot be parsed
		before := orEmpty(layer.Chamber)
		next := nextChamber(req.Operation, before, req.Body)
		if guard != nil {
			if err := guard.check(before, next); err != nil {
				return nil, err
			}
		}

		rev := req.revision(time.Now().UTC(), req.Operation)
		var value []byte
		etag = ""
		if req.Operation != DeleteOperation {
			var err error
			if value, err = json.Marshal(next); err != nil {
				return nil, err
			}
			etag = etagOf(value)
			rev.ETag = etag
			rev.Chamber = value
		}
		history, err := recordRevision(cur, req.Path, rev)
		if err != nil {
			return nil, err
		}
		ops, err := notes.Ops(cur, rev.Time)
		if err != nil {
			return nil, err
		}
		return append(append(ops, storage.Op{Key: req.Path, Value: value}), history...), nil
	})
	return writeResult{ETag: etag}, err
}

// errDeleteEverything refuses a recursive delete of the root chamber.
var errDeleteEverything = errors.New("refusing to recursively delete every chamber; delete the chambers below / instead")

// deleteTree deletes the chamber at req.Path and every chamber below it in
// one Update, recording each deletion in that chamber's history and leaving
// notes, and returns the deleted paths. Preconditions are checked against the chamber at
// req.Path. It returns a NotFoundError when there is no chamber at or below
// req.Path. When the Update fails after deciding what to delete, it returns
// the paths it set out to delete with the error: part of the deletion may
// have landed.
//
// The tree is listed before the Update, so a chamber created below
// concurrently may survive; deleting again removes it.
func (cw *chamberWriter) deleteTree(ctx context.Context, req writeRequest, notes webhooks.Notes) (writeResult, error) {
	root := req.Path
	if root == "/" {
		return writeResult{}, errDeleteEverything
	}
	paths, err := storage.ListTree(ctx, cw.chambers.Store(), root, cw.limit)
	if err != nil {
		return writeResult{}, err
	}
	keys := slices.Concat(paths, historyKeys(paths...), notes.Keys())

	var deleted []string
	err = storage.Update(ctx, cw.chambers.Store(), keys, func(cur map[string]*storage.StorageEntry) ([]storage.Op, error) {
		if err := req.Preconditions.check(cur[root]); err != nil {
			return nil, err
		}
		deleted = deleted[:0]
		now := time.Now().UTC()
		ops, err := notes.Ops(cur, now)
		if err != nil {
			return nil, err
		}
		for _, p := range paths {
			if cur[p] == nil {
				continue // a path that only leads to chambers below it
			}
			history, err := recordRevision(cur, p, req.revision(now, DeleteOperation))
			if err != nil {
				return nil, err
			}
			ops = append(ops, storage.Op{Key: p})
			ops = append(ops, history...)
			deleted = append(deleted, p)
		}
		if len(deleted) == 0 {
			return nil, &storage.NotFoundError{Key: root}
		}
		return ops, nil
	})
	if errors.Is(err, storage.ErrTooLarge) {
		err = fmt.Errorf("%w; delete fewer chambers at once", err)
	}
	slices.Sort(deleted)
	return writeResult{Deleted: deleted}, err
}

// writeGuard is what a write must respect beyond its own body: what the
// chambers above say about the flags it defines, and which of its changes
// were checked against the chambers below.
type writeGuard struct {
	// ancestry is read before the write, not with it: a seal that lands
	// meanwhile still hides what this write stores (Lineage.Merge enforces
	// seals; the check explains them), and constraints that land meanwhile
	// check the definitions below them that no seal hides. One this write
	// uncovers at that moment escapes both checks, as
	// docs/design/constraints.md accepts.
	ancestry *storage.Ancestry
	// scanned reports whether the body may change constraints, and
	// checkedBelow holds the flags whose new constraints were checked
	// against the definitions below.
	scanned      bool
	checkedBelow []string
	// lifted holds the flags the write was found to stop sealing, whose
	// definitions below were checked against every constraint above them.
	lifted []string
}

// prepare reads the lineage of req.Path and checks req against it: it
// refuses a PUT or PATCH below a chamber that cannot be parsed and, when the
// write adds or changes constraints or lifts a seal, checks the chambers
// below (see checkBelow), after the preconditions and the chambers above
// have had their say. It returns nil when nothing binds the write: chambers
// do not inherit, or it deletes a chamber below one that cannot be parsed,
// where reads fail anyway.
func (cw *chamberWriter) prepare(ctx context.Context, req writeRequest) (*writeGuard, error) {
	ctx, span := otel.Tracer("github.com/steviebps/realm").Start(ctx, "chamberWriter prepare", trace.WithAttributes(attribute.String("realm.server.path", req.Path)))
	defer span.End()

	if !cw.chambers.Inheritable() {
		return nil, nil
	}
	lin, err := cw.chambers.LineageForUpdate(ctx, req.Path)
	if err != nil {
		return nil, err
	}
	ancestry, err := lin.Ancestry()
	if err != nil {
		if req.Operation == DeleteOperation {
			return nil, nil
		}
		return nil, fmt.Errorf("chambers below a parent chamber that cannot be parsed cannot be written until it is fixed: %w", err)
	}
	// What changes is known for certain only within the write; check refuses
	// a write whose changes differ from those checked here.
	before := orEmpty(lin.Layers[0].Chamber)
	next := nextChamber(req.Operation, before, req.Body)
	g := &writeGuard{ancestry: ancestry, lifted: liftedSeals(before, next, ancestry)}
	// only a body with constraints can add or change them
	if req.Body != nil && hasConstraints(req.Body) {
		g.scanned, g.checkedBelow = true, constraintChanges(before, next)
	}
	if len(g.checkedBelow) == 0 && len(g.lifted) == 0 {
		return g, nil
	}
	// a caller who has not seen the chamber as it is must learn that first
	var stored *storage.StorageEntry
	if lin.Stored() {
		stored = &storage.StorageEntry{Key: req.Path, Value: lin.Layers[0].Raw}
	}
	if err := req.Preconditions.check(stored); err != nil {
		return nil, err
	}
	if err := g.check(before, next); err != nil {
		return nil, err
	}
	if err := checkBelow(ctx, cw.chambers, lin, next, g.checkedBelow, g.lifted, cw.limit); err != nil {
		return nil, err
	}
	return g, nil
}

// check refuses next, the chamber a write would store over before (the
// chamber as stored), for the flags it adds or changes: with a sealedError
// when parents seal any, else with a constraintError when any breaks a
// parent's constraints. A definition stored before the seal or the
// constraints may stay as it is, so the chamber can still be edited. It also
// refuses with storage.ErrConflict a write that changes constraints or lifts
// seals other than those checked against the chambers below (the chamber
// changed since).
func (g *writeGuard) check(before, next *realm.Chamber) error {
	var sealed []sealedFlag
	var reasons []string
	for _, key := range slices.Sorted(maps.Keys(next.Rules)) {
		by, isSealed := g.ancestry.Seals[key]
		defs := g.ancestry.Constraints[key]
		if !isSealed && len(defs) == 0 {
			continue
		}
		if old, had := before.Rules[key]; had && sameFlag(old, next.Rules[key]) {
			continue
		}
		if isSealed {
			sealed = append(sealed, sealedFlag{key: key, by: by})
		} else if reason := breaksParents(key, next.Rules[key], defs); reason != "" {
			reasons = append(reasons, reason)
		}
	}
	switch {
	case len(sealed) > 0:
		return &sealedError{flags: sealed}
	case len(reasons) > 0:
		return &constraintError{reasons: reasons}
	}
	unchecked := func(checked []string) func(string) bool {
		return func(key string) bool { return !slices.Contains(checked, key) }
	}
	if g.scanned && slices.ContainsFunc(constraintChanges(before, next), unchecked(g.checkedBelow)) ||
		slices.ContainsFunc(liftedSeals(before, next, g.ancestry), unchecked(g.lifted)) {
		return storage.ErrConflict
	}
	return nil
}

// orEmpty returns c, or a chamber without flags when c is nil.
func orEmpty(c *realm.Chamber) *realm.Chamber {
	if c == nil {
		return &realm.Chamber{Rules: map[string]*realm.Flag{}}
	}
	return c
}

// hasConstraints reports whether a flag of c has constraints.
func hasConstraints(c *realm.Chamber) bool {
	for _, f := range c.Rules {
		if f != nil && len(f.Constraints) > 0 {
			return true
		}
	}
	return false
}

// nextChamber returns the chamber a write of body would leave in place of
// before, the chamber as stored, which it leaves as it is: one without flags
// for a DELETE, as the chambers below then inherit nothing from it.
func nextChamber(op Operation, before, body *realm.Chamber) *realm.Chamber {
	switch op {
	case DeleteOperation:
		return orEmpty(nil)
	case PutOperation:
		return body
	}
	merged := &realm.Chamber{Rules: maps.Clone(before.Rules)}
	merged.OverwriteFrom(body)
	return merged
}

func sameFlag(a, b *realm.Flag) bool {
	x, errA := json.Marshal(a)
	y, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(x, y)
}

// errPatchMissing is returned when a PATCH targets a chamber that does not exist.
var errPatchMissing = errors.New("cannot patch a resource that does not exist")

// preconditionError is returned when If-Match / If-None-Match reject a write.
// current is the chamber's ETag, or empty when it does not exist.
type preconditionError struct {
	current string
}

func (e *preconditionError) Error() string {
	return "the chamber was changed by someone else; reload and try again"
}

// sealedFlag is a flag a write would define although a parent seals it.
type sealedFlag struct {
	key string
	by  string
}

// sealedError refuses a write that adds or changes flags that parent
// chambers seal.
type sealedError struct {
	flags []sealedFlag
}

func (e *sealedError) Error() string {
	if len(e.flags) == 1 {
		f := e.flags[0]
		return fmt.Sprintf("flag %q is sealed by %s: chambers below it cannot define it", f.key, f.by)
	}
	parts := make([]string, len(e.flags))
	for i, f := range e.flags {
		parts[i] = fmt.Sprintf("%q (by %s)", f.key, f.by)
	}
	return "flags are sealed by parent chambers, which chambers below them cannot define: " + strings.Join(parts, ", ")
}
