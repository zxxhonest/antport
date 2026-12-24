package bluetooth

import "testing"

func TestWinBlueZEndianConversion(t *testing.T) {
	// ERand round-trip: LE bytes {0x08,0x07,0x06,0x05,0x04,0x03,0x02,0x01} -> 0x0102030405060708
	erandBytes := []byte{0x08, 0x07, 0x06, 0x05, 0x04, 0x03, 0x02, 0x01}
	gotRand := WinERandBytesToUint64(erandBytes)
	if gotRand != 0x0102030405060708 {
		t.Fatalf("WinERandBytesToUint64 got %#x, want 0x0102030405060708", gotRand)
	}
	backRand := Uint64ToWinERandBytes(gotRand)
	for i := range erandBytes {
		if backRand[i] != erandBytes[i] {
			t.Fatalf("Uint64ToWinERandBytes mismatch: %x vs %x", backRand, erandBytes)
		}
	}

	// EDIV round-trip.
	edivBytes := []byte{0x34, 0x12, 0x00, 0x00}
	if got := WinEDIVBytesToUint16(edivBytes); got != 0x1234 {
		t.Fatalf("WinEDIVBytesToUint16 got %#x, want 0x1234", got)
	}
	backEDIV := Uint16ToWinEDIVBytes(0x1234)
	if backEDIV[0] != 0x34 || backEDIV[1] != 0x12 {
		t.Fatalf("Uint16ToWinEDIVBytes mismatch: %x", backEDIV)
	}

	// LTK hex round-trip.
	ltkHex := "00112233445566778899AABBCCDDEEFF"
	raw, err := BlueZHexToWinKeyBytes(ltkHex)
	if err != nil || len(raw) != 16 {
		t.Fatalf("BlueZHexToWinKeyBytes err=%v len=%d", err, len(raw))
	}
	if got := WinKeyBytesToBlueZHex(raw); got != ltkHex {
		t.Fatalf("WinKeyBytesToBlueZHex=%s want %s", got, ltkHex)
	}
}
