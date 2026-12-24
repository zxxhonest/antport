package bluetooth

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"
)

func TestVHCIInterceptor_MTKResetInjection(t *testing.T) {
	var gotVirt uint16
	var gotMAC string
	var gotStatus uint8
	p, err := NewProxyInterceptor(VendorOpcodeMTKSetBDAddr, "2C:0D:A7:AE:BB:8F", ProxyHooks{
		OnVirtualIndex: func(idx uint16) { gotVirt = idx },
		OnMACInjected:  func(mac string, status uint8) { gotMAC = mac; gotStatus = status },
	})
	if err != nil {
		t.Fatalf("NewProxyInterceptor: %v", err)
	}

	// 1. /dev/vhci internal notification (0xFF 0x00 idx=1) must be dropped, never sent to chip.
	toChip, vIdx := p.HandleFromHost([]byte{HCIPktVendor, 0x00, 0x01, 0x00})
	if len(toChip) != 0 || vIdx == nil || *vIdx != 1 || gotVirt != 1 {
		t.Fatalf("unexpected vendor notify handling: toChip=%d vIdx=%v gotVirt=%d", len(toChip), vIdx, gotVirt)
	}

	// 2. Host sends HCI_Reset (0x01 0x03 0x0C 0x00) -> forwarded to chip.
	resetCmd := []byte{0x01, 0x03, 0x0C, 0x00}
	toChip, _ = p.HandleFromHost(resetCmd)
	if len(toChip) != 1 || !bytes.Equal(toChip[0], resetCmd) {
		t.Fatalf("expected HCI_Reset forwarded to chip, got %x", toChip)
	}

	// 3. Chip returns HCI_Reset Command Complete -> held, vendor 0xFC1A injected!
	resetCC := []byte{0x04, 0x0E, 0x04, 0x01, 0x03, 0x0C, 0x00}
	toHost, inject := p.HandleFromChip(resetCC)
	if len(toHost) != 0 {
		t.Fatalf("expected HCI_Reset CC held until 0xFC1A finishes")
	}
	wantMACLE, _ := ParseBDAddrLE("2C:0D:A7:AE:BB:8F")
	wantInject := BuildVendorSetMACCommand(VendorOpcodeMTKSetBDAddr, wantMACLE)
	if len(inject) != 1 || !bytes.Equal(inject[0], wantInject) {
		t.Fatalf("unexpected vendor inject: got=%x want=%x", inject, wantInject)
	}

	// 4. Chip returns 0xFC1A Command Complete -> swallowed, held HCI_Reset CC released to BlueZ!
	macCC := []byte{0x04, 0x0E, 0x04, 0x01, 0x1A, 0xFC, 0x00}
	toHost, inject = p.HandleFromChip(macCC)
	if len(inject) != 0 || len(toHost) != 1 || !bytes.Equal(toHost[0], resetCC) {
		t.Fatalf("expected held HCI_Reset CC released, got toHost=%x inject=%x", toHost, inject)
	}
	if gotMAC != "2C:0D:A7:AE:BB:8F" || gotStatus != 0x00 {
		t.Fatalf("expected OnMACInjected(2C:0D:A7:AE:BB:8F, 0), got %s %d", gotMAC, gotStatus)
	}
}

func TestVHCIInterceptor_RoamingBlock_RSSI_And_AdvTap(t *testing.T) {
	var tappedRSSI int32
	var tappedSrc string
	var blockedHit string
	p, _ := NewProxyInterceptor(VendorOpcodeMTKSetBDAddr, "2C:0D:A7:AE:BB:8F", ProxyHooks{
		OnRSSI: func(mac string, addrType uint8, rssi int32, source string) {
			tappedRSSI = rssi
			tappedSrc = source
		},
		OnBlockedAttempt: func(mac string) { blockedHit = mac },
	})

	// 1. Track LE connection handle 0x0040 for V99 5.0 (F4:EE:25:4E:46:6D).
	bdLE, _ := ParseBDAddrLE("F4:EE:25:4E:46:6D")
	leConn := make([]byte, 22)
	leConn[0] = HCIPktEvent
	leConn[1] = HCIEvLEMeta
	leConn[2] = 19
	leConn[3] = HCILESubConnComplete
	leConn[4] = 0x00 // status OK
	binary.LittleEndian.PutUint16(leConn[5:7], 0x0040)
	leConn[8] = 0x01 // random
	copy(leConn[9:15], bdLE[:])
	toHost, inject := p.HandleFromChip(leConn)
	if len(toHost) != 1 || len(inject) != 0 {
		t.Fatalf("expected normal LE conn forwarded")
	}
	if conns := p.ActiveConnections(); len(conns) != 1 || conns[0].Handle != 0x0040 || conns[0].MAC != "F4:EE:25:4E:46:6D" {
		t.Fatalf("unexpected tracked conns: %+v", conns)
	}

	// 2. Intercept proxy-issued HCI_Read_RSSI reply without leaking to BlueZ.
	p.MarkPendingRSSI(0x0040)
	r61 := int8(-61)
	rssiCC := []byte{0x04, 0x0E, 0x07, 0x01, 0x05, 0x14, 0x00, 0x40, 0x00, byte(r61)}
	toHost, _ = p.HandleFromChip(rssiCC)
	if len(toHost) != 0 || tappedRSSI != -61 || tappedSrc != "hci_read_rssi" {
		t.Fatalf("expected intercepted Read_RSSI=-61, got toHost=%d rssi=%d src=%s", len(toHost), tappedRSSI, tappedSrc)
	}

	// 3. BlockMAC emits HCI_Disconnect for active handle AND suppresses immediate reconnect.
	cmds := p.BlockMAC("F4:EE:25:4E:46:6D", 5*time.Second)
	if len(cmds) != 1 || !bytes.Equal(cmds[0], BuildDisconnectCmd(0x0040, 0x13)) {
		t.Fatalf("expected HCI_Disconnect for 0x0040, got %x", cmds)
	}
	toHost, inject = p.HandleFromChip(leConn)
	if len(toHost) != 0 || len(inject) != 1 || blockedHit != "F4:EE:25:4E:46:6D" {
		t.Fatalf("expected blocked reconnect suppressed with disconnect, got toHost=%d inject=%d hit=%s", len(toHost), len(inject), blockedHit)
	}

	// 4. Passive LE Advertisement RSSI tap captures RSSI while still forwarding report to BlueZ.
	p.UnblockMAC("F4:EE:25:4E:46:6D")
	p.SetBidTap("F4:EE:25:4E:46:6D", 5*time.Second)
	r55 := int8(-55)
	adv := []byte{
		HCIPktEvent, HCIEvLEMeta, 13, HCILESubAdvReport,
		0x01,       // numReports = 1
		0x00,       // eventType
		0x01,       // addrType = random
		bdLE[0], bdLE[1], bdLE[2], bdLE[3], bdLE[4], bdLE[5],
		0x00,       // dataLen = 0
		byte(r55),  // RSSI = -55 dBm
	}
	toHost, _ = p.HandleFromChip(adv)
	if len(toHost) != 1 || tappedRSSI != -55 || tappedSrc != "le_adv" {
		t.Fatalf("expected LE adv RSSI=-55 tapped & forwarded, got toHost=%d rssi=%d src=%s", len(toHost), tappedRSSI, tappedSrc)
	}
}
