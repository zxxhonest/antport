//go:build linux && !no_vhci && !no_bt_roam

package bluetooth

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"antport/internal/hub/domain"
)

const (
	hciChannelUser = 1
	vhciDevicePath = "/dev/vhci"

	pollIN   int16 = 0x0001
	pollERR  int16 = 0x0008
	pollHUP  int16 = 0x0010
	pollNVAL int16 = 0x0020
)

type unixPollFD struct {
	Fd      int32
	Events  int16
	Revents int16
}

// VHCIProxyStatus describes the live state of an active in-process VHCI proxy bridge.
type VHCIProxyStatus struct {
	Active        bool
	PhysicalIndex uint16
	VirtualIndex  uint16
	NativeBDAddr  string
	TargetBDAddr  string
	Manufacturer  uint16
	VendorOpcode  uint16
}

// VHCIProxy bridges a physical Linux Bluetooth controller (HCI_CHANNEL_USER) to a virtual
// BlueZ Primary controller (/dev/vhci) entirely in Pure Go (zero Python / helper processes).
type VHCIProxy struct {
	mu          sync.Mutex
	hciFD       int
	vhciFD      int
	physIdx     uint16
	virtIdx     uint16
	hasVirtIdx  bool
	nativeMAC   string
	mfg         uint16
	vendorOp    uint16
	interceptor *ProxyInterceptor
	writeMu     sync.Mutex

	virtCh   chan uint16
	macResCh chan uint8

	running atomic.Bool
	stopCh  chan struct{}
	doneCh  chan struct{}
	rssiFn  func(mac string, addrType uint8, rssi int32, source string)
	connFn  func(entry ProxyConnEntry, connected bool)
}

var (
	globalVHCIProxyMu sync.Mutex
	globalVHCIProxy   *VHCIProxy
	vhciMode          = "auto"
	vhciOverrideOp    = ""
	vhciForcePhysIdx  = -1
	lastModLoadTry    time.Time
)

// ConfigureVHCI sets runtime options for the Linux VHCI proxy layer.
func ConfigureVHCI(mode string, physIdx int, vendorOpcodeHex string) {
	globalVHCIProxyMu.Lock()
	defer globalVHCIProxyMu.Unlock()
	if mode != "" {
		vhciMode = mode
	}
	vhciForcePhysIdx = physIdx
	vhciOverrideOp = vendorOpcodeHex
}

func vendorOpcodeOverride() string {
	globalVHCIProxyMu.Lock()
	defer globalVHCIProxyMu.Unlock()
	return vhciOverrideOp
}

// VHCIAvailable checks whether /dev/vhci is accessible and whether the controller manufacturer
// (or user override) has a verified vendor MAC-set HCI opcode.
func VHCIAvailable(mfg uint16) (available bool, opcode uint16, reason string) {
	globalVHCIProxyMu.Lock()
	mode := vhciMode
	override := vhciOverrideOp
	globalVHCIProxyMu.Unlock()

	if mode == "off" {
		return false, 0, "已通过配置禁用 VHCI 代理"
	}
	op, _ := LookupVendorMACOpcode(mfg, override)
	if op == 0 {
		return false, 0, fmt.Sprintf("暂未内置厂商 ID=%d 的 Public MAC 注入指令（可通过 --vhci-vendor-opcode 指定）", mfg)
	}
	f, err := os.OpenFile(vhciDevicePath, os.O_RDWR, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if os.Geteuid() == 0 {
				if loadErr := ensureVHCIModule(); loadErr == nil {
					if f2, err2 := os.OpenFile(vhciDevicePath, os.O_RDWR, 0); err2 == nil {
						_ = f2.Close()
						return true, op, ""
					}
				} else {
					return false, op, fmt.Sprintf("检测到可代理芯片 (0x%04X)，自动加载 hci_vhci 失败: %v", op, loadErr)
				}
			}
			return false, op, fmt.Sprintf("检测到可代理芯片 (0x%04X)，/dev/vhci 不存在（请用 sudo 运行 ant-agent 自动加载 hci_vhci，或将 hci_vhci 写入 /etc/modules-load.d/）", op)
		}
		if errors.Is(err, os.ErrPermission) {
			return false, op, "权限不足：需要 root 或 /dev/vhci 读写权限"
		}
		return false, op, fmt.Sprintf("无法打开 %s: %v", vhciDevicePath, err)
	}
	_ = f.Close()
	return true, op, ""
}

// SetVHCIEventCallbacks registers runtime callbacks for live RSSI / connection tracking from the proxy.
func SetVHCIEventCallbacks(onRSSI func(mac string, addrType uint8, rssi int32, source string), onConn func(entry ProxyConnEntry, connected bool)) {
	globalVHCIProxyMu.Lock()
	p := globalVHCIProxy
	globalVHCIProxyMu.Unlock()
	if p != nil {
		p.mu.Lock()
		p.rssiFn = onRSSI
		p.connFn = onConn
		p.mu.Unlock()
	}
	// Remember callbacks globally for lazily started proxies.
	vhciGlobalRSSICb = onRSSI
	vhciGlobalConnCb = onConn
}

var (
	vhciGlobalRSSICb func(mac string, addrType uint8, rssi int32, source string)
	vhciGlobalConnCb func(entry ProxyConnEntry, connected bool)
)

// ActiveVHCIStatus returns the currently running VHCI proxy status if active.
func ActiveVHCIStatus() (VHCIProxyStatus, bool) {
	globalVHCIProxyMu.Lock()
	p := globalVHCIProxy
	globalVHCIProxyMu.Unlock()
	if p == nil || !p.running.Load() {
		return VHCIProxyStatus{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return VHCIProxyStatus{
		Active:        true,
		PhysicalIndex: p.physIdx,
		VirtualIndex:  p.virtIdx,
		NativeBDAddr:  p.nativeMAC,
		TargetBDAddr:  p.interceptor.TargetMAC(),
		Manufacturer:  p.mfg,
		VendorOpcode:  p.vendorOp,
	}, true
}

// StopActiveVHCIProxy cleanly releases /dev/vhci and the physical HCI_CHANNEL_USER handle.
func StopActiveVHCIProxy() {
	globalVHCIProxyMu.Lock()
	p := globalVHCIProxy
	globalVHCIProxy = nil
	globalVHCIProxyMu.Unlock()
	if p != nil {
		p.Stop()
	}
}

func startOrUpdateVHCIProxy(physIdx uint16, nativeMAC string, mfg uint16, vendorOp uint16, targetMAC string) (VHCIProxyStatus, error) {
	globalVHCIProxyMu.Lock()
	cur := globalVHCIProxy
	if vhciForcePhysIdx >= 0 {
		physIdx = uint16(vhciForcePhysIdx)
	}
	globalVHCIProxyMu.Unlock()

	if cur != nil && cur.running.Load() {
		if err := cur.UpdateTargetMAC(targetMAC); err != nil {
			return VHCIProxyStatus{}, err
		}
		st, _ := ActiveVHCIStatus()
		return st, nil
	}

	p, err := startVHCIProxy(physIdx, nativeMAC, mfg, vendorOp, targetMAC)
	if err != nil {
		return VHCIProxyStatus{}, err
	}
	globalVHCIProxyMu.Lock()
	globalVHCIProxy = p
	globalVHCIProxyMu.Unlock()

	st, _ := ActiveVHCIStatus()
	return st, nil
}

func startVHCIProxy(physIdx uint16, nativeMAC string, mfg uint16, vendorOp uint16, targetMAC string) (*VHCIProxy, error) {
	// 1. Power off physical controller before taking exclusive HCI_CHANNEL_USER ownership.
	slog.Info("starting VHCI proxy", "phys_hci", physIdx, "native_mac", nativeMAC, "target_mac", targetMAC, "mfg", mfg, "vendor_op", fmt.Sprintf("0x%04X", vendorOp))
	if mc, err := openMgmtSocket(2 * time.Second); err == nil {
		_ = mc.SetPowered(physIdx, false)
		_ = mc.Close()
		time.Sleep(120 * time.Millisecond)
	}

	// 2. Bind physical controller exclusively on HCI_CHANNEL_USER (retry briefly on EBUSY).
	var hciFD int
	var err error
	for attempt := 0; attempt < 8; attempt++ {
		hciFD, err = openHCIUserChannel(physIdx)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EBUSY) {
			return nil, fmt.Errorf("bind hci%d HCI_CHANNEL_USER: %w", physIdx, err)
		}
		time.Sleep(120 * time.Millisecond)
	}
	if err != nil {
		return nil, fmt.Errorf("bind hci%d HCI_CHANNEL_USER (busy): %w", physIdx, err)
	}

	// 3. Open /dev/vhci and ask the kernel to instantiate a Primary virtual controller.
	vhciFD, err := openVHCI()
	if err != nil {
		_ = syscall.Close(hciFD)
		return nil, err
	}

	p := &VHCIProxy{
		hciFD:     hciFD,
		vhciFD:    vhciFD,
		physIdx:   physIdx,
		nativeMAC: domain.NormalizeMAC(nativeMAC),
		mfg:       mfg,
		vendorOp:  vendorOp,
		virtCh:    make(chan uint16, 2),
		macResCh:  make(chan uint8, 8),
		stopCh:    make(chan struct{}),
		doneCh:    make(chan struct{}),
		rssiFn:    vhciGlobalRSSICb,
		connFn:    vhciGlobalConnCb,
	}

	var lastAdvLogMu sync.Mutex
	lastAdvLog := make(map[string]time.Time)

	interceptor, err := NewProxyInterceptor(vendorOp, targetMAC, ProxyHooks{
		OnVirtualIndex: func(idx uint16) {
			p.mu.Lock()
			p.virtIdx = idx
			p.hasVirtIdx = true
			p.mu.Unlock()
			slog.Info("VHCI virtual controller online", "phys_hci", p.physIdx, "virt_hci", idx)
			select {
			case p.virtCh <- idx:
			default:
			}
		},
		OnMACInjected: func(mac string, status uint8) {
			slog.Info("VHCI vendor MAC injected", "vendor_op", fmt.Sprintf("0x%04X", p.vendorOp), "mac", mac, "status", fmt.Sprintf("0x%02x", status))
			select {
			case p.macResCh <- status:
			default:
			}
		},
		OnConnChanged: func(entry ProxyConnEntry, connected bool) {
			atStr := "public"
			if entry.AddrType == MgmtAddrLERandom {
				atStr = "random"
			} else if entry.AddrType == MgmtAddrBREDR {
				atStr = "bredr"
			}
			slog.Info("VHCI link state changed",
				"connected", connected,
				"handle", fmt.Sprintf("0x%04x", entry.Handle),
				"mac", entry.MAC,
				"addr_type", atStr,
				"le", entry.IsLE,
			)
			p.mu.Lock()
			cb := p.connFn
			p.mu.Unlock()
			if cb != nil {
				cb(entry, connected)
			}
		},
		OnDisconnReason: func(entry ProxyConnEntry, reason uint8) {
			slog.Info("VHCI link disconnected",
				"handle", fmt.Sprintf("0x%04x", entry.Handle),
				"mac", entry.MAC,
				"reason", fmt.Sprintf("0x%02x", reason),
			)
		},
		OnLEConnFail: func(status uint8, subevent uint8) {
			slog.Warn("VHCI LE connection complete failed",
				"subevent", fmt.Sprintf("0x%02x", subevent),
				"status", fmt.Sprintf("0x%02x", status),
			)
		},
		OnEncChange: func(entry ProxyConnEntry, status, enabled uint8) {
			slog.Info("VHCI encryption state changed",
				"handle", fmt.Sprintf("0x%04x", entry.Handle),
				"mac", entry.MAC,
				"status", fmt.Sprintf("0x%02x", status),
				"enabled", enabled,
			)
		},
		OnRSSI: func(mac string, addrType uint8, rssi int32, source string) {
			if source == "le_adv" {
				lastAdvLogMu.Lock()
				shouldLog := time.Since(lastAdvLog[mac]) >= 2*time.Second
				if shouldLog {
					lastAdvLog[mac] = time.Now()
				}
				lastAdvLogMu.Unlock()
				if shouldLog {
					atStr := "public"
					if addrType == MgmtAddrLERandom {
						atStr = "random"
					}
					slog.Info("VHCI observed target LE adv",
						"mac", mac,
						"adv_addr_type", atStr,
						"rssi", rssi,
					)
				}
			}
			p.mu.Lock()
			cb := p.rssiFn
			p.mu.Unlock()
			if cb != nil {
				cb(mac, addrType, rssi, source)
			}
		},
	})
	if err != nil {
		_ = syscall.Close(vhciFD)
		_ = syscall.Close(hciFD)
		return nil, err
	}
	p.interceptor = interceptor
	p.running.Store(true)

	go p.proxyLoop()
	go p.rssiPollLoop()

	// 4. Wait for the virtual controller index notification from /dev/vhci.
	var virtIdx uint16
	select {
	case virtIdx = <-p.virtCh:
	case <-time.After(3 * time.Second):
		p.Stop()
		return nil, errors.New("timed out waiting for /dev/vhci virtual controller index")
	}

	// 5. Wait for initial 0xFC1A injection (or power-cycle virtIdx to trigger HCI_Reset if BlueZ hasn't yet).
	select {
	case status := <-p.macResCh:
		if status != 0x00 {
			p.Stop()
			return nil, fmt.Errorf("vendor MAC inject (0x%04X) failed: status=0x%02x", vendorOp, status)
		}
	case <-time.After(600 * time.Millisecond):
		// Kick virtual controller power on to force kernel HCI_Reset -> MAC injection.
		if mc, merr := openMgmtSocket(2 * time.Second); merr == nil {
			_ = mc.SetPowered(virtIdx, true)
			_ = mc.Close()
		}
		select {
		case status := <-p.macResCh:
			if status != 0x00 {
				p.Stop()
				return nil, fmt.Errorf("vendor MAC inject (0x%04X) failed: status=0x%02x", vendorOp, status)
			}
		case <-time.After(3 * time.Second):
			p.Stop()
			return nil, fmt.Errorf("timed out waiting for vendor MAC inject (0x%04X) on hci%d", vendorOp, virtIdx)
		}
	}

	// Ensure virtual controller is powered on so BlueZ/antportd can use it immediately.
	if mc, merr := openMgmtSocket(2 * time.Second); merr == nil {
		_ = mc.SetPowered(virtIdx, true)
		_ = mc.Close()
	}
	return p, nil
}

// UpdateTargetMAC updates the spoofed Public BD_ADDR on an already-running VHCI proxy
// and power-cycles the virtual controller so HCI_Reset re-injects the new MAC seamlessly.
func (p *VHCIProxy) UpdateTargetMAC(newMAC string) error {
	if err := p.interceptor.SetTargetMAC(newMAC); err != nil {
		return err
	}
	// Drain stale results.
	for {
		select {
		case <-p.macResCh:
		default:
			goto drained
		}
	}
drained:
	p.mu.Lock()
	virtIdx := p.virtIdx
	hasVirt := p.hasVirtIdx
	vendorOp := p.vendorOp
	p.mu.Unlock()
	if !hasVirt {
		return errors.New("vhci proxy has no virtual controller index yet")
	}

	mc, err := openMgmtSocket(2 * time.Second)
	if err != nil {
		return err
	}
	_ = mc.SetPowered(virtIdx, false)
	time.Sleep(60 * time.Millisecond)
	_ = mc.SetPowered(virtIdx, true)
	_ = mc.Close()

	select {
	case status := <-p.macResCh:
		if status != 0x00 {
			return fmt.Errorf("vendor MAC inject (0x%04X) failed: status=0x%02x", vendorOp, status)
		}
		return nil
	case <-time.After(3 * time.Second):
		return fmt.Errorf("timed out waiting for vendor MAC inject (0x%04X) after reset", vendorOp)
	}
}

// DisconnectAndBlock suppresses reconnects from mac for blockSeconds right inside the HCI proxy
// and immediately injects HCI_Disconnect for any active tracked handle.
func (p *VHCIProxy) DisconnectAndBlock(mac string, blockSeconds int) {
	dur := time.Duration(blockSeconds) * time.Second
	if dur <= 0 {
		dur = 8 * time.Second
	}
	cmds := p.interceptor.BlockMAC(mac, dur)
	for _, cmd := range cmds {
		p.writeChip(cmd)
	}
}

// Unblock removes inline anti-bounce blocking for mac.
func (p *VHCIProxy) Unblock(mac string) {
	p.interceptor.UnblockMAC(mac)
}

// SetBidTap enables passive LE adv RSSI tapping inline in the proxy.
func (p *VHCIProxy) SetBidTap(mac string, duration time.Duration) {
	p.interceptor.SetBidTap(mac, duration)
}

// SetLowLatencyConnParams injects HCI_LE_Connection_Update (7.5~15ms) if an LE link is active.
func (p *VHCIProxy) SetLowLatencyConnParams(mac string, minI, maxI uint16) {
	norm := domain.NormalizeMAC(mac)
	if minI == 0 {
		minI = 6
	}
	if maxI == 0 {
		maxI = 12
	}
	for _, entry := range p.interceptor.ActiveConnections() {
		if entry.MAC == norm && entry.IsLE {
			p.writeChip(BuildLEConnUpdateCmd(entry.Handle, minI, maxI, 0, 200))
		}
	}
}

func (p *VHCIProxy) writeChip(pkt []byte) {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if p.hciFD >= 0 {
		_, _ = syscall.Write(p.hciFD, pkt)
	}
}

func (p *VHCIProxy) writeHost(pkt []byte) {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if p.vhciFD >= 0 {
		_, _ = syscall.Write(p.vhciFD, pkt)
	}
}

func (p *VHCIProxy) proxyLoop() {
	defer close(p.doneCh)
	buf := make([]byte, 4096)

	for {
		select {
		case <-p.stopCh:
			return
		default:
		}
		// IMPORTANT: Linux raw SYS_PPOLL overwrites timespec with remaining time on return,
		// so ts MUST be reinitialized on every iteration (otherwise it becomes {0,0} and busy-spins at 100% CPU).
		ts := syscall.Timespec{Nsec: 250_000_000} // 250ms wake interval for clean shutdown
		fds := [2]unixPollFD{
			{Fd: int32(p.vhciFD), Events: pollIN},
			{Fd: int32(p.hciFD), Events: pollIN},
		}
		nReady, _, errno := syscall.Syscall6(
			syscall.SYS_PPOLL,
			uintptr(unsafe.Pointer(&fds[0])),
			2,
			uintptr(unsafe.Pointer(&ts)),
			0, 0, 0,
		)
		if errno != 0 {
			if errno == syscall.EINTR {
				continue
			}
			return
		}
		if nReady == 0 {
			continue
		}
		if fds[0].Revents&(pollERR|pollHUP|pollNVAL) != 0 || fds[1].Revents&(pollERR|pollHUP|pollNVAL) != 0 {
			return
		}

		// 1. Virtual controller (BlueZ/kernel) -> Physical chip
		if fds[0].Revents&pollIN != 0 {
			n, err := syscall.Read(p.vhciFD, buf)
			if err != nil || n <= 0 {
				if errors.Is(err, syscall.EINTR) || errors.Is(err, syscall.EAGAIN) {
					continue
				}
				return
			}
			toChip, _ := p.interceptor.HandleFromHost(buf[:n])
			for _, pkt := range toChip {
				p.writeChip(pkt)
			}
		}

		// 2. Physical chip -> Virtual controller (BlueZ/kernel)
		if fds[1].Revents&pollIN != 0 {
			n, err := syscall.Read(p.hciFD, buf)
			if err != nil || n <= 0 {
				if errors.Is(err, syscall.EINTR) || errors.Is(err, syscall.EAGAIN) {
					continue
				}
				return
			}
			toHost, inject := p.interceptor.HandleFromChip(buf[:n])
			for _, cmd := range inject {
				p.writeChip(cmd)
			}
			for _, pkt := range toHost {
				p.writeHost(pkt)
			}
		}
	}
}

func (p *VHCIProxy) rssiPollLoop() {
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-p.stopCh:
			return
		case <-ticker.C:
			conns := p.interceptor.ActiveConnections()
			for _, entry := range conns {
				p.interceptor.MarkPendingRSSI(entry.Handle)
				p.writeChip(BuildReadRSSICmd(entry.Handle))
			}
		}
	}
}

func proxyDisconnectAndBlock(mac string, blockSeconds int) bool {
	globalVHCIProxyMu.Lock()
	p := globalVHCIProxy
	globalVHCIProxyMu.Unlock()
	if p == nil || !p.running.Load() {
		return false
	}
	p.DisconnectAndBlock(mac, blockSeconds)
	return true
}

func proxyUnblock(mac string) bool {
	globalVHCIProxyMu.Lock()
	p := globalVHCIProxy
	globalVHCIProxyMu.Unlock()
	if p == nil || !p.running.Load() {
		return false
	}
	p.Unblock(mac)
	return true
}

func proxySetBidTap(mac string, duration time.Duration) bool {
	globalVHCIProxyMu.Lock()
	p := globalVHCIProxy
	globalVHCIProxyMu.Unlock()
	if p == nil || !p.running.Load() {
		return false
	}
	p.SetBidTap(mac, duration)
	return true
}

func proxySetLowLatency(mac string, minI, maxI uint16) bool {
	globalVHCIProxyMu.Lock()
	p := globalVHCIProxy
	globalVHCIProxyMu.Unlock()
	if p == nil || !p.running.Load() {
		return false
	}
	p.SetLowLatencyConnParams(mac, minI, maxI)
	return true
}

// Stop terminates the proxy loop and releases both /dev/vhci and physical hci_sock.
func (p *VHCIProxy) Stop() {
	if !p.running.CompareAndSwap(true, false) {
		return
	}
	close(p.stopCh)
	<-p.doneCh
	p.writeMu.Lock()
	if p.vhciFD >= 0 {
		_ = syscall.Close(p.vhciFD)
		p.vhciFD = -1
	}
	if p.hciFD >= 0 {
		_ = syscall.Close(p.hciFD)
		p.hciFD = -1
	}
	p.writeMu.Unlock()
}

func openHCIUserChannel(hciIdx uint16) (int, error) {
	fd, _, errno := syscall.Syscall(syscall.SYS_SOCKET, afBluetooth, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, btProtoHCI)
	if errno != 0 {
		return -1, errno
	}
	sa := sockaddrHCI{
		Family:  afBluetooth,
		Dev:     hciIdx,
		Channel: hciChannelUser,
	}
	if _, _, errno := syscall.Syscall(syscall.SYS_BIND, fd, uintptr(unsafe.Pointer(&sa)), unsafe.Sizeof(sa)); errno != 0 {
		_ = syscall.Close(int(fd))
		return -1, errno
	}
	return int(fd), nil
}

func ensureVHCIModule() error {
	if _, err := os.Stat(vhciDevicePath); err == nil {
		return nil
	}
	if os.Geteuid() != 0 {
		return errors.New("需要 root/CAP_SYS_MODULE 权限才能加载 hci_vhci 内核模块")
	}

	globalVHCIProxyMu.Lock()
	if !lastModLoadTry.IsZero() && time.Since(lastModLoadTry) < 5*time.Second {
		globalVHCIProxyMu.Unlock()
		return errors.New("hci_vhci 刚尝试加载但 /dev/vhci 仍未生成")
	}
	lastModLoadTry = time.Now()
	globalVHCIProxyMu.Unlock()

	// 1. Try Pure Go init_module syscall directly for uncompressed .ko or gzip-compressed .ko.gz.
	loaded := tryInitModulePureGo("hci_vhci") == nil

	// 2. Fall back to OS built-in modprobe (handles Ubuntu/Debian .ko.zst / .ko.xz and module deps).
	if !loaded {
		if modprobe, err := exec.LookPath("modprobe"); err == nil {
			if out, err := exec.Command(modprobe, "hci_vhci").CombinedOutput(); err != nil {
				return fmt.Errorf("modprobe hci_vhci: %w (%s)", err, string(bytes.TrimSpace(out)))
			}
			loaded = true
		} else {
			return errors.New("内核模块为压缩格式 (.ko.zst/.ko.xz) 且系统未找到 modprobe")
		}
	}

	// Wait briefly for devtmpfs/udev to materialize /dev/vhci.
	if loaded {
		for i := 0; i < 20; i++ {
			if _, err := os.Stat(vhciDevicePath); err == nil {
				return nil
			}
			time.Sleep(25 * time.Millisecond)
		}
	}
	return fmt.Errorf("%s did not appear after loading hci_vhci", vhciDevicePath)
}

func tryInitModulePureGo(modName string) error {
	rel, err := kernelRelease()
	if err != nil {
		return err
	}
	base := filepath.Join("/lib/modules", rel, "kernel/drivers/bluetooth", modName)
	var img []byte
	if raw, rerr := os.ReadFile(base + ".ko"); rerr == nil {
		img = raw
	} else if raw, rerr := os.ReadFile(base + ".ko.gz"); rerr == nil {
		gz, gerr := gzip.NewReader(bytes.NewReader(raw))
		if gerr != nil {
			return gerr
		}
		img, err = io.ReadAll(gz)
		_ = gz.Close()
		if err != nil {
			return err
		}
	} else {
		return os.ErrNotExist
	}
	if len(img) == 0 {
		return errors.New("empty kernel module image")
	}
	var emptyParam byte
	_, _, errno := syscall.Syscall(
		syscall.SYS_INIT_MODULE,
		uintptr(unsafe.Pointer(&img[0])),
		uintptr(len(img)),
		uintptr(unsafe.Pointer(&emptyParam)),
	)
	if errno != 0 && errno != syscall.EEXIST {
		return errno
	}
	return nil
}

func kernelRelease() (string, error) {
	var uts syscall.Utsname
	if err := syscall.Uname(&uts); err != nil {
		return "", err
	}
	buf := make([]byte, 0, len(uts.Release))
	for _, c := range uts.Release {
		if c == 0 {
			break
		}
		buf = append(buf, byte(c))
	}
	return string(buf), nil
}

func openVHCI() (int, error) {
	fd, err := syscall.Open(vhciDevicePath, syscall.O_RDWR|syscall.O_CLOEXEC, 0)
	if errors.Is(err, syscall.ENOENT) {
		if loadErr := ensureVHCIModule(); loadErr == nil {
			fd, err = syscall.Open(vhciDevicePath, syscall.O_RDWR|syscall.O_CLOEXEC, 0)
		} else {
			return -1, fmt.Errorf("open %s: %w (%v)", vhciDevicePath, err, loadErr)
		}
	}
	if err != nil {
		return -1, fmt.Errorf("open %s: %w", vhciDevicePath, err)
	}
	// Request a Primary virtual controller: [HCI_VENDOR_PKT (0xFF), HCI_PRIMARY (0x00)].
	if _, err := syscall.Write(fd, []byte{HCIPktVendor, 0x00}); err != nil {
		_ = syscall.Close(fd)
		return -1, fmt.Errorf("init %s primary controller: %w", vhciDevicePath, err)
	}
	return fd, nil
}
