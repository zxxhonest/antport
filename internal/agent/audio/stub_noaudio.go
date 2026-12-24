//go:build no_audio

package audio

import (
	"errors"

	"antport/internal/hub/domain"
)

var DefaultFormat = Format{
	SampleRate: 48000,
	Channels:   2,
	BitDepth:   16,
	Codec:      "pcm_s16le",
}

const DefaultFrameBytes = 960

var ErrAudioDisabled = errors.New("audio subsystem disabled in this build (-tags no_audio)")

func ScanAudioDevicesWithOptions(includeVirtual bool) ([]domain.AudioDeviceInfo, error) {
	_ = includeVirtual
	return nil, nil
}

func ScanAudioDevices() ([]domain.AudioDeviceInfo, error) {
	return nil, nil
}

func OpenPlatformAudioSource(systemPath string, loopback bool, fmtSpec Format) (Source, error) {
	_ = systemPath
	_ = loopback
	_ = fmtSpec
	return nil, ErrAudioDisabled
}

func OpenPlatformAudioSink(systemPath string, fmtSpec Format) (Sink, error) {
	_ = systemPath
	_ = fmtSpec
	return nil, ErrAudioDisabled
}
