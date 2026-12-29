package http

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
)

// readMode is what a GET of a chamber reads.
type readMode int

const (
	// readInherited reads the inherited view (the default, or inherit=true).
	readInherited readMode = iota
	// readStored reads the chamber exactly as stored (inherit=false).
	readStored
	// readLayers reads the lineage the inherited view is built from
	// (inherit=layers).
	readLayers
	// readList reads the names below the path (list=true, or the LIST
	// method).
	readList
	// readSubtree reads the view of the path and of every chamber below it
	// (subtree=true; see subtree.go).
	readSubtree
)

// String names the mode, as spans record it.
func (m readMode) String() string {
	switch m {
	case readInherited:
		return "inherited"
	case readStored:
		return "stored"
	case readLayers:
		return "layers"
	case readList:
		return "list"
	case readSubtree:
		return "subtree"
	}
	return fmt.Sprintf("readMode(%d)", int(m))
}

// readQuery is what a GET of a chamber asks for.
type readQuery struct {
	// Path is the chamber's canonical path.
	Path string
	// Mode is what is read.
	Mode readMode
	// Watch streams the read's changes (watch=true): only the inherited
	// view and subtrees stream.
	Watch bool
	// Since is the position a subtree stream is asked to continue from
	// (since=), as the client sent it; "" for none.
	Since string
}

// parseReadQuery returns what r, a GET or LIST of the chamber at the
// canonical path, asks for. It refuses, with an error for a 400, a query
// that is malformed (an inherit other than true, false, or layers; a
// subtree that is not a boolean) or that combines what cannot be served
// together: a subtree with inherit=false or inherit=layers, and a stream of
// anything but the inherited view or a subtree. list=true takes precedence
// over inherit and subtree, which it ignores; since is ignored by all but
// subtree streams, and never refused.
func parseReadQuery(r *http.Request, path string) (readQuery, error) {
	q := r.URL.Query()
	rq := readQuery{Path: path, Watch: q.Get("watch") == "true"}

	inherit := q.Get("inherit")
	switch inherit {
	case "", "true":
		rq.Mode = readInherited
	case "false":
		rq.Mode = readStored
	case "layers":
		rq.Mode = readLayers
	default:
		return readQuery{}, errors.New(`query parameter "inherit" must be true, false, or layers`)
	}

	if r.Method == "LIST" || isListQuery(r) {
		if rq.Watch {
			return readQuery{}, errors.New("list=true cannot be combined with watch=true")
		}
		rq.Mode = readList
		return rq, nil
	}

	subtree, err := queryBool(r, "subtree")
	if err != nil {
		return readQuery{}, err
	}
	if subtree {
		if rq.Mode != readInherited {
			return readQuery{}, fmt.Errorf("subtree=true cannot be combined with inherit=%s", inherit)
		}
		rq.Mode = readSubtree
		if rq.Watch {
			rq.Since = q.Get("since")
		}
		return rq, nil
	}

	if rq.Watch && rq.Mode != readInherited {
		return readQuery{}, fmt.Errorf("inherit=%s cannot be combined with watch=true", inherit)
	}
	return rq, nil
}

// isListQuery reports whether a GET of a chamber asks for the names below it
// (?list=true, or any value strconv.ParseBool reads as true).
func isListQuery(r *http.Request) bool {
	list, _ := strconv.ParseBool(r.URL.Query().Get("list"))
	return list
}
