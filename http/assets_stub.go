//go:build !ui

package http

import "io/fs"

// uiFiles returns nil: the binary was built without the UI.
func uiFiles() fs.FS {
	return nil
}
