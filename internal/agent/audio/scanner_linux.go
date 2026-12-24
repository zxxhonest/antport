//go:build linux && !no_audio

package audio

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"antport/internal/hub/domain"
)

// ScanAudioDevices discovers real physical Linux audio hardware devices by parsing
// /proc/asound/cards and /proc/asound/pcm (filtering out virtual/loopback/dummy cards).
func ScanAudioDevices() ([]domain.AudioDeviceInfo, error) {
	return ScanAudioDevicesWithOptions(false)
}

// ScanAudioDevicesWithOptions discovers Linux audio devices; when includeVirtual is false,
// software/virtual cards (snd-aloop, snd-dummy, virmidi, etc.) are excluded.
func ScanAudioDevicesWithOptions(includeVirtual bool) ([]domain.AudioDeviceInfo, error) {
	cardsRaw, err := os.ReadFile("/proc/asound/cards")
	if err != nil {
		return nil, err
	}
	pcmRaw, err := os.ReadFile("/proc/asound/pcm")
	if err != nil {
		return nil, err
	}
	out := ParseProcAsound(string(cardsRaw), string(pcmRaw))
	if !includeVirtual {
		out = FilterHardwareOnly(out)
	}
	return out, nil
}

// ParseProcAsound parses /proc/asound/cards and /proc/asound/pcm contents into AudioDeviceInfo entries.
func ParseProcAsound(cardsRaw, pcmRaw string) []domain.AudioDeviceInfo {
	cardNames := make(map[int]string)
	cardDrivers := make(map[int]string)

	for _, line := range strings.Split(cardsRaw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || !strings.Contains(trimmed, "[") || !strings.Contains(trimmed, "]") {
			continue
		}
		// Example: " 1 [DAC            ]: USB-Audio - USB Audio DAC"
		fields := strings.Fields(trimmed)
		cardID, err := strconv.Atoi(fields[0])
		if err != nil {
			continue
		}
		afterColon := ""
		if idx := strings.Index(trimmed, "]:"); idx >= 0 {
			afterColon = strings.TrimSpace(trimmed[idx+2:])
		}
		driver := afterColon
		name := afterColon
		if parts := strings.SplitN(afterColon, " - ", 2); len(parts) == 2 {
			driver = strings.TrimSpace(parts[0])
			name = strings.TrimSpace(parts[1])
		}
		cardDrivers[cardID] = driver
		cardNames[cardID] = name
	}

	var out []domain.AudioDeviceInfo
	for _, line := range strings.Split(pcmRaw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// Example: "00-03: HDMI 0 : HDMI 0 : playback 1"
		//          "01-00: USB Audio : USB Audio : playback 1 : capture 1"
		parts := strings.Split(line, ":")
		if len(parts) < 3 {
			continue
		}
		idPair := strings.Split(strings.TrimSpace(parts[0]), "-")
		if len(idPair) != 2 {
			continue
		}
		cardID, err1 := strconv.Atoi(idPair[0])
		devID, err2 := strconv.Atoi(idPair[1])
		if err1 != nil || err2 != nil {
			continue
		}
		pcmName := strings.TrimSpace(parts[1])
		cardName := cardNames[cardID]
		driver := cardDrivers[cardID]
		displayName := pcmName
		if cardName != "" && !strings.Contains(strings.ToLower(pcmName), strings.ToLower(cardName)) {
			displayName = cardName + " · " + pcmName
		}
		hwPath := fmt.Sprintf("hw:%d,%d", cardID, devID)
		rest := strings.ToLower(strings.Join(parts[2:], " "))
		sysLink, _ := os.Readlink(fmt.Sprintf("/sys/class/sound/card%d/device", cardID))
		transport := ClassifyTransport(displayName+" "+pcmName, driver, false, false, sysLink)

		if strings.Contains(rest, "playback") {
			out = append(out, domain.AudioDeviceInfo{
				DeviceID:   "alsa-out-" + hwPath,
				Name:       displayName,
				Role:       "render",
				Category:   ClassifyCategory("render", displayName, -1),
				Transport:  transport,
				Connected:  true,
				SystemPath: hwPath,
			})
		}
		if strings.Contains(rest, "capture") {
			out = append(out, domain.AudioDeviceInfo{
				DeviceID:   "alsa-in-" + hwPath,
				Name:       displayName,
				Role:       "capture",
				Category:   ClassifyCategory("capture", displayName, -1),
				Transport:  transport,
				Connected:  true,
				SystemPath: hwPath,
			})
		}
	}
	return out
}
