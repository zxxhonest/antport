//go:build windows && !no_bt_roam

package bluetooth

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"antport/internal/hub/domain"
)

var (
	modCfgMgr32                 = syscall.NewLazyDLL("cfgmgr32.dll")
	procCMLocateDevNodeW        = modCfgMgr32.NewProc("CM_Locate_DevNodeW")
	procCMGetChild              = modCfgMgr32.NewProc("CM_Get_Child")
	procCMGetSibling            = modCfgMgr32.NewProc("CM_Get_Sibling")
	procCMGetDeviceIDW          = modCfgMgr32.NewProc("CM_Get_Device_IDW")
	procCMDisableDevNode        = modCfgMgr32.NewProc("CM_Disable_DevNode")
	procCMEnableDevNode         = modCfgMgr32.NewProc("CM_Enable_DevNode")
	procCMReenumerateDevNode    = modCfgMgr32.NewProc("CM_Reenumerate_DevNode")
)

const (
	crSuccess             = 0x00000000
	crNoSuchDevNode       = 0x0000000D
	crAccessDenied        = 0x00000033
	cmLocateDevNodeNormal = 0x00000000
	cmDisableUINotOK      = 0x00000004
	cmReenumerateNormal   = 0x00000000

	defaultWinBlockSeconds = 10
)

type winGATTBlockState struct {
	parentInstID string
	disabledIDs  []string
	removedHIDs  []string
	timer        *time.Timer
	gen          uint64
}

var (
	winGATTMu     sync.Mutex
	winGATTStates = make(map[string]*winGATTBlockState)
	winGATTGen    uint64
)

// disconnectAndBlockWindowsBLE disconnects a paired BLE HID peripheral on Windows 11
// without deleting its pairing record:
//  1. Disable all non-HID GATT service children via CM_Disable_DevNode.
//  2. Remove the HID-over-GATT ({00001812-...}) child subtree via built-in pnputil /remove-device /subtree.
//  3. After blockSeconds (or immediately on UNBLOCK/CONNECT_DEVICE), re-enable saved children
//     and trigger PnP re-enumeration so the device can reconnect seamlessly later.
func disconnectAndBlockWindowsBLE(mac string, blockSeconds int) error {
	normMAC := domain.NormalizeMAC(mac)
	if normMAC == "" {
		return fmt.Errorf("无效的蓝牙设备 MAC: %q", mac)
	}
	if blockSeconds <= 0 {
		blockSeconds = defaultWinBlockSeconds
	}

	parentInstID, parentDevInst, err := findWindowsBLEParentDevNode(normMAC)
	if err != nil {
		return err
	}
	children, err := cmListChildInstanceIDs(parentDevInst)
	if err != nil {
		return fmt.Errorf("枚举 BLE GATT 子设备失败 (%s): %w", parentInstID, err)
	}
	if len(children) == 0 {
		return fmt.Errorf("未找到 BLE 设备 %s 的 GATT 子服务（设备可能尚未连接）", normMAC)
	}

	hidIDs, otherIDs := ClassifyBLEGATTChildren(children)
	slog.Info("windows BLE GATT disconnect starting",
		"mac", normMAC,
		"parent", parentInstID,
		"hid_children", len(hidIDs),
		"other_children", len(otherIDs),
		"block_s", blockSeconds,
	)

	var disabledIDs []string
	var fallbackRemoveIDs []string
	for _, cid := range otherIDs {
		ret := cmDisableByInstanceID(cid)
		if ret == crSuccess {
			disabledIDs = append(disabledIDs, cid)
			continue
		}
		if ret == crAccessDenied {
			restoreInstanceList(disabledIDs, "")
			return fmt.Errorf("Windows 拒绝禁用 GATT 服务（%s，CR=0x%02x）；请以管理员或 SYSTEM 权限运行 ant-agent", cid, ret)
		}
		slog.Warn("CM_Disable_DevNode failed for non-HID GATT child; queueing subtree removal", "id", cid, "cr", fmt.Sprintf("0x%02x", ret))
		fallbackRemoveIDs = append(fallbackRemoveIDs, cid)
	}

	// Remove HID-over-GATT subtree(s) (and any non-disableable child) using OS built-in pnputil.
	removeTargets := append(append([]string(nil), hidIDs...), fallbackRemoveIDs...)
	var removedIDs []string
	for _, rid := range removeTargets {
		if err := runPnPUtilRemoveSubtree(rid); err != nil {
			// Roll back previously disabled children so we never leave the peripheral half-broken.
			slog.Warn("pnputil remove-device failed; rolling back disabled GATT services", "id", rid, "err", err)
			restoreInstanceList(disabledIDs, parentInstID)
			return fmt.Errorf("卸载 BLE HID 子树失败 (%s): %w", rid, err)
		}
		removedIDs = append(removedIDs, rid)
	}

	// Schedule automatic restore after blockSeconds (merging any prior disabled IDs for the same MAC).
	winGATTMu.Lock()
	winGATTGen++
	gen := winGATTGen
	if prev, ok := winGATTStates[normMAC]; ok {
		if prev.timer != nil {
			prev.timer.Stop()
		}
		disabledIDs = mergeUniqueStrings(prev.disabledIDs, disabledIDs)
		removedIDs = mergeUniqueStrings(prev.removedHIDs, removedIDs)
	}
	st := &winGATTBlockState{
		parentInstID: parentInstID,
		disabledIDs:  disabledIDs,
		removedHIDs:  removedIDs,
		gen:          gen,
	}
	st.timer = time.AfterFunc(time.Duration(blockSeconds)*time.Second, func() {
		restoreWindowsBLEIfGen(normMAC, gen)
	})
	winGATTStates[normMAC] = st
	winGATTMu.Unlock()

	slog.Info("windows BLE GATT disconnect completed; scheduled auto-restore",
		"mac", normMAC,
		"disabled_count", len(disabledIDs),
		"removed_count", len(removedIDs),
		"restore_in_s", blockSeconds,
	)
	return nil
}

// restoreWindowsBLE immediately re-enables any temporarily disabled GATT services for mac
// and triggers PnP re-enumeration so removed HID-over-GATT subtrees can be rediscovered.
func restoreWindowsBLE(mac string) error {
	normMAC := domain.NormalizeMAC(mac)
	if normMAC == "" {
		return nil
	}
	winGATTMu.Lock()
	st, ok := winGATTStates[normMAC]
	if ok {
		if st.timer != nil {
			st.timer.Stop()
		}
		delete(winGATTStates, normMAC)
	}
	winGATTMu.Unlock()
	if !ok {
		return nil
	}
	restoreInstanceList(st.disabledIDs, st.parentInstID)
	slog.Info("windows BLE GATT services restored and rescanned", "mac", normMAC, "enabled_count", len(st.disabledIDs))
	return nil
}

func isWindowsBLEBlocked(mac string) bool {
	norm := domain.NormalizeMAC(mac)
	winGATTMu.Lock()
	_, blocked := winGATTStates[norm]
	winGATTMu.Unlock()
	return blocked
}

func restoreWindowsBLEIfGen(normMAC string, gen uint64) {
	winGATTMu.Lock()
	st, ok := winGATTStates[normMAC]
	if !ok || st.gen != gen {
		winGATTMu.Unlock()
		return
	}
	delete(winGATTStates, normMAC)
	winGATTMu.Unlock()
	restoreInstanceList(st.disabledIDs, st.parentInstID)
	slog.Info("windows BLE GATT auto-restore completed", "mac", normMAC, "enabled_count", len(st.disabledIDs))
}

func restoreInstanceList(disabledIDs []string, parentInstID string) {
	for _, cid := range disabledIDs {
		ret := cmEnableByInstanceID(cid)
		if ret != crSuccess && ret != crNoSuchDevNode {
			slog.Warn("CM_Enable_DevNode failed while restoring GATT service", "id", cid, "cr", fmt.Sprintf("0x%02x", ret))
		}
	}
	rescanned := false
	if parentInstID != "" {
		if devInst, ret := cmLocateDevNode(parentInstID); ret == crSuccess {
			if rret := cmReenumerate(devInst); rret == crSuccess {
				rescanned = true
			}
		}
	}
	// Also rescan PnP root so uninstalled HID-over-GATT subtrees reappear (matching pnputil /scan-devices).
	if rootInst, ret := cmLocateDevNode(""); ret == crSuccess {
		if rret := cmReenumerate(rootInst); rret == crSuccess {
			rescanned = true
		}
	}
	if !rescanned {
		if err := runPnPUtilScanDevices(); err != nil {
			slog.Warn("pnputil /scan-devices fallback failed", "err", err)
		}
	}
}

func findWindowsBLEParentDevNode(normMAC string) (string, uint32, error) {
	compact := strings.ToUpper(strings.ReplaceAll(normMAC, ":", ""))
	hInfo, _, _ := procSetupDiGetClassDevsW.Call(
		uintptr(unsafe.Pointer(&guidDevClassBluetooth)),
		0, 0,
		digcfPresent,
	)
	if hInfo == invalidHandleValue || hInfo == 0 {
		return "", 0, fmt.Errorf("打开 Windows 蓝牙设备枚举器失败")
	}
	defer procSetupDiDestroyDevInfoLst.Call(hInfo)

	var fallbackInstID string
	var fallbackDevInst uint32
	for idx := uintptr(0); ; idx++ {
		var dev spDevInfoData
		dev.CbSize = uint32(unsafe.Sizeof(dev))
		ok, _, _ := procSetupDiEnumDeviceInfo.Call(hInfo, idx, uintptr(unsafe.Pointer(&dev)))
		if ok == 0 {
			break
		}
		instID := getDeviceInstanceID(hInfo, &dev)
		upper := strings.ToUpper(instID)
		if !strings.HasPrefix(upper, "BTHLE\\DEV_") {
			continue
		}
		devMAC := extractMACFromDev(hInfo, &dev, instID)
		if devMAC != normMAC && !strings.Contains(upper, "DEV_"+compact) {
			continue
		}
		if conn, hasConn := getDevPropBool(hInfo, &dev, devKeyIsConnected); hasConn && conn {
			return instID, dev.DevInst, nil
		}
		if fallbackInstID == "" {
			fallbackInstID = instID
			fallbackDevInst = dev.DevInst
		}
	}
	if fallbackInstID != "" {
		return fallbackInstID, fallbackDevInst, nil
	}
	return "", 0, fmt.Errorf("未在本机找到 BLE 设备 %s（BTHLE\\DEV_%s）", normMAC, compact)
}

func cmLocateDevNode(instID string) (uint32, uint32) {
	var devInst uint32
	var ptr uintptr
	if instID != "" {
		p, err := syscall.UTF16PtrFromString(instID)
		if err != nil {
			return 0, crNoSuchDevNode
		}
		ptr = uintptr(unsafe.Pointer(p))
	}
	ret, _, _ := procCMLocateDevNodeW.Call(uintptr(unsafe.Pointer(&devInst)), ptr, cmLocateDevNodeNormal)
	return devInst, uint32(ret)
}

func cmListChildInstanceIDs(parent uint32) ([]string, error) {
	var child uint32
	ret, _, _ := procCMGetChild.Call(uintptr(unsafe.Pointer(&child)), uintptr(parent), 0)
	if uint32(ret) == crNoSuchDevNode {
		return nil, nil
	}
	if uint32(ret) != crSuccess {
		return nil, fmt.Errorf("CM_Get_Child failed (CR=0x%02x)", uint32(ret))
	}
	var out []string
	for {
		if id := cmGetDeviceID(child); id != "" {
			out = append(out, id)
		}
		var sib uint32
		sret, _, _ := procCMGetSibling.Call(uintptr(unsafe.Pointer(&sib)), uintptr(child), 0)
		if uint32(sret) != crSuccess {
			break
		}
		child = sib
	}
	return out, nil
}

func cmGetDeviceID(devInst uint32) string {
	var buf [512]uint16
	ret, _, _ := procCMGetDeviceIDW.Call(uintptr(devInst), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0)
	if uint32(ret) != crSuccess {
		return ""
	}
	return syscall.UTF16ToString(buf[:])
}

func cmDisableByInstanceID(instID string) uint32 {
	devInst, ret := cmLocateDevNode(instID)
	if ret != crSuccess {
		return ret
	}
	dret, _, _ := procCMDisableDevNode.Call(uintptr(devInst), cmDisableUINotOK)
	return uint32(dret)
}

func cmEnableByInstanceID(instID string) uint32 {
	devInst, ret := cmLocateDevNode(instID)
	if ret != crSuccess {
		return ret
	}
	eret, _, _ := procCMEnableDevNode.Call(uintptr(devInst), 0)
	return uint32(eret)
}

func cmReenumerate(devInst uint32) uint32 {
	rret, _, _ := procCMReenumerateDevNode.Call(uintptr(devInst), cmReenumerateNormal)
	return uint32(rret)
}

func pnpUtilPath() string {
	if p, err := exec.LookPath("pnputil.exe"); err == nil {
		return p
	}
	if sr := os.Getenv("SystemRoot"); sr != "" {
		cand := filepath.Join(sr, "System32", "pnputil.exe")
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return "pnputil.exe"
}

func runPnPUtilRemoveSubtree(instID string) error {
	out, err := exec.Command(pnpUtilPath(), "/remove-device", instID, "/subtree").CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(bytes.TrimSpace(out)))
		if msg == "" {
			msg = err.Error()
		}
		if strings.Contains(strings.ToLower(msg), "access is denied") || strings.Contains(msg, "拒绝访问") {
			return fmt.Errorf("权限不足，请以管理员或 SYSTEM 权限运行 ant-agent（%s）", msg)
		}
		return fmt.Errorf("%s", msg)
	}
	slog.Info("pnputil removed BLE GATT subtree", "instance_id", instID)
	return nil
}

func runPnPUtilScanDevices() error {
	out, err := exec.Command(pnpUtilPath(), "/scan-devices").CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func mergeUniqueStrings(a, b []string) []string {
	seen := make(map[string]struct{}, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, list := range [][]string{a, b} {
		for _, s := range list {
			k := strings.ToUpper(s)
			if _, ok := seen[k]; ok {
				continue
			}
			seen[k] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}
