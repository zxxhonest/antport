package bluetooth

import (
	"encoding/binary"
	"strings"
	"testing"

	"antport/internal/hub/domain"
)

func TestBDAddrLERoundTrip(t *testing.T) {
	in := "c2-4a-7e-91-3b-05"
	le, err := ParseBDAddrLE(in)
	if err != nil {
		t.Fatalf("ParseBDAddrLE: %v", err)
	}
	want := [6]byte{0x05, 0x3B, 0x91, 0x7E, 0x4A, 0xC2}
	if le != want {
		t.Fatalf("got %x, want %x", le, want)
	}
	if got := FormatBDAddrLE(le); got != "C2:4A:7E:91:3B:05" {
		t.Fatalf("FormatBDAddrLE=%s, want C2:4A:7E:91:3B:05", got)
	}
}

func TestMgmtCmdAndInfoDecode(t *testing.T) {
	bd, _ := ParseBDAddrLE("AA:BB:CC:DD:EE:FF")
	pkt := EncodeMgmtCmd(MgmtOpSetStaticAddress, 0, bd[:])
	op, idx, pLen, ok := DecodeMgmtHeader(pkt)
	if !ok || op != MgmtOpSetStaticAddress || idx != 0 || pLen != 6 {
		t.Fatalf("unexpected header: op=%#x idx=%d len=%d ok=%v", op, idx, pLen, ok)
	}

	raw := make([]byte, 280)
	copy(raw[0:6], bd[:])
	raw[6] = 0x0B // BT 5.2
	binary.LittleEndian.PutUint16(raw[7:9], 0x0002)
	binary.LittleEndian.PutUint32(raw[9:13], MgmtSettingPowered|MgmtSettingLE|MgmtSettingStaticAddress)
	binary.LittleEndian.PutUint32(raw[13:17], MgmtSettingPowered|MgmtSettingLE|MgmtSettingStaticAddress)
	copy(raw[20:], "freegate-bt\x00")

	info, err := ParseMgmtReadInfo(0, raw)
	if err != nil {
		t.Fatalf("ParseMgmtReadInfo: %v", err)
	}
	if info.Address != "AA:BB:CC:DD:EE:FF" || info.Name != "freegate-bt" || info.Version != 0x0B {
		t.Fatalf("unexpected info: %+v", info)
	}

	// Case 1: supports static random AND public (via READ_CONFIG_INFO option bit).
	capBoth := EvalMgmtCapability(info, []uint16{MgmtOpSetStaticAddress, MgmtOpSetPublicAddress}, MgmtOptionPublicAddress, 0, true, "C2:4A:7E:91:3B:05")
	if !capBoth.CanSetStaticAddr || !capBoth.CanSetPublicAddr {
		t.Fatalf("expected both static & public supported, got %+v", capBoth)
	}
	if capBoth.ActiveBDAddr != "C2:4A:7E:91:3B:05" || capBoth.ActiveAddrType != "random" {
		t.Fatalf("expected active static random addr, got %+v", capBoth)
	}

	// Case 2: supports static random only (typical cheap USB dongle without set_bdaddr driver hook).
	capStaticOnly := EvalMgmtCapability(info, []uint16{MgmtOpSetStaticAddress, MgmtOpSetPublicAddress}, 0, 0, true, "")
	if !capStaticOnly.CanSetStaticAddr || capStaticOnly.CanSetPublicAddr {
		t.Fatalf("expected static=true public=false, got %+v", capStaticOnly)
	}
}

func TestBlueZInfoAndLoadKeyEncoding(t *testing.T) {
	st := domain.BondingState{
		DeviceMAC:     "F4:EE:25:4E:46:6D",
		ClusterMAC:    "C2:4A:7E:91:3B:05",
		AddressType:   "random",
		LTKHex:        "00112233445566778899AABBCCDDEEFF",
		ERand:         123456789,
		EDIV:          42,
		KeySize:       16,
		Authenticated: true,
		IRKHex:        "FFEEDDCCBBAA99887766554433221100",
	}
	ini := FormatBlueZInfo(st)
	if !strings.Contains(ini, "AddressType=static\n") {
		t.Fatalf("expected AddressType=static in BlueZ info, got:\n%s", ini)
	}
	if !strings.Contains(ini, "SupportedTechnologies=LE;") {
		t.Fatalf("expected SupportedTechnologies=LE; in BlueZ info, got:\n%s", ini)
	}
	if fixed := FormatBlueZInfo(domain.BondingState{BlueZInfo: "[General]\nAddressType=random\n"}); !strings.Contains(fixed, "AddressType=static") {
		t.Fatalf("expected raw AddressType=random normalized to static, got:\n%s", fixed)
	}
	parsed, err := ParseBlueZInfo(ini)
	if err != nil {
		t.Fatalf("ParseBlueZInfo: %v", err)
	}
	if parsed.AddressType != "random" || MgmtAddrTypeFromString("static") != MgmtAddrLERandom {
		t.Fatalf("expected canonical random & MgmtAddrLERandom, got %+v", parsed)
	}
	if parsed.LTKHex != st.LTKHex || parsed.IRKHex != st.IRKHex || parsed.EDIV != 42 || parsed.ERand != 123456789 || !parsed.Authenticated {
		t.Fatalf("BlueZ round-trip mismatch: %+v", parsed)
	}

	ltkBuf, err := EncodeLoadLTKParams(false, []domain.BondingState{st})
	if err != nil || len(ltkBuf) != 3+36 {
		t.Fatalf("EncodeLoadLTKParams len=%d err=%v", len(ltkBuf), err)
	}
	if ltkBuf[3+7] != MgmtLTKAuth {
		t.Fatalf("expected legacy authenticated LTK type 0x01, got 0x%02x", ltkBuf[3+7])
	}
	// Verify direct str2buf LTK byte order matching BlueZ src/adapter.c load_ltks.
	if ltkBuf[3+20] != 0x00 || ltkBuf[3+35] != 0xFF {
		t.Fatalf("expected direct LTK byte order, got first=%x last=%x", ltkBuf[3+20], ltkBuf[3+35])
	}

	// LE Secure Connections LTK (EDIV=0, ERand=0) must use P-256 type (0x02/0x03).
	scAuth := st
	scAuth.EDIV = 0
	scAuth.ERand = 0
	scBuf, err := EncodeLoadLTKParams(false, []domain.BondingState{scAuth})
	if err != nil || scBuf[3+7] != MgmtLTKP256Auth {
		t.Fatalf("expected LE SC authenticated LTK type 0x03, got type=0x%02x err=%v", scBuf[3+7], err)
	}
	scUnauth := scAuth
	scUnauth.Authenticated = false
	scUBuf, err := EncodeLoadLTKParams(false, []domain.BondingState{scUnauth})
	if err != nil || scUBuf[3+7] != MgmtLTKP256Unauth {
		t.Fatalf("expected LE SC unauthenticated LTK type 0x02, got type=0x%02x err=%v", scUBuf[3+7], err)
	}

	irkBuf, err := EncodeLoadIRKParams([]domain.BondingState{st})
	if err != nil || len(irkBuf) != 2+23 {
		t.Fatalf("EncodeLoadIRKParams len=%d err=%v", len(irkBuf), err)
	}
	if irkBuf[2+7] != 0xFF || irkBuf[2+22] != 0x00 {
		t.Fatalf("expected direct IRK byte order, got first=%x last=%x", irkBuf[2+7], irkBuf[2+22])
	}
}

func TestMgmtDeviceFoundParse(t *testing.T) {
	bd, _ := ParseBDAddrLE("F4:EE:25:4E:46:6D")
	ev := make([]byte, 14)
	copy(ev[0:6], bd[:])
	ev[6] = MgmtAddrLERandom
	rssi := int8(-63)
	ev[7] = byte(rssi)
	mac, at, gotRSSI, _, err := ParseMgmtDeviceFound(ev)
	if err != nil {
		t.Fatalf("ParseMgmtDeviceFound: %v", err)
	}
	if mac != "F4:EE:25:4E:46:6D" || at != MgmtAddrLERandom || gotRSSI != -63 {
		t.Fatalf("unexpected device found: mac=%s type=%d rssi=%d", mac, at, gotRSSI)
	}
}
