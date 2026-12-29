package main

import (
	"bytes"
	"os"
	"testing"
)

// maxReadmeLines keeps README.md short enough to read from top to bottom.
const maxReadmeLines = 250

func TestReadmeLength(t *testing.T) {
	b, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	if n := bytes.Count(b, []byte("\n")); n > maxReadmeLines {
		t.Errorf("README.md has %d lines, and may have %d. It is for someone new to realm: document a change in its guide (docs/guide), or take out what a newcomer needs less", n, maxReadmeLines)
	}
}
