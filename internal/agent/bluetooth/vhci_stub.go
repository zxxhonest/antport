//go:build !linux || no_vhci || no_bt_roam

package bluetooth

import (
	"errors"
	"time"
)

// VHCIProxyStatus describes the live state of an active VHCI proxy (stub on non-Linux or -tags no_vhci).
type VHCIProxyStatus struct {
	Active        bool
	PhysicalIndex uint16
	VirtualIndex  uint16
	NativeBDAddr  string
	TargetBDAddr  string
	Manufacturer  uint16
	VendorOpcode  uint16
}

func ConfigureVHCI(mode string, physIdx int, vendorOpcodeHex string) {
	_ = mode
	_ = physIdx
	_ = vendorOpcodeHex
}

func vendorOpcodeOverride() string {
	return ""
}

func VHCIAvailable(mfg uint16) (bool, uint16, string) {
	_ = mfg
	return false, 0, ""
}

func SetVHCIEventCallbacks(onRSSI func(mac string, addrType uint8, rssi int32, source string), onConn func(entry ProxyConnEntry, connected bool)) {
	_ = onRSSI
	_ = onConn
}

func ActiveVHCIStatus() (VHCIProxyStatus, bool) {
	return VHCIProxyStatus{}, false
}

func StopActiveVHCIProxy() {}

func startOrUpdateVHCIProxy(physIdx uint16, nativeMAC string, mfg uint16, vendorOp uint16, targetMAC string) (VHCIProxyStatus, error) {
	_ = physIdx
	_ = nativeMAC
	_ = mfg
	_ = vendorOp
	_ = targetMAC
	return VHCIProxyStatus{}, errors.New("VHCI proxy is disabled in this build")
}

func proxyDisconnectAndBlock(mac string, blockSeconds int) bool {
	_ = mac
	_ = blockSeconds
	return false
}

func proxyUnblock(mac string) bool {
	_ = mac
	return false
}

func proxySetBidTap(mac string, duration time.Duration) bool {
	_ = mac
	_ = duration
	return false
}

func proxySetLowLatency(mac string, minI, maxI uint16) bool {
	_ = mac
	_ = minI
	_ = maxI
	return false
}
