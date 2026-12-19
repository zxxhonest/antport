//go:build !embedweb

package web

import (
	"errors"
	"io/fs"
)

// ErrNotEmbedded is returned when antportd is compiled without -tags embedweb.
var ErrNotEmbedded = errors.New("web assets not embedded; run Vue dev server or pass --web-dir")

// Assets returns ErrNotEmbedded in decoupled development builds.
func Assets() (fs.FS, error) {
	return nil, ErrNotEmbedded
}
