package webhooks

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// ChambersChanged is the Type of a Message about chambers whose values may
// have changed.
const ChambersChanged = "chambers.changed"

// Message is the body of a call.
type Message struct {
	Type string `json:"type"`
	// Timestamp is when the newest of the changes was saved, or the sender
	// saw its schedule start or end.
	Timestamp time.Time   `json:"timestamp"`
	Data      MessageData `json:"data"`
}

// MessageData says what changed.
type MessageData struct {
	// Paths are canonical and sorted, and none is below another: values at or
	// below each may have changed.
	Paths []string `json:"paths"`
}

// sign returns the value of the webhook-signature header of a call, as
// Standard Webhooks defines it: a signature with each key.
func sign(keys [][]byte, id string, at time.Time, body []byte) string {
	signatures := make([]string, len(keys))
	for i, key := range keys {
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(id + "." + strconv.FormatInt(at.Unix(), 10) + "."))
		mac.Write(body)
		signatures[i] = "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
	}
	return strings.Join(signatures, " ")
}

// batch is what one call carries.
type batch struct {
	notes []*pending
	paths []string
}

// newBatch returns the first call's worth of notes, which must be sorted by
// path: those whose paths, as sent gives them for each note's, number at most
// max. No single note may need more.
func newBatch(notes []*pending, max int, sent func(path string) []string) batch {
	var b batch
	var top string // the path of the last note that added paths
	for _, n := range notes {
		// sent for top is every path of the webhook's at or below it, or top
		// itself, so it stands for the notes below top, which follow it
		if len(b.notes) == 0 || !strings.HasPrefix(n.path, top) {
			paths := sent(n.path)
			if len(b.paths)+len(paths) > max {
				break
			}
			b.paths, top = append(b.paths, paths...), n.path
		}
		b.notes = append(b.notes, n)
	}
	return b
}

// id is the call's webhook-id at now. It is the same for a retry of the same
// notes, and new once any of them has been replaced. A note sent before it
// settled is sent again when it has: that call says something new, so its id
// is another, or a receiver that skips ids it has seen would skip it.
func (b batch) id(now time.Time, settle time.Duration) string {
	h := sha256.New()
	for _, n := range b.notes {
		// JSON strings, so that no two lists of notes read alike
		part, _ := json.Marshal([]any{n.path, n.value, n.settled(now, settle)}) // strings and a bool always marshal
		h.Write(part)
	}
	return "msg_" + base64.RawURLEncoding.EncodeToString(h.Sum(nil)[:18])
}

func (b batch) message() Message {
	var newest time.Time
	for _, n := range b.notes {
		if n.saved.After(newest) {
			newest = n.saved
		}
	}
	return Message{Type: ChambersChanged, Timestamp: newest.UTC().Truncate(time.Millisecond), Data: MessageData{Paths: b.paths}}
}
