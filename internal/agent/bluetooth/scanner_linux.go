//go:build linux

package bluetooth

import (
	"os"
	"strings"

	"antport/internal/hub/domain"
)

// ScanConnectedDevices parses /proc/bus/input/devices to discover active Bluetooth HID devices
// (Bus=0005) along with their MAC address (Uniq) and /dev/input/eventX path.
func ScanConnectedDevices() ([]domain.BTDeviceInfo, error) {
	data, err := os.ReadFile("/proc/bus/input/devices")
	if err != nil {
		return nil, err
	}
	return ParseProcInputDevices(string(data)), nil
}

// ParseProcInputDevices parses /proc/bus/input/devices content into BTDeviceInfo entries.
func ParseProcInputDevices(content string) []domain.BTDeviceInfo {
	var out []domain.BTDeviceInfo
	seen := make(map[string]int)

	blocks := strings.Split(content, "\n\n")
	for _, blk := range blocks {
		if strings.TrimSpace(blk) == "" {
			continue
		}
		var bus, vendor, product, name, uniq, handlers string
		var hasRel bool
		for _, line := range strings.Split(blk, "\n") {
			line = strings.TrimSpace(line)
			switch {
			case strings.HasPrefix(line, "I:"):
				for _, f := range strings.Fields(line[2:]) {
					switch {
					case strings.HasPrefix(f, "Bus="):
						bus = strings.TrimPrefix(f, "Bus=")
					case strings.HasPrefix(f, "Vendor="):
						vendor = domain.NormalizeUSBHexID(strings.TrimPrefix(f, "Vendor="))
					case strings.HasPrefix(f, "Product="):
						product = domain.NormalizeUSBHexID(strings.TrimPrefix(f, "Product="))
					}
				}
			case strings.HasPrefix(line, "N: Name="):
				name = strings.Trim(strings.TrimPrefix(line, "N: Name="), `"`)
			case strings.HasPrefix(line, "U: Uniq="):
				uniq = strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(line, "U: Uniq=")))
			case strings.HasPrefix(line, "H: Handlers="):
				handlers = strings.TrimPrefix(line, "H: Handlers=")
			case strings.HasPrefix(line, "B: REL="):
				hasRel = strings.TrimSpace(strings.TrimPrefix(line, "B: REL=")) != "0"
			}
		}
		// Bus=0005 is BUS_BLUETOOTH in linux/input.h.
		if bus != "0005" {
			continue
		}
		eventPath := ""
		hasKbd := strings.Contains(handlers, "kbd")
		for _, h := range strings.Fields(handlers) {
			if strings.HasPrefix(h, "event") {
				eventPath = "/dev/input/" + h
				break
			}
		}
		if name == "" {
			name = "Bluetooth HID Device"
		}
		cat := "hid"
		switch {
		case hasKbd && hasRel:
			cat = "combo"
		case hasKbd:
			cat = "keyboard"
		case hasRel:
			cat = "mouse"
		}
		mac := uniq
		if mac == "" {
			mac = "BT-" + strings.TrimPrefix(eventPath, "/dev/input/")
		}
		if idx, ok := seen[mac]; ok {
			// Merge combo keyboard/mouse reporting same MAC address.
			if out[idx].Category == "keyboard" && cat == "mouse" || out[idx].Category == "mouse" && cat == "keyboard" {
				out[idx].Category = "combo"
			}
			continue
		}
		seen[mac] = len(out)
		out = append(out, domain.BTDeviceInfo{
			MAC:       mac,
			Name:      name,
			Category:  cat,
			Connected: true,
			Paired:    true,
			HIDPath:   eventPath,
			VendorID:  vendor,
			ProductID: product,
		})
	}
	return out
}
