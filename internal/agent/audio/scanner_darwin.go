//go:build darwin

package audio

import "antport/internal/hub/domain"

// ScanAudioDevices is a placeholder for macOS CoreAudio discovery.
func ScanAudioDevices() ([]domain.AudioDeviceInfo, error) {
	return ScanAudioDevicesWithOptions(false)
}

// ScanAudioDevicesWithOptions is a placeholder for macOS CoreAudio discovery.
func ScanAudioDevicesWithOptions(includeVirtual bool) ([]domain.AudioDeviceInfo, error) {
	_ = includeVirtual
	return nil, nil
}
