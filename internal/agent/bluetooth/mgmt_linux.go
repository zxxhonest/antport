//go:build linux && !no_bt_roam

package bluetooth

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"antport/internal/controlwire"
	"antport/internal/hub/domain"
)

const (
	afBluetooth      = 31
	btProtoHCI       = 1
	hciChannelRaw    = 0
	hciChannelCtrl   = 3
)

// struct sockaddr_hci (6 bytes packed, linux/bluetooth/hci.h).
type sockaddrHCI struct {
	Family  uint16
	Dev     uint16
	Channel uint16
}

type mgmtClient struct {
	fd int
	mu sync.Mutex
}

func openMgmtSocket(timeout time.Duration) (*mgmtClient, error) {
	fd, _, errno := syscall.Syscall(syscall.SYS_SOCKET, afBluetooth, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, btProtoHCI)
	if errno != 0 {
		return nil, errno
	}
	sa := sockaddrHCI{
		Family:  afBluetooth,
		Dev:     MgmtDevNone,
		Channel: hciChannelCtrl,
	}
	if _, _, errno := syscall.Syscall(syscall.SYS_BIND, fd, uintptr(unsafe.Pointer(&sa)), unsafe.Sizeof(sa)); errno != 0 {
		_ = syscall.Close(int(fd))
		return nil, errno
	}
	if timeout > 0 {
		tv := syscall.NsecToTimeval(timeout.Nanoseconds())
		_ = syscall.SetsockoptTimeval(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &tv)
	}
	return &mgmtClient{fd: int(fd)}, nil
}

func (c *mgmtClient) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fd >= 0 {
		err := syscall.Close(c.fd)
		c.fd = -1
		return err
	}
	return nil
}

func (c *mgmtClient) call(opcode, index uint16, params []byte) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fd < 0 {
		return nil, errors.New("mgmt socket closed")
	}
	pkt := EncodeMgmtCmd(opcode, index, params)
	if _, err := syscall.Write(c.fd, pkt); err != nil {
		return nil, err
	}
	buf := make([]byte, 2048)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		n, err := syscall.Read(c.fd, buf)
		if err != nil {
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			return nil, err
		}
		evCode, evIdx, pLen, ok := DecodeMgmtHeader(buf[:n])
		if !ok || 6+int(pLen) > n {
			continue
		}
		evParams := buf[6 : 6+pLen]
		switch evCode {
		case MgmtEvCmdComplete:
			if len(evParams) < 3 {
				continue
			}
			cmdOp := binary.LittleEndian.Uint16(evParams[0:2])
			status := evParams[2]
			if cmdOp != opcode || evIdx != index {
				continue
			}
			if err := mgmtStatusError(opcode, status); err != nil {
				return nil, err
			}
			out := make([]byte, len(evParams)-3)
			copy(out, evParams[3:])
			return out, nil
		case MgmtEvCmdStatus:
			if len(evParams) < 3 {
				continue
			}
			status := evParams[0]
			cmdOp := binary.LittleEndian.Uint16(evParams[1:3])
			if cmdOp != opcode || evIdx != index {
				continue
			}
			if err := mgmtStatusError(opcode, status); err != nil {
				return nil, err
			}
			return nil, nil
		}
	}
	return nil, fmt.Errorf("mgmt op 0x%04x timed out", opcode)
}

func (c *mgmtClient) ReadCommands() ([]uint16, error) {
	rp, err := c.call(MgmtOpReadCommands, MgmtDevNone, nil)
	if err != nil {
		return nil, err
	}
	return ParseMgmtReadCommands(rp)
}

func (c *mgmtClient) ReadIndexList() ([]uint16, error) {
	rp, err := c.call(MgmtOpReadIndexList, MgmtDevNone, nil)
	if err != nil {
		return nil, err
	}
	return ParseMgmtReadIndexList(rp)
}

func (c *mgmtClient) ReadInfo(index uint16) (MgmtControllerInfo, error) {
	rp, err := c.call(MgmtOpReadInfo, index, nil)
	if err != nil {
		return MgmtControllerInfo{}, err
	}
	return ParseMgmtReadInfo(index, rp)
}

func (c *mgmtClient) ReadConfigInfo(index uint16) (uint16, uint32, uint32, error) {
	rp, err := c.call(MgmtOpReadConfigInfo, index, nil)
	if err != nil {
		return 0, 0, 0, err
	}
	return ParseMgmtReadConfigInfo(rp)
}

func (c *mgmtClient) SetPowered(index uint16, on bool) error {
	var val uint8
	if on {
		val = 1
	}
	_, err := c.call(MgmtOpSetPowered, index, []byte{val})
	return err
}

func (c *mgmtClient) SetLE(index uint16, on bool) error {
	var val uint8
	if on {
		val = 1
	}
	_, err := c.call(MgmtOpSetLE, index, []byte{val})
	return err
}

func (c *mgmtClient) SetStaticAddress(index uint16, mac string) error {
	norm := domain.NormalizeMAC(mac)
	if !domain.IsValidStaticRandomMAC(norm) {
		return fmt.Errorf("invalid BLE Static Random Address %q (first hex nibble must be C/D/E/F)", mac)
	}
	bd, err := ParseBDAddrLE(norm)
	if err != nil {
		return err
	}
	info, err := c.ReadInfo(index)
	if err != nil {
		return err
	}
	wasPowered := (info.CurrentSettings & MgmtSettingPowered) != 0
	if wasPowered {
		if err := c.SetPowered(index, false); err != nil {
			return fmt.Errorf("power off hci%d: %w", index, err)
		}
	}
	if (info.CurrentSettings & MgmtSettingLE) == 0 {
		_ = c.SetLE(index, true)
	}
	if _, err := c.call(MgmtOpSetStaticAddress, index, bd[:]); err != nil {
		if wasPowered {
			_ = c.SetPowered(index, true)
		}
		return err
	}
	time.Sleep(40 * time.Millisecond)
	if err := c.SetPowered(index, true); err != nil {
		return fmt.Errorf("power on hci%d after static addr: %w", index, err)
	}
	return nil
}

func (c *mgmtClient) SetPublicAddress(index uint16, mac string) error {
	norm := domain.NormalizeMAC(mac)
	if !domain.IsValidPublicMAC(norm) {
		return fmt.Errorf("invalid Public BD_ADDR %q", mac)
	}
	bd, err := ParseBDAddrLE(norm)
	if err != nil {
		return err
	}
	info, err := c.ReadInfo(index)
	if err != nil {
		return err
	}
	wasPowered := (info.CurrentSettings & MgmtSettingPowered) != 0
	if wasPowered {
		if err := c.SetPowered(index, false); err != nil {
			return fmt.Errorf("power off hci%d: %w", index, err)
		}
	}
	if _, err := c.call(MgmtOpSetPublicAddress, index, bd[:]); err != nil {
		if wasPowered {
			_ = c.SetPowered(index, true)
		}
		return err
	}
	time.Sleep(40 * time.Millisecond)
	if err := c.SetPowered(index, true); err != nil {
		return fmt.Errorf("power on hci%d after public addr: %w", index, err)
	}
	return nil
}

func (c *mgmtClient) BlockDevice(index uint16, mac string, addrType uint8) error {
	bd, err := ParseBDAddrLE(mac)
	if err != nil {
		return err
	}
	var p [7]byte
	copy(p[0:6], bd[:])
	p[6] = addrType
	_, err = c.call(MgmtOpBlockDevice, index, p[:])
	return err
}

func (c *mgmtClient) UnblockDevice(index uint16, mac string, addrType uint8) error {
	bd, err := ParseBDAddrLE(mac)
	if err != nil {
		return err
	}
	var p [7]byte
	copy(p[0:6], bd[:])
	p[6] = addrType
	_, err = c.call(MgmtOpUnblockDevice, index, p[:])
	return err
}

func (c *mgmtClient) Disconnect(index uint16, mac string, addrType uint8) error {
	bd, err := ParseBDAddrLE(mac)
	if err != nil {
		return err
	}
	var p [7]byte
	copy(p[0:6], bd[:])
	p[6] = addrType
	_, err = c.call(MgmtOpDisconnect, index, p[:])
	return err
}

func (c *mgmtClient) LoadLongTermKeys(index uint16, items []domain.BondingState) error {
	p, err := EncodeLoadLTKParams(false, items)
	if err != nil {
		return err
	}
	_, err = c.call(MgmtOpLoadLongTermKeys, index, p)
	return err
}

func (c *mgmtClient) LoadIRKs(index uint16, items []domain.BondingState) error {
	p, err := EncodeLoadIRKParams(items)
	if err != nil {
		return err
	}
	_, err = c.call(MgmtOpLoadIRKs, index, p)
	return err
}

func (c *mgmtClient) LoadConnParam(index uint16, mac string, addrType uint8, minInterval, maxInterval, latency, timeout uint16) error {
	bd, err := ParseBDAddrLE(mac)
	if err != nil {
		return err
	}
	var p [17]byte
	binary.LittleEndian.PutUint16(p[0:2], 1)
	copy(p[2:8], bd[:])
	p[8] = addrType
	binary.LittleEndian.PutUint16(p[9:11], minInterval)
	binary.LittleEndian.PutUint16(p[11:13], maxInterval)
	binary.LittleEndian.PutUint16(p[13:15], latency)
	binary.LittleEndian.PutUint16(p[15:17], timeout)
	_, err = c.call(MgmtOpLoadConnParam, index, p[:])
	return err
}

func (c *mgmtClient) AddDevice(index uint16, mac string, addrType, action uint8) error {
	bd, err := ParseBDAddrLE(mac)
	if err != nil {
		return err
	}
	var p [8]byte
	copy(p[0:6], bd[:])
	p[6] = addrType
	p[7] = action
	_, err = c.call(MgmtOpAddDevice, index, p[:])
	return err
}

func (c *mgmtClient) RemoveDevice(index uint16, mac string, addrType uint8) error {
	bd, err := ParseBDAddrLE(mac)
	if err != nil {
		return err
	}
	var p [7]byte
	copy(p[0:6], bd[:])
	p[6] = addrType
	_, err = c.call(MgmtOpRemoveDevice, index, p[:])
	return err
}

func (c *mgmtClient) StartDiscovery(index uint16, addrTypeMask uint8) error {
	_, err := c.call(MgmtOpStartDiscovery, index, []byte{addrTypeMask})
	return err
}

func (c *mgmtClient) StopDiscovery(index uint16, addrTypeMask uint8) error {
	_, err := c.call(MgmtOpStopDiscovery, index, []byte{addrTypeMask})
	return err
}

// ListenDeviceFound opens a dedicated mgmt socket to capture MGMT_EV_DEVICE_FOUND events for scanDuration.
// When stopOnTarget is true and targetMAC is heard, discovery stops immediately so kernel AutoConn
// (MGMT_OP_ADD_DEVICE) can initiate the connection without waiting for the full scan timeout.
func listenDeviceFound(index uint16, targetMAC string, duration time.Duration, stopOnTarget bool, onFound func(mac string, addrType uint8, rssi int32)) {
	mc, err := openMgmtSocket(duration)
	if err != nil {
		slog.Warn("listenDeviceFound open mgmt socket failed", "controller", index, "err", err)
		return
	}
	defer mc.Close()
	normTarget := domain.NormalizeMAC(targetMAC)
	// Trigger LE-only discovery (bit 1 = LE Public, bit 2 = LE Random => 0x06).
	if err := mc.StartDiscovery(index, 0x06); err != nil {
		slog.Warn("listenDeviceFound StartDiscovery failed", "controller", index, "mac", normTarget, "err", err)
	}
	defer mc.StopDiscovery(index, 0x06)

	buf := make([]byte, 512)
	deadline := time.Now().Add(duration)
	for time.Now().Before(deadline) {
		n, err := syscall.Read(mc.fd, buf)
		if err != nil {
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			return
		}
		evCode, evIdx, pLen, ok := DecodeMgmtHeader(buf[:n])
		if !ok || evCode != MgmtEvDeviceFound || evIdx != index || 6+int(pLen) > n {
			continue
		}
		mac, addrType, rssi, _, err := ParseMgmtDeviceFound(buf[6 : 6+pLen])
		if err != nil {
			continue
		}
		if normTarget == "" || domain.NormalizeMAC(mac) == normTarget {
			if onFound != nil {
				onFound(mac, addrType, int32(rssi))
			}
			if stopOnTarget && normTarget != "" {
				return
			}
		}
	}
}

type persistedIdentityState struct {
	StaticAddr string `json:"static_addr,omitempty"`
	PublicAddr string `json:"public_addr,omitempty"`
	AddrType   string `json:"addr_type,omitempty"`
}

func loadPersistedIdentity(stateDir string) (persistedIdentityState, bool) {
	if stateDir == "" {
		return persistedIdentityState{}, false
	}
	raw, err := os.ReadFile(filepath.Join(stateDir, "bt_identity_state.json"))
	if err != nil {
		return persistedIdentityState{}, false
	}
	var st persistedIdentityState
	if err := json.Unmarshal(raw, &st); err != nil {
		return persistedIdentityState{}, false
	}
	return st, true
}

func loadPersistedStaticAddr(stateDir string) string {
	st, ok := loadPersistedIdentity(stateDir)
	if !ok {
		return ""
	}
	return st.StaticAddr
}

func savePersistedIdentity(stateDir, addr, addrType string) {
	if stateDir == "" {
		return
	}
	_ = os.MkdirAll(stateDir, 0o700)
	st := persistedIdentityState{AddrType: addrType}
	norm := domain.NormalizeMAC(addr)
	if addrType == "random" {
		st.StaticAddr = norm
	} else if addrType == "public" {
		st.PublicAddr = norm
	}
	raw, _ := json.MarshalIndent(st, "", "  ")
	_ = os.WriteFile(filepath.Join(stateDir, "bt_identity_state.json"), raw, 0o600)
}

// RestorePersistedIdentity re-applies any saved cluster identity (including starting the
// in-process VHCI proxy for Public BD_ADDR overrides) when ant-agent restarts.
func RestorePersistedIdentity(stateDir string) (domain.BTAdapterCapability, bool, error) {
	st, ok := loadPersistedIdentity(stateDir)
	if !ok {
		return domain.BTAdapterCapability{}, false, nil
	}
	var targetAddr, targetType string
	switch st.AddrType {
	case "public":
		targetAddr = domain.NormalizeMAC(st.PublicAddr)
		targetType = "public"
	case "random", "static", "static_random":
		targetAddr = domain.NormalizeMAC(st.StaticAddr)
		targetType = "random"
	default:
		return domain.BTAdapterCapability{}, false, nil
	}
	if targetAddr == "" {
		return domain.BTAdapterCapability{}, false, nil
	}
	cur := ProbeLocalAdapter(stateDir)
	if !cur.Available {
		return cur, true, errors.New(cur.Reason)
	}
	if domain.NormalizeMAC(cur.ActiveBDAddr) == targetAddr && cur.ActiveAddrType == targetType {
		return cur, false, nil
	}
	slog.Info("restoring persisted Bluetooth cluster identity on startup",
		"want_addr", targetAddr,
		"want_type", targetType,
		"cur_addr", cur.ActiveBDAddr,
		"controller", cur.ControllerIndex,
	)
	updated, err := ApplyLocalIdentity(stateDir, cur.ControllerIndex, targetAddr, targetType)
	return updated, true, err
}

// ProbeLocalAdapter inspects hci0 (or the active virtual VHCI controller) via Pure Go
// Linux Kernel Management Socket, plus VHCI proxy capability detection.
func ProbeLocalAdapter(stateDir string) domain.BTAdapterCapability {
	mc, err := openMgmtSocket(2 * time.Second)
	if err != nil {
		reason := fmt.Sprintf("无法打开 Linux 蓝牙管理套接字: %v", err)
		if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
			reason = "权限不足：需要 root 或 CAP_NET_ADMIN 才能探测/修改蓝牙地址"
		} else if errors.Is(err, syscall.EAFNOSUPPORT) {
			reason = "内核未启用 AF_BLUETOOTH / 蓝牙驱动"
		}
		return domain.BTAdapterCapability{
			Available:        false,
			CanSetStaticAddr: false,
			CanSetPublicAddr: false,
			Reason:           reason,
			UpdatedAt:        time.Now().UTC(),
		}
	}
	defer mc.Close()

	cmds, _ := mc.ReadCommands()
	indices, err := mc.ReadIndexList()
	if err != nil || len(indices) == 0 {
		return domain.BTAdapterCapability{
			Available:        false,
			CanSetStaticAddr: false,
			CanSetPublicAddr: false,
			Reason:           "未检测到可用的 Linux 蓝牙适配器 (hci*)",
			UpdatedAt:        time.Now().UTC(),
		}
	}

	proxySt, proxyRunning := ActiveVHCIStatus()
	idx := indices[0]
	if proxyRunning {
		for _, cand := range indices {
			if cand == proxySt.VirtualIndex {
				idx = cand
				break
			}
		}
	}
	info, err := mc.ReadInfo(idx)
	if err != nil {
		return domain.BTAdapterCapability{
			Available:        false,
			ControllerIndex:  idx,
			CanSetStaticAddr: false,
			CanSetPublicAddr: false,
			Reason:           fmt.Sprintf("读取 hci%d 信息失败: %v", idx, err),
			UpdatedAt:        time.Now().UTC(),
		}
	}

	var supOpts, missOpts uint32
	hasConfigInfo := false
	if _, so, mo, cerr := mc.ReadConfigInfo(idx); cerr == nil {
		supOpts = so
		missOpts = mo
		hasConfigInfo = true
	}

	cap := EvalMgmtCapability(info, cmds, supOpts, missOpts, hasConfigInfo, loadPersistedStaticAddr(stateDir))
	if proxyRunning {
		cap.ProxyAvailable = true
		cap.ProxyActive = true
		cap.PhysicalIndex = proxySt.PhysicalIndex
		cap.VirtualIndex = proxySt.VirtualIndex
		cap.NativeBDAddr = proxySt.NativeBDAddr
		cap.Manufacturer = proxySt.Manufacturer
		cap.CanSetPublicAddr = true
		cap.PublicAddrMethod = "vhci_proxy"
		cap.VendorOpcode = fmt.Sprintf("0x%04X", proxySt.VendorOpcode)
		if proxySt.TargetBDAddr != "" {
			cap.ActiveBDAddr = proxySt.TargetBDAddr
			cap.ActiveAddrType = "public"
		}
		cap.Reason = fmt.Sprintf("VHCI 代理运行中：物理 hci%d → 虚拟 hci%d（%s）", proxySt.PhysicalIndex, proxySt.VirtualIndex, cap.VendorOpcode)
	} else if cap.CanSetPublicAddr {
		cap.PublicAddrMethod = "native"
		// Still advertise VHCI proxy opcode when available, because some drivers (e.g. MediaTek MT7921/MT7922)
		// expose MGMT_OPTION_PUBLIC_ADDRESS yet silently reset/ignore the address change.
		if op, _ := LookupVendorMACOpcode(info.Manufacturer, vendorOpcodeOverride()); op != 0 {
			cap.VendorOpcode = fmt.Sprintf("0x%04X", op)
			if avail, _, _ := VHCIAvailable(info.Manufacturer); avail {
				cap.ProxyAvailable = true
			}
		}
	} else {
		// Driver lacks MGMT_OPTION_PUBLIC_ADDRESS; check if Pure Go VHCI proxy can supply it.
		avail, op, vReason := VHCIAvailable(info.Manufacturer)
		if op != 0 {
			cap.VendorOpcode = fmt.Sprintf("0x%04X", op)
		}
		if avail {
			cap.ProxyAvailable = true
			cap.CanSetPublicAddr = true
			cap.PublicAddrMethod = "vhci_proxy"
			cap.Reason = fmt.Sprintf("原生驱动不支持改 Public 地址，已就绪 VHCI 代理层（%s）", cap.VendorOpcode)
		} else if vReason != "" {
			if cap.Reason != "" {
				cap.Reason = cap.Reason + "；" + vReason
			} else {
				cap.Reason = vReason
			}
		}
	}
	cap.UpdatedAt = time.Now().UTC()
	return cap
}

// ApplyLocalIdentity applies Static Random (MGMT_OP_SET_STATIC_ADDRESS 0x002B) or
// Public BD_ADDR (native MGMT_OP_SET_PUBLIC_ADDRESS 0x0039, falling back automatically
// to the in-process Pure Go VHCI proxy when the driver lacks native support).
func ApplyLocalIdentity(stateDir string, controllerIdx uint16, addr, addrType string) (domain.BTAdapterCapability, error) {
	normAddr := domain.NormalizeMAC(addr)
	switch addrType {
	case "random", "static", "static_random":
		mc, err := openMgmtSocket(4 * time.Second)
		if err != nil {
			cap := ProbeLocalAdapter(stateDir)
			cap.LastIdentityStatus = "FAILED"
			cap.LastIdentityError = err.Error()
			return cap, err
		}
		defer mc.Close()
		targetIdx := controllerIdx
		if st, running := ActiveVHCIStatus(); running {
			targetIdx = st.VirtualIndex
		}
		if err := mc.SetStaticAddress(targetIdx, normAddr); err != nil {
			cap := ProbeLocalAdapter(stateDir)
			cap.LastIdentityStatus = "FAILED"
			cap.LastIdentityError = err.Error()
			return cap, err
		}
		savePersistedIdentity(stateDir, normAddr, "random")

	case "public":
		if !domain.IsValidPublicMAC(normAddr) {
			err := fmt.Errorf("invalid Public BD_ADDR %q", addr)
			cap := ProbeLocalAdapter(stateDir)
			cap.LastIdentityStatus = "FAILED"
			cap.LastIdentityError = err.Error()
			return cap, err
		}
		// 1. If VHCI proxy is already running, swap target MAC in-place via HCI_Reset cycle.
		if st, running := ActiveVHCIStatus(); running {
			if _, err := startOrUpdateVHCIProxy(st.PhysicalIndex, st.NativeBDAddr, st.Manufacturer, st.VendorOpcode, normAddr); err != nil {
				cap := ProbeLocalAdapter(stateDir)
				cap.LastIdentityStatus = "FAILED"
				cap.LastIdentityError = err.Error()
				return cap, err
			}
			savePersistedIdentity(stateDir, normAddr, "public")
			break
		}

		// 2. Try native driver support first and VERIFY that ActiveBDAddr actually changed.
		// Some drivers (e.g. MediaTek MT7921/MT7922) return status=0x00 without sticking the new MAC.
		before := ProbeLocalAdapter(stateDir)
		if before.Available && before.PublicAddrMethod == "native" {
			mc, err := openMgmtSocket(4 * time.Second)
			if err == nil {
				nativeErr := mc.SetPublicAddress(controllerIdx, normAddr)
				_ = mc.Close()
				if nativeErr == nil {
					time.Sleep(100 * time.Millisecond)
					verify := ProbeLocalAdapter(stateDir)
					if domain.NormalizeMAC(verify.ActiveBDAddr) == normAddr {
						savePersistedIdentity(stateDir, normAddr, "public")
						verify.LastIdentityStatus = "OK"
						verify.LastIdentityError = ""
						return verify, nil
					}
					slog.Warn("native MGMT_OP_SET_PUBLIC_ADDRESS returned success but BD_ADDR did not change; falling back to VHCI proxy",
						"want", normAddr,
						"got", verify.ActiveBDAddr,
						"manufacturer", before.Manufacturer,
					)
				} else {
					slog.Warn("native MGMT_OP_SET_PUBLIC_ADDRESS failed; falling back to VHCI proxy",
						"want", normAddr,
						"err", nativeErr,
						"manufacturer", before.Manufacturer,
					)
				}
			}
		}
		avail, op, vReason := VHCIAvailable(before.Manufacturer)
		if !avail {
			err := fmt.Errorf("原生改址未生效且无法启用 VHCI 代理：%s", vReason)
			if vReason == "" {
				err = fmt.Errorf("原生改址未生效（当前仍为 %s），且芯片 manufacturer=%d 暂不支持 VHCI 代理", before.ActiveBDAddr, before.Manufacturer)
			}
			cap := ProbeLocalAdapter(stateDir)
			cap.LastIdentityStatus = "FAILED"
			cap.LastIdentityError = err.Error()
			return cap, err
		}
		if _, err := startOrUpdateVHCIProxy(before.ControllerIndex, before.NativeBDAddr, before.Manufacturer, op, normAddr); err != nil {
			cap := ProbeLocalAdapter(stateDir)
			cap.LastIdentityStatus = "FAILED"
			cap.LastIdentityError = err.Error()
			return cap, err
		}
		savePersistedIdentity(stateDir, normAddr, "public")

	default:
		err := fmt.Errorf("unsupported addr_type %q (expected random or public)", addrType)
		cap := ProbeLocalAdapter(stateDir)
		cap.LastIdentityStatus = "FAILED"
		cap.LastIdentityError = err.Error()
		return cap, err
	}

	cap := ProbeLocalAdapter(stateDir)
	if addrType == "public" && domain.NormalizeMAC(cap.ActiveBDAddr) != normAddr {
		err := fmt.Errorf("目标 Public 地址未生效：期望 %s，实际仍为 %s", normAddr, cap.ActiveBDAddr)
		cap.LastIdentityStatus = "FAILED"
		cap.LastIdentityError = err.Error()
		return cap, err
	}
	cap.LastIdentityStatus = "OK"
	cap.LastIdentityError = ""
	return cap, nil
}

var (
	linuxBlockGenMu sync.Mutex
	linuxBlockGens  = make(map[string]uint64)
)

func nextLinuxBlockGen(mac string) uint64 {
	norm := domain.NormalizeMAC(mac)
	linuxBlockGenMu.Lock()
	defer linuxBlockGenMu.Unlock()
	linuxBlockGens[norm]++
	return linuxBlockGens[norm]
}

func isLatestLinuxBlockGen(mac string, gen uint64) bool {
	norm := domain.NormalizeMAC(mac)
	linuxBlockGenMu.Lock()
	defer linuxBlockGenMu.Unlock()
	return linuxBlockGens[norm] == gen
}

func clearLinuxBlockGen(mac string) {
	norm := domain.NormalizeMAC(mac)
	linuxBlockGenMu.Lock()
	defer linuxBlockGenMu.Unlock()
	linuxBlockGens[norm]++
}

// ExecuteAPAction executes one step of the Track A 5-step BLE handover state machine,
// preferring inline VHCI proxy hooks (zero-contention anti-bounce & adv tap) when active.
func ExecuteAPAction(stateDir string, act controlwire.RoamingAPActionPayload, onBid func(deviceID, mac, addrType string, rssi int32)) error {
	cap := ProbeLocalAdapter(stateDir)
	if !cap.Available {
		return errors.New(cap.Reason)
	}
	idx := cap.ControllerIndex
	addrType := MgmtAddrTypeFromString(act.AddrType)

	switch act.Action {
	case "PREHEAT_SCAN":
		dur := time.Duration(act.ScanDurationMS) * time.Millisecond
		if dur <= 0 {
			dur = 2500 * time.Millisecond
		}
		slog.Info("roaming AP PREHEAT_SCAN started", "controller", idx, "mac", act.DeviceMAC, "expect_addr_type", act.AddrType, "duration_ms", dur.Milliseconds())
		// Enable inline LE advertisement RSSI tapping inside VHCI proxy if active.
		proxySetBidTap(act.DeviceMAC, dur)
		go listenDeviceFound(idx, act.DeviceMAC, dur, true, func(mac string, at uint8, rssi int32) {
			atStr := "public"
			if at == MgmtAddrLERandom {
				atStr = "random"
			}
			slog.Info("heard target roaming peripheral during preheat scan",
				"controller", idx,
				"mac", mac,
				"adv_addr_type", atStr,
				"expect_addr_type", act.AddrType,
				"rssi", rssi,
			)
			// If the peripheral actually advertises with a different LE address type than requested,
			// register AutoConn under the discovered address type immediately so the kernel matches it.
			if at != addrType {
				slog.Warn("roaming peripheral advertised with different LE address type; updating AutoConn entry",
					"mac", mac,
					"expected", act.AddrType,
					"discovered", atStr,
				)
				if amc, aerr := openMgmtSocket(2 * time.Second); aerr == nil {
					_ = amc.UnblockDevice(idx, mac, at)
					_ = amc.LoadConnParam(idx, mac, at, 6, 12, 0, 200)
					if err := amc.AddDevice(idx, mac, at, MgmtAddDeviceAutoConn); err != nil {
						slog.Warn("AutoConn update with discovered address type failed", "mac", mac, "addr_type", atStr, "err", err)
					}
					_ = amc.Close()
				}
			}
			if onBid != nil {
				onBid(act.DeviceID, mac, atStr, rssi)
			}
		})
		return nil
	case "DISCONNECT_AND_BLOCK":
		slog.Info("roaming AP DISCONNECT_AND_BLOCK", "controller", idx, "mac", act.DeviceMAC, "addr_type", act.AddrType, "block_s", act.BlockSeconds)
		// When VHCI proxy is active, disconnect & timed anti-bounce happen inline on the HCI wire
		// WITHOUT calling MGMT_OP_BLOCK_DEVICE (which sets Blocked=true in bluetoothd and deletes hci_conn_params,
		// breaking subsequent AutoConn re-acquisition when switching back to this AP).
		inlineHandled := proxyDisconnectAndBlock(act.DeviceMAC, act.BlockSeconds)
		if inlineHandled {
			if mc, err := openMgmtSocket(2 * time.Second); err == nil {
				_ = mc.Disconnect(idx, act.DeviceMAC, addrType)
				_ = mc.Close()
			}
			if act.BlockSeconds > 0 {
				gen := nextLinuxBlockGen(act.DeviceMAC)
				go func(mac string, sec int, g uint64) {
					time.Sleep(time.Duration(sec) * time.Second)
					if isLatestLinuxBlockGen(mac, g) {
						proxyUnblock(mac)
					}
				}(act.DeviceMAC, act.BlockSeconds, gen)
			}
			return nil
		}
		mc, err := openMgmtSocket(3 * time.Second)
		if err != nil {
			return err
		}
		defer mc.Close()
		_ = mc.Disconnect(idx, act.DeviceMAC, addrType)
		if err := mc.BlockDevice(idx, act.DeviceMAC, addrType); err != nil {
			return err
		}
		if act.BlockSeconds > 0 {
			gen := nextLinuxBlockGen(act.DeviceMAC)
			go func(mac string, at uint8, sec int, g uint64) {
				time.Sleep(time.Duration(sec) * time.Second)
				if !isLatestLinuxBlockGen(mac, g) {
					return
				}
				if umc, uerr := openMgmtSocket(2 * time.Second); uerr == nil {
					if err := umc.UnblockDevice(idx, mac, at); err != nil {
						slog.Warn("delayed UnblockDevice failed", "mac", mac, "err", err)
					}
					_ = umc.Close()
				}
			}(act.DeviceMAC, addrType, act.BlockSeconds, gen)
		}
		return nil
	case "UNBLOCK":
		slog.Info("roaming AP UNBLOCK", "controller", idx, "mac", act.DeviceMAC, "addr_type", act.AddrType)
		proxyUnblock(act.DeviceMAC)
		mc, err := openMgmtSocket(3 * time.Second)
		if err != nil {
			return err
		}
		defer mc.Close()
		return mc.UnblockDevice(idx, act.DeviceMAC, addrType)
	case "CONNECT_DEVICE":
		clearLinuxBlockGen(act.DeviceMAC)
		proxyUnblock(act.DeviceMAC)
		// Passively tap LE advertisements inside VHCI proxy during the handover window
		// WITHOUT starting active mgmt discovery (which suspends kernel AutoConn).
		proxySetBidTap(act.DeviceMAC, 15*time.Second)
		activeMAC := domain.NormalizeMAC(cap.ActiveBDAddr)
		devMAC := domain.NormalizeMAC(act.DeviceMAC)
		infoPath := filepath.Join(defaultBlueZDir, activeMAC, devMAC, "info")
		infoExists := false
		infoAddrType := ""
		infoHasLTK := false
		if rawInfo, rerr := os.ReadFile(infoPath); rerr == nil {
			infoExists = true
			if parsed, perr := ParseBlueZInfo(string(rawInfo)); perr == nil {
				infoAddrType = parsed.AddressType
				infoHasLTK = parsed.LTKHex != ""
			}
		} else {
			slog.Warn("local BlueZ bonding info missing for handover target; encryption may fail",
				"adapter_mac", activeMAC,
				"device_mac", devMAC,
				"proxy_active", cap.ProxyActive,
			)
		}
		minI := act.ConnIntervalMin
		maxI := act.ConnIntervalMax
		if minI == 0 {
			minI = 6 // 7.5 ms
		}
		if maxI == 0 {
			maxI = 12 // 15 ms
		}
		proxySetLowLatency(act.DeviceMAC, minI, maxI)
		mc, err := openMgmtSocket(3 * time.Second)
		if err != nil {
			return err
		}
		defer mc.Close()
		unblockErrStr := ""
		if uerr := mc.UnblockDevice(idx, act.DeviceMAC, addrType); uerr != nil {
			unblockErrStr = uerr.Error()
		}
		// Force a fresh RemoveDevice -> AddDevice(AutoConn) cycle so the kernel re-arms the LE accept list
		// and passive background scan even if this device was previously added or blocked.
		rmErrStr := ""
		if rerr := mc.RemoveDevice(idx, act.DeviceMAC, addrType); rerr != nil {
			rmErrStr = rerr.Error()
		}
		connParamErrStr := ""
		if cerr := mc.LoadConnParam(idx, act.DeviceMAC, addrType, minI, maxI, 0, 200); cerr != nil {
			connParamErrStr = cerr.Error()
			slog.Warn("roaming AP LoadConnParam failed", "controller", idx, "mac", act.DeviceMAC, "addr_type", act.AddrType, "err", cerr)
		}
		err = mc.AddDevice(idx, act.DeviceMAC, addrType, MgmtAddDeviceAutoConn)
		slog.Info("roaming AP CONNECT_DEVICE step summary",
			"controller", idx,
			"active_mac", activeMAC,
			"proxy_active", cap.ProxyActive,
			"mac", devMAC,
			"req_addr_type", act.AddrType,
			"info_exists", infoExists,
			"info_addr_type", infoAddrType,
			"info_has_ltk", infoHasLTK,
			"unblock_err", unblockErrStr,
			"remove_err", rmErrStr,
			"conn_param_err", connParamErrStr,
			"add_err", err,
		)
		if err == nil && cap.ProxyAvailable && !cap.ProxyActive {
			slog.Warn("VHCI proxy is NOT active on this AP (using factory BD_ADDR); re-apply cluster identity if peers ignore connection",
				"controller", idx,
				"active_mac", activeMAC,
			)
		}
		return err
	default:
		return fmt.Errorf("unknown roaming AP action %q", act.Action)
	}
}

// ReadConnectedRSSI reads live RSSI for an active connection via HCI_CHANNEL_RAW (OGF=0x05, OCF=0x0005).
// Uses raw socket directly with zero hcitool subprocesses.
func ReadConnectedRSSI(controllerIdx uint16, connHandle uint16) (int32, error) {
	fd, _, errno := syscall.Syscall(syscall.SYS_SOCKET, afBluetooth, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, btProtoHCI)
	if errno != 0 {
		return 0, errno
	}
	defer syscall.Close(int(fd))
	sa := sockaddrHCI{Family: afBluetooth, Dev: controllerIdx, Channel: hciChannelRaw}
	if _, _, errno := syscall.Syscall(syscall.SYS_BIND, fd, uintptr(unsafe.Pointer(&sa)), unsafe.Sizeof(sa)); errno != 0 {
		return 0, errno
	}
	tv := syscall.NsecToTimeval((500 * time.Millisecond).Nanoseconds())
	_ = syscall.SetsockoptTimeval(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &tv)

	// HCI Command: packet type (0x01) + opcode (OGF=0x05, OCF=0x0005 => 0x1405 LE) + len (0x02) + handle LE.
	var cmd [6]byte
	cmd[0] = 0x01
	binary.LittleEndian.PutUint16(cmd[1:3], (0x05<<10)|0x0005)
	cmd[3] = 0x02
	binary.LittleEndian.PutUint16(cmd[4:6], connHandle)
	if _, err := syscall.Write(int(fd), cmd[:]); err != nil {
		return 0, err
	}
	buf := make([]byte, 260)
	for i := 0; i < 16; i++ {
		n, err := syscall.Read(int(fd), buf)
		if err != nil {
			return 0, err
		}
		// HCI Event Packet (0x04), Command Complete (0x0E), opcode 0x1405.
		if n >= 11 && buf[0] == 0x04 && buf[1] == 0x0E {
			op := binary.LittleEndian.Uint16(buf[4:6])
			if op != 0x1405 {
				continue
			}
			if buf[6] != 0x00 {
				return 0, fmt.Errorf("HCI_Read_RSSI status=0x%02x", buf[6])
			}
			return int32(int8(buf[9])), nil
		}
	}
	return 0, errors.New("HCI_Read_RSSI response timeout")
}
