package roaming

import (
	"strings"

	"antport/internal/hub/domain"
)

// StripRoamingDevicesFromNode returns a copy of node with any peripheral whose normalized MAC
// belongs to the cluster-owned roaming pool removed from BluetoothDevices and Bluetooth AudioDevices.
// Note: node.Endpoints is kept intact so route coordination and historical display names keep working.
func StripRoamingDevicesFromNode(node domain.AgentNode, roamingMACs map[string]struct{}) domain.AgentNode {
	if len(roamingMACs) == 0 {
		return node
	}

	removedEPs := make(map[string]struct{})
	if len(node.BluetoothDevices) > 0 {
		kept := make([]domain.BTDeviceInfo, 0, len(node.BluetoothDevices))
		for _, bt := range node.BluetoothDevices {
			if _, isRoaming := roamingMACs[domain.NormalizeMAC(bt.MAC)]; isRoaming {
				if bt.EndpointID != "" {
					removedEPs[bt.EndpointID] = struct{}{}
				}
				continue
			}
			kept = append(kept, bt)
		}
		node.BluetoothDevices = kept
	}

	if len(node.AudioDevices) > 0 {
		epMAC := make(map[string]string, len(node.Endpoints))
		for _, ep := range node.Endpoints {
			if ep.Metadata != nil {
				if mac := ep.Metadata["mac"]; mac != "" {
					epMAC[ep.EndpointID] = domain.NormalizeMAC(mac)
				}
			}
		}
		kept := make([]domain.AudioDeviceInfo, 0, len(node.AudioDevices))
		for _, aud := range node.AudioDevices {
			if aud.Transport == "BLUETOOTH" {
				if _, hit := removedEPs[aud.EndpointID]; hit {
					continue
				}
				if mac, ok := epMAC[aud.EndpointID]; ok {
					if _, isRoaming := roamingMACs[mac]; isRoaming {
						continue
					}
				}
				if aud.DeviceID != "" {
					if _, isRoaming := roamingMACs[domain.NormalizeMAC(aud.DeviceID)]; isRoaming {
						continue
					}
				}
				if mac := extractMACFromText(aud.SystemPath); mac != "" {
					if _, isRoaming := roamingMACs[mac]; isRoaming {
						continue
					}
				}
			}
			kept = append(kept, aud)
		}
		node.AudioDevices = kept
	}

	return node
}

func extractMACFromText(s string) string {
	upper := strings.ToUpper(s)
	// Look for compact 12-hex Bluetooth address patterns often embedded in Windows/Linux audio paths (e.g. DEV_F4EE254E466D).
	for _, prefix := range []string{"DEV_", "BT_", "BTH_"} {
		idx := strings.Index(upper, prefix)
		if idx >= 0 && idx+len(prefix)+12 <= len(upper) {
			cand := upper[idx+len(prefix) : idx+len(prefix)+12]
			if isHex12(cand) {
				return domain.NormalizeMAC(cand)
			}
		}
	}
	return ""
}

func isHex12(s string) bool {
	if len(s) != 12 {
		return false
	}
	for i := 0; i < 12; i++ {
		c := s[i]
		isDigit := c >= '0' && c <= '9'
		isUpperHex := c >= 'A' && c <= 'F'
		if !isDigit && !isUpperHex {
			return false
		}
	}
	return true
}
