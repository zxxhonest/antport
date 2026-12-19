//go:build darwin && !cgo

package hid

// NewPlatformSource returns ErrNotImplemented when cross-compiling for macOS with CGO_ENABLED=0.
// Native macOS builds enable CGO automatically and compile source_darwin.go.
func NewPlatformSource() (Source, error) {
	return nil, ErrNotImplemented
}

// NewPlatformSink returns ErrNotImplemented when cross-compiling for macOS with CGO_ENABLED=0.
// Native macOS builds enable CGO automatically and compile sink_darwin.go.
func NewPlatformSink() (Sink, error) {
	return nil, ErrNotImplemented
}
