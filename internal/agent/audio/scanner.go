package audio

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"strings"

	"antport/internal/hub/domain"
)

// ClassifyTransport determines the physical transport of an audio device from OS metadata.
func ClassifyTransport(name, enumOrDriver string, isSPDIF, isHDMI bool) string {
	lName := strings.ToLower(name)
	lEnum := strings.ToLower(enumOrDriver)

	switch {
	case isSPDIF ||
		strings.Contains(lName, "s/pdif") || strings.Contains(lName, "spdif") ||
		strings.Contains(lName, "coax") || strings.Contains(lName, "同轴") ||
		strings.Contains(lName, "optical") || strings.Contains(lName, "光纤") ||
		strings.Contains(lName, "iec958") || strings.Contains(lName, "toslink") ||
		strings.Contains(lName, "digital output") || strings.Contains(lName, "digital audio"):
		return "SPDIF"
	case strings.Contains(lEnum, "bth") || strings.Contains(lEnum, "bluez") ||
		strings.Contains(lName, "bluetooth") || strings.Contains(lName, "蓝牙") ||
		strings.Contains(lName, "airpods") || strings.Contains(lName, "wh-1000") ||
		strings.Contains(lName, "wf-1000") || strings.Contains(lName, "buds") ||
		strings.Contains(lName, "hands-free") || strings.Contains(lName, "a2dp"):
		return "BLUETOOTH"
	case strings.Contains(lEnum, "usb") || strings.Contains(lName, "usb"):
		return "USB"
	case isHDMI || strings.Contains(lName, "hdmi") || strings.Contains(lName, "displayport") ||
		strings.Contains(lName, "nvidia high definition") || strings.Contains(lName, "amd high definition"):
		return "HDMI"
	case strings.Contains(lName, "vb-cable") || strings.Contains(lName, "voicemeeter") ||
		strings.Contains(lName, "virtual") || strings.Contains(lName, "loopback") ||
		strings.Contains(lName, "aloop") || strings.Contains(lName, "antport"):
		return "VIRTUAL"
	default:
		return "ANALOG"
	}
}

// ClassifyCategory maps role & hints to "speaker" | "headphone" | "headset" | "microphone".
func ClassifyCategory(role, name string, formFactor int) string {
	if role == "capture" {
		if formFactor == 5 || formFactor == 6 {
			return "headset"
		}
		return "microphone"
	}
	switch formFactor {
	case 3: // Headphones
		return "headphone"
	case 5, 6: // Headset / Handset
		return "headset"
	case 8: // SPDIF
		return "speaker"
	case 9: // DigitalAudioDisplayDevice (HDMI/DP)
		return "speaker"
	}
	lower := strings.ToLower(name)
	switch {
	case strings.Contains(lower, "headset") || strings.Contains(lower, "耳麦") || strings.Contains(lower, "hands-free"):
		return "headset"
	case strings.Contains(lower, "headphone") || strings.Contains(lower, "耳机") ||
		strings.Contains(lower, "airpods") || strings.Contains(lower, "buds") ||
		strings.Contains(lower, "wh-1000") || strings.Contains(lower, "wf-1000"):
		return "headphone"
	default:
		return "speaker"
	}
}

// ShortStableID creates a compact deterministic hex ID for an OS device path.
func ShortStableID(raw string) string {
	sum := sha1.Sum([]byte(raw))
	return hex.EncodeToString(sum[:6])
}

// BuildEndpointsForAudio converts discovered audio devices into standardized Endpoints
// and populates each AudioDeviceInfo.EndpointID.
func BuildEndpointsForAudio(nodeID string, devices []domain.AudioDeviceInfo) ([]domain.AudioDeviceInfo, []domain.Endpoint) {
	outDevs := make([]domain.AudioDeviceInfo, len(devices))
	copy(outDevs, devices)

	eps := make([]domain.Endpoint, 0, len(outDevs))
	for i := range outDevs {
		d := &outDevs[i]
		if !d.Connected {
			continue
		}
		slug := ShortStableID(d.Role + ":" + d.DeviceID)
		dir := domain.DirectionSink
		prefix := "aud-out"
		if d.Role == "capture" {
			dir = domain.DirectionSource
			prefix = "aud-in"
		}
		epID := fmt.Sprintf("%s/worker/%s-%s", nodeID, prefix, slug)
		d.EndpointID = epID

		transportTag := d.Transport
		if transportTag == "" {
			transportTag = "ANALOG"
		}
		meta := map[string]string{
			"audio_role":     d.Role,
			"audio_category": d.Category,
			"transport":      transportTag,
			"system_path":    d.SystemPath,
		}
		if d.IsDefault {
			meta["is_default"] = "true"
		}
		eps = append(eps, domain.Endpoint{
			EndpointID:  epID,
			NodeID:      nodeID,
			DeviceID:    d.DeviceID,
			Name:        d.Name,
			LogicalRole: domain.RoleWorker,
			MediaType:   domain.MediaAudio,
			Direction:   dir,
			Transport:   "AUDIO_" + transportTag,
			State:       "IDLE",
			Metadata:    meta,
		})
	}
	return outDevs, eps
}
