package audio

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"strings"

	"antport/internal/hub/domain"
)

var virtualNameKeywords = []string{
	"steam streaming",
	"vb-cable",
	"cable input",
	"cable output",
	"cable in ",
	"cable out ",
	"voicemeeter",
	"virtual",
	"虚拟",
	"stereo mix",
	"立体声混音",
	"what u hear",
	"wave link",
	"oculus",
	"parsec",
	"moonlight",
	"sunshine",
	"scream",
	"spacedesk",
	"nomachine",
	"remote audio",
	"远程音频",
	"blackhole",
	"soundflower",
	"steelseries sonar",
	"nvidia broadcast",
	"krisp",
	"voicemod",
	"droidcam",
	"iriun",
	"camo microphone",
	"antport",
	"ydotool",
	"snd-aloop",
	"snd_aloop",
	"snd-dummy",
	"snd_dummy",
	"virmidi",
	"loopback",
	"aloop",
	"null sink",
	"dummy output",
}

// IsVirtualDevice returns true if an audio endpoint is backed by a software/virtual
// driver rather than a real physical hardware bus (USB, HDAudio, PCI, Bluetooth, etc.).
func IsVirtualDevice(name, enumOrDriver, instanceID string) bool {
	uEnum := strings.ToUpper(strings.TrimSpace(enumOrDriver))
	uInst := strings.ToUpper(strings.TrimSpace(instanceID))

	// Authoritative Windows/Linux bus checks.
	switch uEnum {
	case "ROOT", "UMB", "RDP", "TSBUS":
		return true
	case "SWD":
		// Pure software audio devices live under SWD without a physical USB/BTH parent.
		if !strings.Contains(uInst, "BTH") && !strings.Contains(uInst, "USB") && !strings.Contains(uInst, "HDAUDIO") {
			return true
		}
	}
	if strings.HasPrefix(uInst, "{1}.ROOT\\") || strings.HasPrefix(uInst, "ROOT\\") ||
		strings.HasPrefix(uInst, "{1}.UMB\\") || strings.HasPrefix(uInst, "UMB\\") ||
		strings.Contains(uInst, "/DEVICES/VIRTUAL/") || strings.Contains(uInst, "SND_ALOOP") ||
		strings.Contains(uInst, "SND_DUMMY") || strings.Contains(uInst, "SND_VIRMIDI") ||
		strings.Contains(uInst, "STEAMSTREAMING") {
		return true
	}

	// Name & driver fallback heuristics.
	combined := strings.ToLower(name + " " + enumOrDriver)
	for _, kw := range virtualNameKeywords {
		if strings.Contains(combined, kw) {
			return true
		}
	}
	return false
}

// ClassifyTransport determines the physical transport of an audio device from OS metadata.
func ClassifyTransport(name, enumOrDriver string, isSPDIF, isHDMI bool, instanceID ...string) string {
	inst := ""
	if len(instanceID) > 0 {
		inst = instanceID[0]
	}
	// Check virtual status first so virtual drivers never masquerade as physical buses.
	if IsVirtualDevice(name, enumOrDriver, inst) {
		return "VIRTUAL"
	}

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
	default:
		return "ANALOG"
	}
}

// FilterHardwareOnly strips software/virtual audio devices, keeping real hardware only.
func FilterHardwareOnly(devices []domain.AudioDeviceInfo) []domain.AudioDeviceInfo {
	out := make([]domain.AudioDeviceInfo, 0, len(devices))
	for _, d := range devices {
		if d.Transport == "VIRTUAL" || IsVirtualDevice(d.Name, "", d.SystemPath) {
			continue
		}
		out = append(out, d)
	}
	return out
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
