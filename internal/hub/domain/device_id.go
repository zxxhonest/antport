package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// NormalizeUSBHexID standardizes USB/Bluetooth Vendor or Product IDs to 4-char uppercase hex.
// Windows BLE PnP strings embed a 2-hex-digit source prefix (e.g. "023151" -> "3151").
func NormalizeUSBHexID(raw string) string {
	s := strings.ToUpper(strings.TrimSpace(raw))
	s = strings.TrimPrefix(s, "0X")
	s = strings.ReplaceAll(s, ":", "")
	if len(s) == 6 && isHexString(s) && (strings.HasPrefix(s, "01") || strings.HasPrefix(s, "02")) {
		s = s[2:]
	}
	if len(s) == 4 && isHexString(s) && s != "0000" {
		return s
	}
	return ""
}

// NormalizeSerialNumber filters out empty or vendor placeholder serial strings (e.g. "0000", "N/A").
func NormalizeSerialNumber(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) < 4 {
		return ""
	}
	upper := strings.ToUpper(s)
	switch upper {
	case "DEFAULT", "UNKNOWN", "NONE", "NULL", "N/A", "NA", "SERIAL", "SERIALNUMBER",
		"SERIAL NUMBER", "1234", "12345", "123456", "1234567", "12345678", "123456789",
		"ABCDEF", "ABCDEFG", "TEST", "SAMPLE", "TO BE FILLED BY O.E.M.":
		return ""
	}
	// Reject strings consisting solely of one repeated character (e.g. "00000000", "FFFFFFFF").
	allSame := true
	for i := 1; i < len(upper); i++ {
		if upper[i] != upper[0] {
			allSame = false
			break
		}
	}
	if allSame {
		return ""
	}
	return upper
}

// BuildModelKey returns a cross-OS deterministic model fingerprint when VID and PID are known.
func BuildModelKey(vendorID, productID, name string) string {
	vid := NormalizeUSBHexID(vendorID)
	pid := NormalizeUSBHexID(productID)
	if vid == "" || pid == "" {
		return ""
	}
	normName := strings.ToLower(strings.TrimSpace(name))
	if normName == "" {
		return vid + ":" + pid
	}
	return vid + ":" + pid + ":" + normName
}

// ComputeStableDeviceID produces a deterministic cluster-wide device ID that remains stable
// across reconnects and re-pairing MAC increments:
//  1. Tier 1 ("serial"): valid GATT 0x2A25 Serial Number -> dev_sn_<sha256(vid:pid:sn)[:12]>
//  2. Tier 2 ("pnp"):    VID:PID + normalized name        -> dev_pnp_<sha256(model_key)[:12]>
//  3. Tier 3 ("mac"):    fallback normalized MAC          -> roam_<mac12>
func ComputeStableDeviceID(mac, vendorID, productID, serial, name string) (deviceID, idSource, modelKey string) {
	vid := NormalizeUSBHexID(vendorID)
	pid := NormalizeUSBHexID(productID)
	modelKey = BuildModelKey(vid, pid, name)
	if sn := NormalizeSerialNumber(serial); sn != "" {
		sum := sha256.Sum256([]byte("sn:" + vid + ":" + pid + ":" + sn))
		return "dev_sn_" + hex.EncodeToString(sum[:6]), "serial", modelKey
	}
	if modelKey != "" {
		sum := sha256.Sum256([]byte("pnp:" + modelKey))
		return "dev_pnp_" + hex.EncodeToString(sum[:6]), "pnp", modelKey
	}
	return RoamingDeviceIDForMAC(mac), "mac", ""
}

func isHexString(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return len(s) > 0
}
