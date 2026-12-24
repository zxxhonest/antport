//go:build darwin && !no_audio

package audio

// OpenPlatformAudioSink returns ErrAudioUnavailable pending macOS CoreAudio backend.
func OpenPlatformAudioSink(deviceID string, fmtSpec Format) (Sink, error) {
	_ = deviceID
	_ = fmtSpec
	return nil, ErrAudioUnavailable
}

// OpenPlatformAudioSource returns ErrAudioUnavailable pending macOS CoreAudio backend.
func OpenPlatformAudioSource(deviceID string, loopback bool, fmtSpec Format) (Source, error) {
	_ = deviceID
	_ = loopback
	_ = fmtSpec
	return nil, ErrAudioUnavailable
}
