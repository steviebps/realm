package realm

import (
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
)

// TestReadEvents verifies events are read as the TypeScript SDK reads them,
// whatever their line endings, even when the stream arrives a byte at a time.
func TestReadEvents(t *testing.T) {
	type event struct{ name, id, data string }
	want := []event{
		{"chamber", "7", `{"rules":{}}`},
		{"message", "", "a\nb"},
	}
	for name, eol := range map[string]string{"LF": "\n", "CRLF": "\r\n", "CR": "\r"} {
		t.Run(name, func(t *testing.T) {
			stream := strings.Join([]string{
				": ping", "",
				"event: chamber", "id: 7", `data: {"rules":{}}`, "",
				"retry: 10", "data: a", "data:b", "",
				"event: ignored", "",
			}, eol)
			for _, r := range map[string]io.Reader{"whole": strings.NewReader(stream), "a byte at a time": iotest.OneByteReader(strings.NewReader(stream))} {
				var got []event
				lines := 0
				err := readEvents(r, func() { lines++ }, func(name, id string, data []byte) error {
					got = append(got, event{name, id, string(data)})
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("events = %q, want %q", got, want)
				}
				if lines != 11 {
					t.Errorf("received %d lines, want 11", lines)
				}
			}
		})
	}

	t.Run("an error ends the read", func(t *testing.T) {
		boom := errors.New("boom")
		calls := 0
		err := readEvents(strings.NewReader("data: 1\n\ndata: 2\n\n"), func() {}, func(string, string, []byte) error {
			calls++
			return boom
		})
		if !errors.Is(err, boom) || calls != 1 {
			t.Errorf("err = %v after %d events, want boom after 1", err, calls)
		}
	})
}
