package bluetooth

import "strings"

// hidOverGATTServiceUUID is the standard Bluetooth SIG HID over GATT (HoG) service UUID.
// On Windows 10/11, this child devnode (BTHLEDevice\{00001812-...}) cannot be disabled via
// CM_Disable_DevNode, so its subtree is removed during disconnect cooldown and re-scanned on restore.
const hidOverGATTServiceUUID = "{00001812-0000-1000-8000-00805F9B34FB}"

// IsHIDOverGATTInstanceID reports whether a Windows PnP child instance ID represents
// a BLE HID over GATT service node.
func IsHIDOverGATTInstanceID(instID string) bool {
	return strings.Contains(strings.ToUpper(instID), hidOverGATTServiceUUID)
}

// ClassifyBLEGATTChildren splits a BTHLE\DEV_<MAC> node's children into HID-over-GATT
// service nodes (to remove via subtree removal) and other GATT service nodes (to disable temporarily).
func ClassifyBLEGATTChildren(childInstIDs []string) (hidIDs, otherIDs []string) {
	for _, id := range childInstIDs {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			continue
		}
		if IsHIDOverGATTInstanceID(trimmed) {
			hidIDs = append(hidIDs, trimmed)
		} else {
			otherIDs = append(otherIDs, trimmed)
		}
	}
	return hidIDs, otherIDs
}
