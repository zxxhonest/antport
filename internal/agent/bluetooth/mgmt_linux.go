//go:build linux

package bluetooth

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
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

func (c *mgmtClient) StartDiscovery(index uint16, addrTypeMask uint8) error {
	_, err := c.call(MgmtOpStartDiscovery, index, []byte{addrTypeMask})
	return err
}

func (c *mgmtClient) StopDiscovery(index uint16, addrTypeMask uint8) error {
	_, err := c.call(MgmtOpStopDiscovery, index, []byte{addrTypeMask})
	return err
}

// ListenDeviceFound opens a dedicated mgmt socket to capture MGMT_EV_DEVICE_FOUND events for scanDuration.
func listenDeviceFound(index uint16, targetMAC string, duration time.Duration, onFound func(mac string, addrType uint8, rssi int32)) {
	mc, err := openMgmtSocket(duration)
	if err != nil {
		return
	}
	defer mc.Close()
	normTarget := domain.NormalizeMAC(targetMAC)
	// Trigger LE-only discovery (bit 1 = LE Public, bit 2 = LE Random => 0x06).
	_ = mc.StartDiscovery(index, 0x06)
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
		}
	}
}

type persistedIdentityState struct {
	StaticAddr string `json:"static_addr,omitempty"`
	AddrType   string `json:"addr_type,omitempty"`
}

func loadPersistedStaticAddr(stateDir string) string {
	if stateDir == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(stateDir, "bt_identity_state.json"))
	if err != nil {
		return ""
	}
	var st persistedIdentityState
	if err := json.Unmarshal(raw, &st); err != nil {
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
	if addrType == "random" {
		st.StaticAddr = domain.NormalizeMAC(addr)
	}
	raw, _ := json.MarshalIndent(st, "", "  ")
	_ = os.WriteFile(filepath.Join(stateDir, "bt_identity_state.json"), raw, 0o600)
}

// ProbeLocalAdapter inspects hci0 (or first controller) via Pure Go Linux Kernel Management Socket.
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

	idx := indices[0]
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
	cap.UpdatedAt = time.Now().UTC()
	return cap
}

// ApplyLocalIdentity sends MGMT_OP_SET_STATIC_ADDRESS (0x002B) or MGMT_OP_SET_PUBLIC_ADDRESS (0x0039)
// directly via Pure Go Kernel Management Socket (zero btmgmt subprocesses).
func ApplyLocalIdentity(stateDir string, controllerIdx uint16, addr, addrType string) (domain.BTAdapterCapability, error) {
	mc, err := openMgmtSocket(4 * time.Second)
	if err != nil {
		cap := ProbeLocalAdapter(stateDir)
		cap.LastIdentityStatus = "FAILED"
		cap.LastIdentityError = err.Error()
		return cap, err
	}
	defer mc.Close()

	normAddr := domain.NormalizeMAC(addr)
	switch addrType {
	case "random", "static", "static_random":
		if err := mc.SetStaticAddress(controllerIdx, normAddr); err != nil {
			cap := ProbeLocalAdapter(stateDir)
			cap.LastIdentityStatus = "FAILED"
			cap.LastIdentityError = err.Error()
			return cap, err
		}
		savePersistedIdentity(stateDir, normAddr, "random")
	case "public":
		if err := mc.SetPublicAddress(controllerIdx, normAddr); err != nil {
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
	cap.LastIdentityStatus = "OK"
	cap.LastIdentityError = ""
	return cap, nil
}

// ExecuteAPAction executes one step of the Track A 5-step BLE handover state machine.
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
		go listenDeviceFound(idx, act.DeviceMAC, dur, func(mac string, at uint8, rssi int32) {
			atStr := "public"
			if at == MgmtAddrLERandom {
				atStr = "random"
			}
			if onBid != nil {
				onBid(act.DeviceID, mac, atStr, rssi)
			}
		})
		return nil
	case "DISCONNECT_AND_BLOCK":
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
			go func(mac string, at uint8, sec int) {
				time.Sleep(time.Duration(sec) * time.Second)
				if umc, uerr := openMgmtSocket(2 * time.Second); uerr == nil {
					_ = umc.UnblockDevice(idx, mac, at)
					_ = umc.Close()
				}
			}(act.DeviceMAC, addrType, act.BlockSeconds)
		}
		return nil
	case "UNBLOCK":
		mc, err := openMgmtSocket(3 * time.Second)
		if err != nil {
			return err
		}
		defer mc.Close()
		return mc.UnblockDevice(idx, act.DeviceMAC, addrType)
	case "CONNECT_DEVICE":
		mc, err := openMgmtSocket(3 * time.Second)
		if err != nil {
			return err
		}
		defer mc.Close()
		_ = mc.UnblockDevice(idx, act.DeviceMAC, addrType)
		minI := act.ConnIntervalMin
		maxI := act.ConnIntervalMax
		if minI == 0 {
			minI = 6 // 7.5 ms
		}
		if maxI == 0 {
			maxI = 12 // 15 ms
		}
		_ = mc.LoadConnParam(idx, act.DeviceMAC, addrType, minI, maxI, 0, 200)
		return mc.AddDevice(idx, act.DeviceMAC, addrType, MgmtAddDeviceAutoConn)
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
