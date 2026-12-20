//go:build darwin

package bluetooth

import "antport/internal/hub/domain"

// ScanConnectedDevices is a placeholder for macOS IOBluetooth discovery.
func ScanConnectedDevices() ([]domain.BTDeviceInfo, error) {
	return nil, nil
}
