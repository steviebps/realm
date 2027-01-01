package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	realm "github.com/steviebps/realm/pkg"
	"github.com/steviebps/realm/pkg/storage"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// A flag's constraints bind its definitions in the chambers below too, so
// that whoever may write only below a chamber cannot widen its bounds: a
// definition must have the type of the flag in every parent chamber that
// constrains it, and values every one of their constraints allows. A write
// is checked against its parents' constraints for the flags it adds or
// changes (a definition stored before the constraints may stay as it is, as
// with seals), and a write that adds or changes a flag's constraints is
// checked against every definition below it, so that none is left serving a
// value the flag no longer allows. Definitions a seal hides are not served,
// so they may break constraints added since: a write that lifts the seal is
// checked against those it uncovers.

// maxOffenders bounds the definitions below a chamber that a constraintError
// names for each flag.
const maxOffenders = 10

// constraintError refuses a write whose values a parent's constraints
// refuse, or that would leave chambers below serving values their
// constraints refuse.
type constraintError struct {
	reasons []string
}

func (e *constraintError) Error() string {
	return strings.Join(e.reasons, "; ")
}

// breaksParents says why f, the definition of key a write adds or changes,
// breaks the constraints of a parent's definition of it (defs, farthest
// first, from storage.Ancestry): it has another type, or values they refuse.
// It returns "" when f satisfies them all.
func breaksParents(key string, f *realm.Flag, defs []storage.Constrained) string {
	if f == nil || f.Rule == nil {
		return ""
	}
	for _, def := range defs {
		if f.Type != def.Flag.Type {
			return fmt.Sprintf("flag %q is a %s flag in %s, whose constraints bind the chambers below it, so it cannot be a %s flag here", key, def.Flag.Type, def.Path, f.Type)
		}
		s, err := def.Flag.ParseConstraints()
		if err != nil {
			return fmt.Sprintf("flag %q cannot be checked against its constraints in %s: %v", key, def.Path, err)
		}
		if err := f.CheckValues(s); err != nil {
			return fmt.Sprintf("flag %q must satisfy its constraints in %s: %v", key, def.Path, err)
		}
	}
	return ""
}

// constraintChanges returns, sorted, the keys of the flags in next whose
// constraints a write adds or changes, compared with before, the chamber as
// stored: those with constraints that before lacks, or has otherwise, or
// with another type. Their definitions below must be checked against the new
// constraints.
func constraintChanges(before, next *realm.Chamber) []string {
	var keys []string
	for key, f := range next.Rules {
		if f == nil || len(f.Constraints) == 0 {
			continue
		}
		if old := before.Rules[key]; old == nil || old.Type != f.Type || !sameJSON(old.Constraints, f.Constraints) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

// sameJSON reports whether a and b are the same JSON value, whatever their
// spacing or the order of object members.
func sameJSON(a, b json.RawMessage) bool {
	if bytes.Equal(a, b) {
		return true
	}
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}

// liftedSeals returns, sorted, the keys of the flags that before, the chamber
// as stored, seals and next does not, where no chamber above seals them
// either: the definitions below that before hides, next may uncover.
func liftedSeals(before, next *realm.Chamber, above *storage.Ancestry) []string {
	var keys []string
	for key, f := range before.Rules {
		if f == nil || !f.Sealed {
			continue
		}
		if _, sealed := above.Seals[key]; sealed {
			continue
		}
		if now := next.Rules[key]; now == nil || !now.Sealed {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

// checkBelow refuses next, the chamber a write would leave at the path of
// lin, the lineage there now (one without flags for a delete), when a
// chamber below would serve a definition, of another type or with values
// refused,
//
//   - of a flag in changed (from constraintChanges) that breaks next's
//     constraints for it, or
//   - of a flag in lifted (from liftedSeals) that breaks the constraints of
//     any chamber above the definition: they may have been added while the
//     seal hid it.
//
// Each chamber below is judged by the view it would serve with next stored:
// definitions a seal hides are not served, so they are not checked, and
// neither are chambers whose view cannot be built (they, or one they inherit
// from, cannot be parsed), which fail every read until fixed.
//
// The chambers below are read before the write rather than with it, so a
// definition written below concurrently may escape the check, as it may
// escape a seal; it is checked against these constraints when it next
// changes. It checks nothing, and returns an error wrapping
// storage.ErrSubtreeTooLarge, when more than limit chambers lie below (0 for
// no limit).
func checkBelow(ctx context.Context, chambers *storage.Chambers, lin *storage.Lineage, next *realm.Chamber, changed, lifted []string, limit int) error {
	root := lin.Layers[0].Path
	keys := slices.Concat(changed, lifted)
	slices.Sort(keys)
	keys = slices.Compact(keys)
	if len(keys) == 0 {
		return nil
	}
	ctx, span := otel.Tracer("github.com/steviebps/realm").Start(ctx, "checkBelow", trace.WithAttributes(attribute.String("realm.server.path", root), attribute.StringSlice("realm.server.flags", keys)))
	defer span.End()

	paths, err := storage.ListTree(ctx, chambers.Store(), root, limit)
	if errors.Is(err, storage.ErrSubtreeTooLarge) {
		err = fmt.Errorf("%w, too many to check against a change of constraints or a lifted seal; raise the server's maxSubtreeChambers", err)
	}
	if err != nil {
		return err
	}
	if len(paths) < 2 {
		return nil
	}
	layers, err := storage.ReadLayers(ctx, chambers.Store(), paths)
	if err != nil {
		return err
	}
	span.SetAttributes(attribute.Int("realm.server.chambers", len(paths)-1))

	// the chambers as they would be with next stored at root
	for _, above := range lin.Layers[1:] {
		layers[above.Path] = above
	}
	layers[root] = storage.Layer{Path: root, Chamber: next}
	read := func(_ context.Context, p string) (storage.Layer, error) {
		if l, ok := layers[p]; ok {
			return l, nil
		}
		return storage.Layer{Path: p}, nil
	}
	schemas := schemaCache{}
	offenders := map[string][]string{}
	totals := map[string]int{}
	for _, p := range paths[1:] {
		own := layers[p].Chamber
		if own == nil || !slices.ContainsFunc(keys, func(key string) bool { return own.Rules[key] != nil }) {
			continue
		}
		below, err := chambers.LineageFrom(ctx, read, p)
		if err != nil {
			return err
		}
		ancestry, err := below.Ancestry()
		if err != nil {
			continue // its view cannot be built, so it serves nothing
		}
		for _, key := range keys {
			def := own.Rules[key]
			if _, sealed := ancestry.Seals[key]; def == nil || sealed {
				continue
			}
			uncovered := slices.Contains(lifted, key)
			for _, c := range ancestry.Constraints[key] {
				if c.Path != root && !uncovered {
					continue // already served, it may break constraints older than it
				}
				why := schemas.breaks(def, c.Flag)
				if why == "" {
					continue
				}
				if uncovered {
					why += ", against the constraints in " + c.Path
				}
				totals[key]++
				if len(offenders[key]) < maxOffenders {
					offenders[key] = append(offenders[key], fmt.Sprintf("%s (%s)", p, why))
				}
				break
			}
		}
	}

	var reasons []string
	for _, key := range keys {
		if totals[key] == 0 {
			continue
		}
		list := strings.Join(offenders[key], ", ")
		if more := totals[key] - len(offenders[key]); more > 0 {
			list += fmt.Sprintf(", and %d more", more)
		}
		problem := "chambers below define it outside its new constraints"
		if slices.Contains(lifted, key) {
			problem = "lifting its seal would serve definitions below that break its constraints"
		}
		reasons = append(reasons, fmt.Sprintf("flag %q: %s: %s", key, problem, list))
	}
	if len(reasons) > 0 {
		return &constraintError{reasons: reasons}
	}
	return nil
}

// schemaCache holds the parsed constraints of each flag checkBelow has
// checked definitions against, so that a flag is parsed once however many
// chambers lie below it.
type schemaCache map[*realm.Flag]parsedSchema

type parsedSchema struct {
	schema *realm.Schema
	err    error
}

// breaks says why def breaks the constraints of constrained, a definition of
// the same flag above it, or returns "" when it satisfies them.
func (sc schemaCache) breaks(def, constrained *realm.Flag) string {
	if def.Type != constrained.Type {
		return fmt.Sprintf("a %s flag", def.Type)
	}
	s, ok := sc[constrained]
	if !ok {
		s.schema, s.err = constrained.ParseConstraints()
		sc[constrained] = s
	}
	if s.err != nil {
		return fmt.Sprintf("cannot be checked: %v", s.err)
	}
	if err := def.CheckValues(s.schema); err != nil {
		return err.Error()
	}
	return ""
}
