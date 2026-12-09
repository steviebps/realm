package storage

import (
	"context"
	"errors"
	"fmt"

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
// creating it.
func Open(ctx context.Context, typ string, options map[string]string, inheritable bool) (*Chambers, error) {
	create, exists := StorageOptions[typ]
	if !exists {
		return nil, fmt.Errorf("storage type %q does not exist", typ)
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
