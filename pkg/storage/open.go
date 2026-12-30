package storage

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/steviebps/realm/helper/logging"
)

// emptyChamber is the JSON of a chamber with no flags.
var emptyChamber = []byte(`{"rules":{}}`)

// Open opens the chambers a server serves: those held in the backend
// registered as typ in StorageOptions, created with options, inheriting from
// the chambers above them when inheritable, with the root chamber created
// unless it exists, so that every chamber has one to inherit from. Servers
// starting together against shared storage create it once. Closing the
// chambers closes the backend; Open closes it itself when it fails after
// creating it. It refuses options that typ does not have, which are more often
// misspelled than meant to be ignored.
func Open(ctx context.Context, typ string, options map[string]string, inheritable bool) (*Chambers, error) {
	create, exists := StorageOptions[typ]
	if !exists {
		return nil, fmt.Errorf("storage type %q does not exist", typ)
	}
	if err := checkOptions(typ, options); err != nil {
		return nil, err
	}
	backend, err := create(options)
	if err != nil {
		return nil, err
	}
	err = Update(ctx, backend, []string{"/"}, func(cur map[string]*StorageEntry) ([]Op, error) {
		if cur["/"] != nil {
			return nil, nil
		}
		logging.Ctx(ctx).DebugCtx(ctx).Msg("initializing root entry in storage")
		return []Op{{Key: "/", Value: emptyChamber}}, nil
	})
	if err != nil {
		return nil, errors.Join(fmt.Errorf("failed to initialize root entry during startup: %w", err), backend.Close(ctx))
	}
	return NewChambers(backend, inheritable), nil
}

// checkOptions returns an error naming the options that storage type typ
// does not have. It never shows their values, which may be secret.
func checkOptions(typ string, options map[string]string) error {
	known := knownOptions(typ, options)
	if known == nil {
		return nil
	}
	var unknown []string
	for name := range options {
		if !slices.Contains(known, name) {
			unknown = append(unknown, strconv.Quote(name))
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	slices.Sort(unknown)
	return fmt.Errorf("storage type %q has no option %s: its options are %s", typ, strings.Join(unknown, ", "), strings.Join(known, ", "))
}

// knownOptions returns the options storage type typ has, given options, or nil
// when they are not known: typ was registered by another package, or it is
// cacheable over a type that does not exist, which its creator reports.
func knownOptions(typ string, options map[string]string) []string {
	if typ != "cacheable" {
		return optionNames[typ]
	}
	known := slices.Clone(optionNames[typ])
	for _, tier := range []string{cmp.Or(options["cache"], defaultCache), options["source"]} {
		names := optionNames[tier]
		if names == nil {
			return nil
		}
		for _, name := range names {
			if !slices.Contains(known, name) {
				known = append(known, name)
			}
		}
	}
	return known
}
