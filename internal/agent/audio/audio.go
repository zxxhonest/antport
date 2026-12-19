package audio

import (
	"context"
	"time"
)

// Format describes a negotiated audio stream format (Phase 2).
type Format struct {
	SampleRate    uint32
	Channels      uint8
	BitDepth      uint8
	Codec         string // "pcm_s16le" | "pcm_s24le" | "opus"
	ExclusiveMode bool
}

// Frame represents a single timed audio packet for A2A QUIC datagram transport.
type Frame struct {
	Seq         uint32
	TimestampUS uint64
	Data        []byte
}

// Source captures audio from a local physical or loopback device (Phase 2).
type Source interface {
	ID() string
	SupportedFormats() []Format
	Open(ctx context.Context, fmt Format) error
	ReadFrame(ctx context.Context, dst []byte) (Frame, error)
	Close() error
}

// Sink outputs received audio frames to a local speaker/DAC/S/PDIF or virtual audio device (Phase 2).
type Sink interface {
	ID() string
	SupportedFormats() []Format
	Open(ctx context.Context, fmt Format, targetJitter time.Duration) error
	WriteFrame(frame Frame) error
	SetVolume(db float32) error
	Close() error
}
