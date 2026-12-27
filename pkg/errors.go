package realm

import (
	"errors"
	"fmt"
)

var (
	// ErrChamberEmpty is returned by a [Realm]'s flag getters when it holds
	// no chamber for the context: before a first load has succeeded, or when
	// a path template resolves to no chamber it holds.
	ErrChamberEmpty = errors.New("chamber is nil")
)

// ErrRuleNotFound is the error of a flag getter when the chamber has no flag
// named Key. Getters return it as a pointer.
type ErrRuleNotFound struct {
	Key string
}

func (tnf *ErrRuleNotFound) Error() string {
	return fmt.Sprintf("%v does not exist", tnf.Key)
}

// ErrCouldNotConvertRule is the error of a flag getter when the flag named
// Key, of type Type, has no value of the type the getter returns: a flag of
// another type, or of a type this version of realm does not know, or a
// custom value that does not unmarshal into the caller's. Getters return it
// as a pointer.
type ErrCouldNotConvertRule struct {
	Key  string
	Type string
}

func (cnc *ErrCouldNotConvertRule) Error() string {
	return fmt.Sprintf("%q could not be converted: it is of type %q", cnc.Key, cnc.Type)
}
