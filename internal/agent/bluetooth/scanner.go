package bluetooth

import (
	"fmt"
	"strings"

	"antport/internal/hub/domain"
)

// ClassifyCoD maps a Bluetooth SIG Class-of-Device (CoD) 24-bit integer to a friendly category.
func ClassifyCoD(cod uint32) string {
	major := (cod >> 8) & 0x1F
	minor := (cod >> 2) & 0x3F
	switch major {
	case 0x05: // Peripheral (HID)
		switch (minor >> 4) & 0x03 {
		case 0x01:
			return "keyboard"
		case 0x02:
			return "mouse"
		case 0x03:
			return "combo"
		default:
			return "hid"
		}
	case 0x04: // Audio / Video
		return "audio"
	default:
		if cod == 0 {
			return "ble"
		}
		return "other"
	}
}

// BuildEndpointsForBT converts discovered connected Bluetooth devices into normalized Endpoints
// and populates each BTDeviceInfo.EndpointID so the WebUI can directly create routes from it.
func BuildEndpointsForBT(nodeID string, devices []domain.BTDeviceInfo) ([]domain.BTDeviceInfo, []domain.Endpoint) {
	outDevs := make([]domain.BTDeviceInfo, len(devices))
	copy(outDevs, devices)

	var eps []domain.Endpoint
	for i := range outDevs {
		d := &outDevs[i]
		if !d.Connected {
			continue
		}
		slug := strings.ToLower(strings.ReplaceAll(d.MAC, ":", ""))
		if slug == "" {
			slug = fmt.Sprintf("bt%d", i)
		}
		meta := map[string]string{
			"bt_mac":       d.MAC,
			"bt_category":  d.Category,
			"bt_connected": "true",
		}
		if d.HIDPath != "" {
			meta["hid_path"] = d.HIDPath
		}
		if d.VendorID != "" {
			meta["vendor_id"] = d.VendorID
		}
		if d.ProductID != "" {
			meta["product_id"] = d.ProductID
		}
		if d.SerialNumber != "" {
			meta["serial_number"] = d.SerialNumber
		}

		switch d.Category {
		case "keyboard", "mouse", "combo", "hid":
			epID := fmt.Sprintf("%s/worker/bt-%s", nodeID, slug)
			d.EndpointID = epID
			eps = append(eps, domain.Endpoint{
				EndpointID:  epID,
				NodeID:      nodeID,
				DeviceID:    d.MAC,
				Name:        d.Name,
				LogicalRole: domain.RoleWorker,
				MediaType:   domain.MediaHID,
				Direction:   domain.DirectionSource,
				Transport:   "BT_HID",
				State:       "IDLE",
				Metadata:    meta,
			})
		case "audio":
			epID := fmt.Sprintf("%s/worker/bt-audio-%s", nodeID, slug)
			d.EndpointID = epID
			eps = append(eps, domain.Endpoint{
				EndpointID:  epID,
				NodeID:      nodeID,
				DeviceID:    d.MAC,
				Name:        d.Name,
				LogicalRole: domain.RoleWorker,
				MediaType:   domain.MediaAudio,
				Direction:   domain.DirectionSink,
				Transport:   "BT_A2DP",
				State:       "IDLE",
				Metadata:    meta,
			})
		default:
			epID := fmt.Sprintf("%s/worker/bt-gatt-%s", nodeID, slug)
			d.EndpointID = epID
			eps = append(eps, domain.Endpoint{
				EndpointID:  epID,
				NodeID:      nodeID,
				DeviceID:    d.MAC,
				Name:        d.Name,
				LogicalRole: domain.RoleWorker,
				MediaType:   domain.MediaGATT,
				Direction:   domain.DirectionSource,
				Transport:   "BLE_GATT",
				State:       "IDLE",
				Metadata:    meta,
			})
		}
	}
	return outDevs, eps
}
