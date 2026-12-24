package bluetooth

import (
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"antport/internal/hub/domain"
)

// HCI packet indicators (Bluetooth Core Spec Vol 4, Part A).
const (
	HCIPktCommand byte = 0x01
	HCIPktACL     byte = 0x02
	HCIPktSCO     byte = 0x03
	HCIPktEvent   byte = 0x04
	HCIPktVendor  byte = 0xFF
)

// HCI command opcodes intercepted or injected by the VHCI proxy.
const (
	HCIOpDisconnect   uint16 = 0x0406
	HCIOpRejectConn   uint16 = 0x040A
	HCIOpReset        uint16 = 0x0C03
	HCIOpReadRSSI     uint16 = 0x1405
	HCIOpLEConnUpdate uint16 = 0x2013

	// Verified vendor MAC-set opcode for MediaTek (MT7921/MT7922, BT SIG manufacturer 70 / 0x0046).
	VendorOpcodeMTKSetBDAddr uint16 = 0xFC1A
)

// HCI event codes.
const (
	HCIEvConnComplete     byte = 0x03
	HCIEvConnRequest      byte = 0x04
	HCIEvDisconnComplete  byte = 0x05
	HCIEvEncryptionChange byte = 0x08
	HCIEvCmdComplete      byte = 0x0E
	HCIEvLEMeta           byte = 0x3E

	HCILESubConnComplete    byte = 0x01
	HCILESubAdvReport       byte = 0x02
	HCILESubEnhConnComplete byte = 0x0A
	HCILESubExtAdvReport    byte = 0x0D
)

// LookupVendorMACOpcode returns a verified vendor HCI opcode capable of overriding
// the controller's Public BD_ADDR immediately after HCI_Reset.
func LookupVendorMACOpcode(manufacturer uint16, overrideHex string) (opcode uint16, label string) {
	if s := strings.TrimSpace(overrideHex); s != "" {
		clean := strings.TrimPrefix(strings.TrimPrefix(strings.ToLower(s), "0x"), "0X")
		if v, err := strconv.ParseUint(clean, 16, 16); err == nil && v != 0 {
			return uint16(v), fmt.Sprintf("custom(0x%04X)", v)
		}
	}
	switch manufacturer {
	case 70: // MediaTek Inc. (0x0046) — verified on freegate (MT7921/MT7922)
		return VendorOpcodeMTKSetBDAddr, "MediaTek"
	default:
		return 0, ""
	}
}

// BuildVendorSetMACCommand builds [0x01, opLo, opHi, 0x06, macLE[0..5]].
func BuildVendorSetMACCommand(opcode uint16, macLE [6]byte) []byte {
	pkt := make([]byte, 10)
	pkt[0] = HCIPktCommand
	binary.LittleEndian.PutUint16(pkt[1:3], opcode)
	pkt[3] = 0x06
	copy(pkt[4:10], macLE[:])
	return pkt
}

// BuildDisconnectCmd builds HCI_Disconnect (0x0406).
func BuildDisconnectCmd(handle uint16, reason byte) []byte {
	pkt := make([]byte, 7)
	pkt[0] = HCIPktCommand
	binary.LittleEndian.PutUint16(pkt[1:3], HCIOpDisconnect)
	pkt[3] = 0x03
	binary.LittleEndian.PutUint16(pkt[4:6], handle&0x0FFF)
	pkt[6] = reason
	return pkt
}

// BuildRejectConnReqCmd builds HCI_Reject_Connection_Request (0x040A).
func BuildRejectConnReqCmd(bdLE [6]byte, reason byte) []byte {
	pkt := make([]byte, 11)
	pkt[0] = HCIPktCommand
	binary.LittleEndian.PutUint16(pkt[1:3], HCIOpRejectConn)
	pkt[3] = 0x07
	copy(pkt[4:10], bdLE[:])
	pkt[10] = reason
	return pkt
}

// BuildReadRSSICmd builds HCI_Read_RSSI (0x1405).
func BuildReadRSSICmd(handle uint16) []byte {
	pkt := make([]byte, 6)
	pkt[0] = HCIPktCommand
	binary.LittleEndian.PutUint16(pkt[1:3], HCIOpReadRSSI)
	pkt[3] = 0x02
	binary.LittleEndian.PutUint16(pkt[4:6], handle&0x0FFF)
	return pkt
}

// BuildLEConnUpdateCmd builds HCI_LE_Connection_Update (0x2013).
func BuildLEConnUpdateCmd(handle, minInterval, maxInterval, latency, timeout uint16) []byte {
	pkt := make([]byte, 18)
	pkt[0] = HCIPktCommand
	binary.LittleEndian.PutUint16(pkt[1:3], HCIOpLEConnUpdate)
	pkt[3] = 0x0E
	binary.LittleEndian.PutUint16(pkt[4:6], handle&0x0FFF)
	binary.LittleEndian.PutUint16(pkt[6:8], minInterval)
	binary.LittleEndian.PutUint16(pkt[8:10], maxInterval)
	binary.LittleEndian.PutUint16(pkt[10:12], latency)
	binary.LittleEndian.PutUint16(pkt[12:14], timeout)
	binary.LittleEndian.PutUint16(pkt[14:16], 0) // min CE length
	binary.LittleEndian.PutUint16(pkt[16:18], 0) // max CE length
	return pkt
}

// ProxyConnEntry tracks one live BR/EDR or LE link observed inline by the VHCI proxy.
type ProxyConnEntry struct {
	Handle      uint16
	MAC         string
	AddrType    uint8
	IsLE        bool
	ConnectedAt time.Time
}

// ProxyHooks receives real-time events from ProxyInterceptor for roaming and telemetry.
type ProxyHooks struct {
	OnVirtualIndex   func(idx uint16)
	OnMACInjected    func(mac string, status uint8)
	OnConnChanged    func(entry ProxyConnEntry, connected bool)
	OnDisconnReason  func(entry ProxyConnEntry, reason uint8)
	OnLEConnFail     func(status uint8, subevent uint8)
	OnEncChange      func(entry ProxyConnEntry, status, enabled uint8)
	OnRSSI           func(mac string, addrType uint8, rssi int32, source string)
	OnBlockedAttempt func(mac string)
}

// ProxyInterceptor is the pure-Go bidirectional HCI packet state machine that sits between
// the physical Bluetooth controller (HCI_CHANNEL_USER) and BlueZ (/dev/vhci).
//
// It performs two roles:
//  1. Public BD_ADDR override by intercepting HCI_Reset (0x0C03) Command Complete and injecting
//     the controller's vendor MAC-set opcode (e.g. MTK 0xFC1A) before releasing Reset to BlueZ.
//  2. Inline AP roaming/migration primitives: connection-handle tracking, timed anti-bounce
//     device blocking, passive BLE advertisement RSSI tapping, and intercepted HCI_Read_RSSI.
type ProxyInterceptor struct {
	mu             sync.Mutex
	vendorOpcode   uint16
	targetMACLE    [6]byte
	targetMACStr   string
	hasTargetMAC   bool
	waitingResetCC bool
	waitingMACCC   bool
	heldResetEvt   []byte

	conns       map[uint16]ProxyConnEntry
	blocked     map[string]time.Time
	pendingRSSI map[uint16]int
	bidTapMAC   string
	bidTapUntil time.Time
	hooks       ProxyHooks
}

// NewProxyInterceptor constructs a ProxyInterceptor with optional vendor opcode and target MAC.
func NewProxyInterceptor(vendorOpcode uint16, targetMAC string, hooks ProxyHooks) (*ProxyInterceptor, error) {
	p := &ProxyInterceptor{
		vendorOpcode: vendorOpcode,
		conns:        make(map[uint16]ProxyConnEntry),
		blocked:      make(map[string]time.Time),
		pendingRSSI:  make(map[uint16]int),
		hooks:        hooks,
	}
	if strings.TrimSpace(targetMAC) != "" {
		if err := p.SetTargetMAC(targetMAC); err != nil {
			return nil, err
		}
	}
	return p, nil
}

// SetTargetMAC updates the Public BD_ADDR injected on the next HCI_Reset cycle.
func (p *ProxyInterceptor) SetTargetMAC(mac string) error {
	norm := domain.NormalizeMAC(mac)
	if !domain.IsValidPublicMAC(norm) {
		return fmt.Errorf("invalid Public BD_ADDR %q", mac)
	}
	le, err := ParseBDAddrLE(norm)
	if err != nil {
		return err
	}
	p.mu.Lock()
	p.targetMACLE = le
	p.targetMACStr = norm
	p.hasTargetMAC = true
	p.mu.Unlock()
	return nil
}

// TargetMAC returns the configured target Public BD_ADDR.
func (p *ProxyInterceptor) TargetMAC() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.targetMACStr
}

// BlockMAC suppresses reconnects from mac for duration (anti-bounce cooldown during AP handover)
// and returns HCI_Disconnect commands for any currently active handles matching mac.
func (p *ProxyInterceptor) BlockMAC(mac string, duration time.Duration) [][]byte {
	norm := domain.NormalizeMAC(mac)
	if norm == "" {
		return nil
	}
	p.mu.Lock()
	if duration > 0 {
		p.blocked[norm] = time.Now().Add(duration)
	} else {
		p.blocked[norm] = time.Now().Add(24 * time.Hour)
	}
	var cmds [][]byte
	for handle, entry := range p.conns {
		if entry.MAC == norm {
			cmds = append(cmds, BuildDisconnectCmd(handle, 0x13))
		}
	}
	p.mu.Unlock()
	return cmds
}

// UnblockMAC lifts the anti-bounce suppression for mac immediately.
func (p *ProxyInterceptor) UnblockMAC(mac string) {
	norm := domain.NormalizeMAC(mac)
	p.mu.Lock()
	delete(p.blocked, norm)
	p.mu.Unlock()
}

// SetBidTap enables passive LE advertisement RSSI tapping for mac ("*" matches any device).
func (p *ProxyInterceptor) SetBidTap(mac string, duration time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if mac == "" {
		p.bidTapMAC = ""
		p.bidTapUntil = time.Time{}
		return
	}
	if mac == "*" {
		p.bidTapMAC = "*"
	} else {
		p.bidTapMAC = domain.NormalizeMAC(mac)
	}
	if duration > 0 {
		p.bidTapUntil = time.Now().Add(duration)
	} else {
		p.bidTapUntil = time.Time{}
	}
}

// ActiveConnections snapshots live BR/EDR and LE handles tracked through the proxy.
func (p *ProxyInterceptor) ActiveConnections() []ProxyConnEntry {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]ProxyConnEntry, 0, len(p.conns))
	for _, e := range p.conns {
		out = append(out, e)
	}
	return out
}

// MarkPendingRSSI records that the proxy itself injected HCI_Read_RSSI for handle,
// so the Command Complete event will be swallowed from BlueZ and forwarded to OnRSSI.
func (p *ProxyInterceptor) MarkPendingRSSI(handle uint16) {
	p.mu.Lock()
	p.pendingRSSI[handle&0x0FFF]++
	p.mu.Unlock()
}

// HandleFromHost processes one packet traveling from /dev/vhci (BlueZ/kernel) toward the physical chip.
func (p *ProxyInterceptor) HandleFromHost(pkt []byte) (toChip [][]byte, virtualIdx *uint16) {
	if len(pkt) == 0 {
		return nil, nil
	}
	// Drop /dev/vhci internal vendor notifications (0xFF) so they never hit the physical chip.
	if pkt[0] == HCIPktVendor {
		var cb func(uint16)
		if len(pkt) >= 4 && pkt[1] == 0x00 {
			idx := binary.LittleEndian.Uint16(pkt[2:4])
			virtualIdx = &idx
			p.mu.Lock()
			cb = p.hooks.OnVirtualIndex
			p.mu.Unlock()
			if cb != nil {
				cb(idx)
			}
		}
		return nil, virtualIdx
	}

	if len(pkt) == 4 && pkt[0] == HCIPktCommand && binary.LittleEndian.Uint16(pkt[1:3]) == HCIOpReset && pkt[3] == 0x00 {
		p.mu.Lock()
		p.waitingResetCC = true
		p.waitingMACCC = false
		p.heldResetEvt = nil
		p.mu.Unlock()
	}

	cp := make([]byte, len(pkt))
	copy(cp, pkt)
	return [][]byte{cp}, nil
}

// HandleFromChip processes one packet traveling from the physical chip toward /dev/vhci (BlueZ/kernel).
func (p *ProxyInterceptor) HandleFromChip(pkt []byte) (toHost [][]byte, injectToChip [][]byte) {
	if len(pkt) == 0 {
		return nil, nil
	}
	if pkt[0] != HCIPktEvent || len(pkt) < 3 {
		cp := make([]byte, len(pkt))
		copy(cp, pkt)
		return [][]byte{cp}, nil
	}

	evCode := pkt[1]
	switch evCode {
	case HCIEvCmdComplete:
		if len(pkt) >= 7 {
			op := binary.LittleEndian.Uint16(pkt[4:6])
			status := pkt[6]

			// 1. Intercept HCI_Reset (0x0C03) completion and inject vendor MAC command first.
			p.mu.Lock()
			if p.waitingResetCC && op == HCIOpReset && p.hasTargetMAC && p.vendorOpcode != 0 {
				p.waitingResetCC = false
				if status == 0x00 {
					held := make([]byte, len(pkt))
					copy(held, pkt)
					p.heldResetEvt = held
					p.waitingMACCC = true
					cmd := BuildVendorSetMACCommand(p.vendorOpcode, p.targetMACLE)
					p.mu.Unlock()
					return nil, [][]byte{cmd}
				}
			}
			// 2. Swallow vendor set-MAC completion and release the held HCI_Reset completion.
			if p.waitingMACCC && op == p.vendorOpcode {
				p.waitingMACCC = false
				held := p.heldResetEvt
				p.heldResetEvt = nil
				mac := p.targetMACStr
				cb := p.hooks.OnMACInjected
				p.mu.Unlock()
				if cb != nil {
					cb(mac, status)
				}
				if held != nil {
					return [][]byte{held}, nil
				}
				return nil, nil
			}
			// 3. Intercept proxy-injected HCI_Read_RSSI (0x1405) completion.
			if op == HCIOpReadRSSI && len(pkt) >= 10 {
				handle := binary.LittleEndian.Uint16(pkt[7:9]) & 0x0FFF
				if cnt := p.pendingRSSI[handle]; cnt > 0 {
					if cnt == 1 {
						delete(p.pendingRSSI, handle)
					} else {
						p.pendingRSSI[handle] = cnt - 1
					}
					entry, tracked := p.conns[handle]
					cb := p.hooks.OnRSSI
					p.mu.Unlock()
					if status == 0x00 && tracked && cb != nil {
						cb(entry.MAC, entry.AddrType, int32(int8(pkt[9])), "hci_read_rssi")
					}
					return nil, nil
				}
			}
			p.mu.Unlock()
		}

	case HCIEvConnRequest:
		if len(pkt) >= 9 {
			var bd [6]byte
			copy(bd[:], pkt[3:9])
			mac := FormatBDAddrLE(bd)
			if p.isBlocked(mac) {
				p.notifyBlocked(mac)
				return nil, [][]byte{BuildRejectConnReqCmd(bd, 0x0D)}
			}
		}

	case HCIEvConnComplete:
		if len(pkt) >= 12 && pkt[3] == 0x00 {
			handle := binary.LittleEndian.Uint16(pkt[4:6]) & 0x0FFF
			var bd [6]byte
			copy(bd[:], pkt[6:12])
			mac := FormatBDAddrLE(bd)
			if p.isBlocked(mac) {
				p.notifyBlocked(mac)
				return nil, [][]byte{BuildDisconnectCmd(handle, 0x13)}
			}
			entry := ProxyConnEntry{Handle: handle, MAC: mac, AddrType: MgmtAddrBREDR, IsLE: false, ConnectedAt: time.Now().UTC()}
			p.recordConn(entry)
		}

	case HCIEvDisconnComplete:
		if len(pkt) >= 7 {
			handle := binary.LittleEndian.Uint16(pkt[4:6]) & 0x0FFF
			if pkt[3] == 0x00 {
				reason := pkt[6]
				if entry, ok := p.removeConn(handle); ok {
					p.mu.Lock()
					cb := p.hooks.OnDisconnReason
					p.mu.Unlock()
					if cb != nil {
						cb(entry, reason)
					}
				}
			}
		}

	case HCIEvEncryptionChange:
		if len(pkt) >= 7 {
			status := pkt[3]
			handle := binary.LittleEndian.Uint16(pkt[4:6]) & 0x0FFF
			enabled := pkt[6]
			p.mu.Lock()
			entry, ok := p.conns[handle]
			cb := p.hooks.OnEncChange
			p.mu.Unlock()
			if ok && cb != nil {
				cb(entry, status, enabled)
			}
		}

	case HCIEvLEMeta:
		if len(pkt) >= 4 {
			sub := pkt[3]
			switch sub {
			case HCILESubConnComplete:
				if len(pkt) >= 15 {
					if pkt[4] != 0x00 {
						p.mu.Lock()
						cb := p.hooks.OnLEConnFail
						p.mu.Unlock()
						if cb != nil {
							cb(pkt[4], sub)
						}
					} else {
						handle := binary.LittleEndian.Uint16(pkt[5:7]) & 0x0FFF
						addrType := pkt[8]
						var bd [6]byte
						copy(bd[:], pkt[9:15])
						mac := FormatBDAddrLE(bd)
						if p.isBlocked(mac) {
							p.notifyBlocked(mac)
							return nil, [][]byte{BuildDisconnectCmd(handle, 0x13)}
						}
						entry := ProxyConnEntry{Handle: handle, MAC: mac, AddrType: toMgmtLEAddrType(addrType), IsLE: true, ConnectedAt: time.Now().UTC()}
						p.recordConn(entry)
					}
				}
			case HCILESubEnhConnComplete:
				if len(pkt) >= 15 {
					if pkt[4] != 0x00 {
						p.mu.Lock()
						cb := p.hooks.OnLEConnFail
						p.mu.Unlock()
						if cb != nil {
							cb(pkt[4], sub)
						}
					} else {
						handle := binary.LittleEndian.Uint16(pkt[5:7]) & 0x0FFF
						addrType := pkt[8]
						var bd [6]byte
						copy(bd[:], pkt[9:15])
						mac := FormatBDAddrLE(bd)
						if p.isBlocked(mac) {
							p.notifyBlocked(mac)
							return nil, [][]byte{BuildDisconnectCmd(handle, 0x13)}
						}
						entry := ProxyConnEntry{Handle: handle, MAC: mac, AddrType: toMgmtLEAddrType(addrType), IsLE: true, ConnectedAt: time.Now().UTC()}
						p.recordConn(entry)
					}
				}
			case HCILESubAdvReport:
				p.tapLEAdvReports(pkt[4:])
			case HCILESubExtAdvReport:
				p.tapLEExtAdvReports(pkt[4:])
			}
		}
	}

	cp := make([]byte, len(pkt))
	copy(cp, pkt)
	return [][]byte{cp}, nil
}

func (p *ProxyInterceptor) isBlocked(mac string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	exp, ok := p.blocked[mac]
	if !ok {
		return false
	}
	if time.Now().After(exp) {
		delete(p.blocked, mac)
		return false
	}
	return true
}

func (p *ProxyInterceptor) notifyBlocked(mac string) {
	p.mu.Lock()
	cb := p.hooks.OnBlockedAttempt
	p.mu.Unlock()
	if cb != nil {
		cb(mac)
	}
}

func (p *ProxyInterceptor) recordConn(entry ProxyConnEntry) {
	p.mu.Lock()
	p.conns[entry.Handle] = entry
	cb := p.hooks.OnConnChanged
	p.mu.Unlock()
	if cb != nil {
		cb(entry, true)
	}
}

func (p *ProxyInterceptor) removeConn(handle uint16) (ProxyConnEntry, bool) {
	p.mu.Lock()
	entry, ok := p.conns[handle]
	delete(p.conns, handle)
	delete(p.pendingRSSI, handle)
	cb := p.hooks.OnConnChanged
	p.mu.Unlock()
	if ok && cb != nil {
		cb(entry, false)
	}
	return entry, ok
}

func (p *ProxyInterceptor) tapLEAdvReports(body []byte) {
	if len(body) < 1 {
		return
	}
	p.mu.Lock()
	tap := p.bidTapMAC
	until := p.bidTapUntil
	cb := p.hooks.OnRSSI
	if tap != "" && !until.IsZero() && time.Now().After(until) {
		p.bidTapMAC = ""
		tap = ""
	}
	p.mu.Unlock()
	if tap == "" || cb == nil {
		return
	}

	num := int(body[0])
	// Bluetooth spec legacy LE Advertising Report uses array-of-fields layout.
	off := 1
	if off+num*(1+1+6+1) > len(body) {
		return
	}
	addrTypes := body[off+num : off+2*num]
	addrsStart := off + 2*num
	lensStart := addrsStart + 6*num
	dataOff := lensStart + num
	dataLens := body[lensStart : lensStart+num]
	totalData := 0
	for _, dl := range dataLens {
		totalData += int(dl)
	}
	rssiStart := dataOff + totalData
	if rssiStart+num > len(body) {
		return
	}
	for i := 0; i < num; i++ {
		var bd [6]byte
		copy(bd[:], body[addrsStart+i*6:addrsStart+(i+1)*6])
		mac := FormatBDAddrLE(bd)
		if tap == "*" || mac == tap {
			rssi := int32(int8(body[rssiStart+i]))
			cb(mac, toMgmtLEAddrType(addrTypes[i]), rssi, "le_adv")
		}
	}
}

func (p *ProxyInterceptor) tapLEExtAdvReports(body []byte) {
	if len(body) < 1 {
		return
	}
	p.mu.Lock()
	tap := p.bidTapMAC
	until := p.bidTapUntil
	cb := p.hooks.OnRSSI
	if tap != "" && !until.IsZero() && time.Now().After(until) {
		p.bidTapMAC = ""
		tap = ""
	}
	p.mu.Unlock()
	if tap == "" || cb == nil {
		return
	}

	num := int(body[0])
	off := 1
	for i := 0; i < num; i++ {
		if off+24 > len(body) {
			return
		}
		addrType := body[off+2]
		var bd [6]byte
		copy(bd[:], body[off+3:off+9])
		rssi := int32(int8(body[off+13]))
		dataLen := int(body[off+23])
		off += 24 + dataLen
		if off > len(body) {
			return
		}
		mac := FormatBDAddrLE(bd)
		if tap == "*" || mac == tap {
			cb(mac, toMgmtLEAddrType(addrType), rssi, "le_adv")
		}
	}
}

func toMgmtLEAddrType(hciType uint8) uint8 {
	if hciType == 0x01 || hciType == 0x03 {
		return MgmtAddrLERandom
	}
	return MgmtAddrLEPublic
}
