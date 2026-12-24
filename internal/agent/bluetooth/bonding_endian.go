package bluetooth

import (
	"encoding/binary"
	"encoding/hex"
	"strings"
)

// ReverseBytes returns a reversed copy of b (used for Windows <-> BlueZ little-endian conversions).
func ReverseBytes(b []byte) []byte {
	out := make([]byte, len(b))
	for i := range b {
		out[i] = b[len(b)-1-i]
	}
	return out
}

// WinERandBytesToUint64 converts Windows BTHPORT ERand (8-byte little-endian binary/QWORD)
// to the uint64 decimal integer stored in BlueZ info [LongTermKey] Rand=.
func WinERandBytesToUint64(raw []byte) uint64 {
	if len(raw) == 0 {
		return 0
	}
	var buf [8]byte
	copy(buf[:], raw)
	return binary.LittleEndian.Uint64(buf[:])
}

// Uint64ToWinERandBytes converts a BlueZ ERand integer back into 8-byte Windows little-endian REG_QWORD bytes.
func Uint64ToWinERandBytes(v uint64) []byte {
	var buf [8]byte
	binary.LittleEndian.PutUint64(buf[:], v)
	return buf[:]
}

// WinEDIVBytesToUint16 converts Windows BTHPORT EDIV (2-byte or 4-byte LE) to BlueZ uint16 EDiv.
func WinEDIVBytesToUint16(raw []byte) uint16 {
	if len(raw) < 2 {
		return 0
	}
	return binary.LittleEndian.Uint16(raw[:2])
}

// Uint16ToWinEDIVBytes converts a BlueZ EDiv integer back into 4-byte Windows little-endian REG_DWORD bytes.
func Uint16ToWinEDIVBytes(v uint16) []byte {
	var buf [4]byte
	binary.LittleEndian.PutUint32(buf[:], uint32(v))
	return buf[:]
}

// WinKeyBytesToBlueZHex converts a 16-byte Windows REG_BINARY LTK/IRK into uppercase 32-char BlueZ hex.
// LTK keeps byte order as stored in Windows BTHPORT\Parameters\Keys.
func WinKeyBytesToBlueZHex(raw []byte) string {
	return strings.ToUpper(hex.EncodeToString(raw))
}

// BlueZHexToWinKeyBytes parses a 32-char uppercase hex string back to raw 16-byte REG_BINARY.
func BlueZHexToWinKeyBytes(h string) ([]byte, error) {
	clean := strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(h), " ", ""), ":", "")
	return hex.DecodeString(clean)
}
