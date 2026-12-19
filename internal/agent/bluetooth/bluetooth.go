package bluetooth

import "context"

// DeviceInfo describes a discovered or paired Bluetooth peripheral managed via BlueZ D-Bus (Phase 2/3).
type DeviceInfo struct {
	MAC       string
	Name      string
	Connected bool
	RSSI      int32
	Profiles  []string // "HID" | "A2DP" | "HFP" | "GATT"
}

// Adapter controls the local Bluetooth radio via OS-native D-Bus (zero external processes).
type Adapter interface {
	Address() string
	StartScan(ctx context.Context, onRSSI func(mac string, rssi int32)) error
	Connect(ctx context.Context, mac string) error
	Disconnect(ctx context.Context, mac string) error
	ImportLinkKey(ctx context.Context, mac string, key []byte) error
	ExportLinkKeys(ctx context.Context) (map[string][]byte, error)
	Close() error
}
