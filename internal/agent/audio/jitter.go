//go:build !no_audio

package audio

import (
	"errors"
	"sync"
)

// DefaultFormat is the standard AntPort wire PCM format (48kHz / 16-bit LE / Stereo).
// Each 5ms frame is 240 samples * 4 bytes = 960 bytes (fits inside one UDP datagram with zero IP fragmentation).
var DefaultFormat = Format{
	SampleRate: 48000,
	Channels:   2,
	BitDepth:   16,
	Codec:      "pcm_s16le",
}

const (
	// DefaultFrameBytes is 5ms of 48kHz 16-bit stereo PCM.
	DefaultFrameBytes = 960
	// ErrAudioUnavailable is returned on platforms whose native PCM backend is not yet wired.
	defaultRingCap = 192000 // ~1 second of 48kHz 16-bit stereo PCM
)

// ErrAudioUnavailable indicates a platform audio PCM backend is pending implementation.
var ErrAudioUnavailable = errors.New("audio: native PCM backend unavailable on this platform")

// JitterBuffer is a thread-safe circular byte buffer smoothing UDP audio arrival jitter.
type JitterBuffer struct {
	mu      sync.Mutex
	buf     []byte
	r, w    int
	size    int
	primed  bool
	preFill int
}

// NewJitterBuffer creates a JitterBuffer with capacity capBytes and pre-fill target preFillBytes.
func NewJitterBuffer(capBytes, preFillBytes int) *JitterBuffer {
	if capBytes <= 0 {
		capBytes = defaultRingCap
	}
	if preFillBytes <= 0 || preFillBytes > capBytes/2 {
		preFillBytes = DefaultFrameBytes * 8 // ~40ms target jitter cushion
	}
	return &JitterBuffer{
		buf:     make([]byte, capBytes),
		preFill: preFillBytes,
	}
}

// Write appends PCM bytes; if full, oldest bytes are dropped to keep latency bounded.
func (j *JitterBuffer) Write(p []byte) int {
	j.mu.Lock()
	defer j.mu.Unlock()
	capLen := len(j.buf)
	for _, b := range p {
		if j.size == capLen {
			j.r = (j.r + 1) % capLen
			j.size--
		}
		j.buf[j.w] = b
		j.w = (j.w + 1) % capLen
		j.size++
	}
	if !j.primed && j.size >= j.preFill {
		j.primed = true
	}
	return len(p)
}

// Read pulls up to len(dst) PCM bytes; returns 0 (silence) while priming.
func (j *JitterBuffer) Read(dst []byte) int {
	j.mu.Lock()
	defer j.mu.Unlock()
	if !j.primed {
		return 0
	}
	if j.size == 0 {
		j.primed = false
		return 0
	}
	n := len(dst)
	if n > j.size {
		n = j.size
	}
	capLen := len(j.buf)
	for i := 0; i < n; i++ {
		dst[i] = j.buf[j.r]
		j.r = (j.r + 1) % capLen
	}
	j.size -= n
	return n
}

// Reset clears buffered samples.
func (j *JitterBuffer) Reset() {
	j.mu.Lock()
	j.r, j.w, j.size = 0, 0, 0
	j.primed = false
	j.mu.Unlock()
}
