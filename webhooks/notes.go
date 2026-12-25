package webhooks

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/steviebps/realm/pkg/storage"
	"github.com/steviebps/realm/utils"
)

const (
	webhooksPrefix = storage.ReservedPrefix + "webhooks/"
	// notesPrefix is apart from leaseKey, so that no webhook's name can
	// collide with it.
	notesPrefix = webhooksPrefix + "notes/"
)

// note is a note as stored: a path needs a refresh. The sender tells a note
// from one that replaced it by its stored bytes, which the ID makes unique.
type note struct {
	ID   string    `json:"id"`
	Time time.Time `json:"time"`
}

// notesKey is the prefix of the notes of the webhook name, and the key of its
// note of "/".
func notesKey(name string) string { return notesPrefix + name + "/" }

// noteKey is the key of the note of the canonical path. It holds the path as
// it is, so that any storage that can keep the chamber can keep the note.
func noteKey(name, path string) string { return notesPrefix + name + path }

// parseNoteKey returns the webhook and path of the note at key; ok is false
// when key is not a note's.
func parseNoteKey(key string) (name, path string, ok bool) {
	rest, ok := strings.CutPrefix(key, notesPrefix)
	i := strings.Index(rest, "/")
	if !ok || i < 0 {
		return "", "", false
	}
	name, path = rest[:i], rest[i:]
	return name, path, utils.CanonicalPath(path) == path
}

// Notes are the notes one change of a chamber leaves, for the storage.Update
// that makes the change. The zero value leaves none.
type Notes struct {
	id   string
	keys []string
}

// Notes returns the notes that a change of the chamber at the canonical path
// leaves, or, when recursive, a delete of it and every chamber below it.
func (w *Webhooks) Notes(path string, recursive bool) Notes {
	if w == nil {
		return Notes{}
	}
	var n Notes
	for _, h := range w.hooks {
		if h.hears(path, recursive || w.chambers.Inheritable()) {
			n.keys = append(n.keys, noteKey(h.name, path))
		}
	}
	if len(n.keys) > 0 {
		b := make([]byte, 16)
		_, _ = rand.Read(b) // never fails
		n.id = hex.EncodeToString(b)
	}
	return n
}

// Keys are the notes' storage keys. The storage.Update must list them among
// the keys it reads: only then do backends without transactions keep the
// sender from deleting a note that the Update has just replaced.
func (n Notes) Keys() []string { return n.keys }

// Ops returns the storage changes that leave the notes for a change made at
// t. They must come before the change's own, which backends without
// transactions apply one at a time: a crash in between then costs a needless
// refresh rather than a missing one.
func (n Notes) Ops(t time.Time) ([]storage.Op, error) {
	if len(n.keys) == 0 {
		return nil, nil
	}
	value, err := json.Marshal(note{ID: n.id, Time: t})
	if err != nil {
		return nil, err
	}
	ops := make([]storage.Op, len(n.keys))
	for i, k := range n.keys {
		ops[i] = storage.Op{Key: k, Value: value}
	}
	return ops, nil
}

// hears reports whether the webhook hears of a change at the canonical path:
// one within its paths, or above one of them when the change reaches below.
func (h *hook) hears(path string, reachesBelow bool) bool {
	return slices.ContainsFunc(h.paths, func(p string) bool {
		return strings.HasPrefix(path, p) || (reachesBelow && strings.HasPrefix(p, path))
	})
}

// sent returns the paths the webhook is sent for a note of the canonical
// path: path itself when it is within one of the webhook's, or else each of
// the webhook's paths below it, sorted. There are none for a note the webhook
// would not hear of now, left before its paths were changed in the config.
func (h *hook) sent(path string) []string {
	var below []string
	for _, p := range h.paths {
		if strings.HasPrefix(path, p) {
			return []string{path}
		}
		if strings.HasPrefix(p, path) {
			below = append(below, p)
		}
	}
	return below
}
