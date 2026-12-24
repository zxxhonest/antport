//go:build linux && !no_audio

package audio

// OpenPlatformAudioSink returns ErrAudioUnavailable pending native PipeWire/ALSA PCM backend
// (kept zero-external-process; Linux device discovery works natively via /proc/asound).
func OpenPlatformAudioSink(deviceID string, fmtSpec Format) (Sink, error) {
	_ = deviceID
	_ = fmtSpec
	return nil, ErrAudioUnavailable
}

// OpenPlatformAudioSource returns ErrAudioUnavailable pending native PipeWire/ALSA PCM backend.
func OpenPlatformAudioSource(deviceID string, loopback bool, fmtSpec Format) (Source, error) {
	_ = deviceID
	_ = loopback
	_ = fmtSpec
	return nil, ErrAudioUnavailable
}
