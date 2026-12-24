//go:build windows && !no_bt_roam

package bluetooth

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"syscall"
	"unsafe"

	"antport/internal/hub/domain"
)

var (
	modAdvAPI32          = syscall.NewLazyDLL("advapi32.dll")
	procRegOpenKeyExW    = modAdvAPI32.NewProc("RegOpenKeyExW")
	procRegCreateKeyExW  = modAdvAPI32.NewProc("RegCreateKeyExW")
	procRegEnumKeyExW    = modAdvAPI32.NewProc("RegEnumKeyExW")
	procRegQueryValueExW = modAdvAPI32.NewProc("RegQueryValueExW")
	procRegSetValueExW   = modAdvAPI32.NewProc("RegSetValueExW")
	procRegCloseKey      = modAdvAPI32.NewProc("RegCloseKey")
)

const (
	hkeyLocalMachine = uintptr(0x80000002)
	keyRead          = 0x20019
	keyWrite         = 0x20006
	regBinary        = 3
	regDWord         = 4
	regQWord         = 11
	errAccessDenied  = 5
	errFileNotFound  = 2
	errNoMoreItems   = 259

	bthKeysRoot    = `SYSTEM\CurrentControlSet\Services\BTHPORT\Parameters\Keys`
	bthDevicesRoot = `SYSTEM\CurrentControlSet\Services\BTHPORT\Parameters\Devices`
)

// ReadLocalBondingState reads BLE pairing keys directly from Windows BTHPORT registry
// using standard authorized Win32 APIs (advapi32.dll). Requires NT AUTHORITY\SYSTEM
// service context; returns an honest user-friendly error when access is denied.
func ReadLocalBondingState(clusterMAC, deviceMAC string) (domain.BondingState, error) {
	devCompact := strings.ToLower(strings.ReplaceAll(domain.NormalizeMAC(deviceMAC), ":", ""))
	if len(devCompact) != 12 {
		return domain.BondingState{}, fmt.Errorf("无效的蓝牙设备 MAC: %s", deviceMAC)
	}

	hKeys, err := regOpenKey(hkeyLocalMachine, bthKeysRoot, keyRead)
	if err != nil {
		if errors.Is(err, syscall.Errno(errAccessDenied)) {
			return domain.BondingState{}, errors.New("Windows 需要以 SYSTEM 系统服务运行 ant-agent 才能自动读取蓝牙配对信息（普通用户或管理员默认无权读取系统蓝牙密钥）")
		}
		return domain.BondingState{}, fmt.Errorf("打开 Windows 蓝牙密钥表失败: %w", err)
	}
	defer procRegCloseKey.Call(hKeys)

	adapterCandidates := make([]string, 0, 4)
	if c := strings.ToLower(strings.ReplaceAll(domain.NormalizeMAC(clusterMAC), ":", "")); len(c) == 12 {
		adapterCandidates = append(adapterCandidates, c)
	}
	if sub, serr := regEnumSubKeys(hKeys); serr == nil {
		adapterCandidates = append(adapterCandidates, sub...)
	}

	var foundAdapter string
	var hDev uintptr
	for _, ad := range adapterCandidates {
		h, oerr := regOpenKey(hKeys, ad+`\`+devCompact, keyRead)
		if oerr == nil {
			foundAdapter = ad
			hDev = h
			break
		}
	}
	if hDev == 0 {
		return domain.BondingState{}, fmt.Errorf("未在 Windows 注册表中找到设备 %s 的配对信息（请确认已在本机配对）", domain.NormalizeMAC(deviceMAC))
	}
	defer procRegCloseKey.Call(hDev)

	st := domain.BondingState{
		ClusterMAC:  domain.NormalizeMAC(foundAdapter),
		DeviceMAC:   domain.NormalizeMAC(devCompact),
		AddressType: readWindowsLEAddressType(devCompact),
		KeySize:     16,
	}

	if ltk, _, err := regQueryBytes(hDev, "LTK"); err == nil && len(ltk) == 16 {
		st.LTKHex = WinKeyBytesToBlueZHex(ltk)
	}
	if irk, _, err := regQueryBytes(hDev, "IRK"); err == nil && len(irk) == 16 {
		st.IRKHex = WinKeyBytesToBlueZHex(irk)
	}
	if erand, _, err := regQueryBytes(hDev, "ERand"); err == nil && len(erand) > 0 {
		st.ERand = WinERandBytesToUint64(erand)
	}
	if ediv, _, err := regQueryBytes(hDev, "EDIV"); err == nil && len(ediv) >= 2 {
		st.EDIV = WinEDIVBytesToUint16(ediv)
	}
	if kl, _, err := regQueryBytes(hDev, "KeyLength"); err == nil && len(kl) >= 1 && kl[0] > 0 {
		st.KeySize = kl[0]
	}
	if auth, _, err := regQueryBytes(hDev, "AuthReq"); err == nil && len(auth) >= 1 {
		st.Authenticated = (auth[0] & 0x04) != 0
	}
	if st.LTKHex == "" && st.IRKHex == "" {
		return domain.BondingState{}, fmt.Errorf("已找到设备 %s 的注册表项，但未包含可用的 BLE 配对密钥", st.DeviceMAC)
	}
	return st, nil
}

// SyncLocalBondingState writes synced BLE pairing keys back into Windows BTHPORT registry
// when running with authorized SYSTEM service permission.
func SyncLocalBondingState(stateDir string, st domain.BondingState) error {
	_ = stateDir
	devCompact := strings.ToLower(strings.ReplaceAll(domain.NormalizeMAC(st.DeviceMAC), ":", ""))
	adCompact := strings.ToLower(strings.ReplaceAll(domain.NormalizeMAC(st.ClusterMAC), ":", ""))
	if len(devCompact) != 12 || len(adCompact) != 12 {
		return errors.New("Windows 写入配对信息需要合法的适配器与设备 MAC")
	}
	hDev, err := regCreateKey(hkeyLocalMachine, bthKeysRoot+`\`+adCompact+`\`+devCompact, keyWrite)
	if err != nil {
		if errors.Is(err, syscall.Errno(errAccessDenied)) {
			return errors.New("Windows 需要以 SYSTEM 系统服务运行 ant-agent 才能自动写入蓝牙配对信息")
		}
		return fmt.Errorf("创建/打开 Windows 蓝牙密钥项失败: %w", err)
	}
	defer procRegCloseKey.Call(hDev)

	if st.LTKHex != "" {
		raw, err := BlueZHexToWinKeyBytes(st.LTKHex)
		if err != nil || len(raw) != 16 {
			return errors.New("invalid LTK hex length")
		}
		if err := regSetBytes(hDev, "LTK", regBinary, raw); err != nil {
			return err
		}
	}
	if st.IRKHex != "" {
		raw, err := BlueZHexToWinKeyBytes(st.IRKHex)
		if err == nil && len(raw) == 16 {
			_ = regSetBytes(hDev, "IRK", regBinary, raw)
		}
	}
	_ = regSetBytes(hDev, "ERand", regQWord, Uint64ToWinERandBytes(st.ERand))
	_ = regSetBytes(hDev, "EDIV", regDWord, Uint16ToWinEDIVBytes(st.EDIV))
	ks := uint32(st.KeySize)
	if ks == 0 {
		ks = 16
	}
	var ksBuf [4]byte
	binary.LittleEndian.PutUint32(ksBuf[:], ks)
	_ = regSetBytes(hDev, "KeyLength", regDWord, ksBuf[:])
	return nil
}

func readWindowsLEAddressType(devCompact string) string {
	hDev, err := regOpenKey(hkeyLocalMachine, bthDevicesRoot+`\`+devCompact, keyRead)
	if err != nil {
		return "random"
	}
	defer procRegCloseKey.Call(hDev)
	raw, _, err := regQueryBytes(hDev, "LEAddressType")
	if err != nil || len(raw) < 4 {
		return "random"
	}
	if binary.LittleEndian.Uint32(raw[:4]) == 0 {
		return "public"
	}
	return "random"
}

func regOpenKey(root uintptr, subPath string, access uint32) (uintptr, error) {
	p, err := syscall.UTF16PtrFromString(subPath)
	if err != nil {
		return 0, err
	}
	var h uintptr
	ret, _, _ := procRegOpenKeyExW.Call(root, uintptr(unsafe.Pointer(p)), 0, uintptr(access), uintptr(unsafe.Pointer(&h)))
	if ret != 0 {
		return 0, syscall.Errno(ret)
	}
	return h, nil
}

func regCreateKey(root uintptr, subPath string, access uint32) (uintptr, error) {
	p, err := syscall.UTF16PtrFromString(subPath)
	if err != nil {
		return 0, err
	}
	var h uintptr
	var disp uint32
	ret, _, _ := procRegCreateKeyExW.Call(root, uintptr(unsafe.Pointer(p)), 0, 0, 0, uintptr(access), 0, uintptr(unsafe.Pointer(&h)), uintptr(unsafe.Pointer(&disp)))
	if ret != 0 {
		return 0, syscall.Errno(ret)
	}
	return h, nil
}

func regEnumSubKeys(hKey uintptr) ([]string, error) {
	var out []string
	var nameBuf [256]uint16
	for i := uint32(0); ; i++ {
		nameLen := uint32(len(nameBuf))
		ret, _, _ := procRegEnumKeyExW.Call(hKey, uintptr(i), uintptr(unsafe.Pointer(&nameBuf[0])), uintptr(unsafe.Pointer(&nameLen)), 0, 0, 0, 0)
		if ret == errNoMoreItems {
			break
		}
		if ret != 0 {
			return out, syscall.Errno(ret)
		}
		out = append(out, syscall.UTF16ToString(nameBuf[:nameLen]))
	}
	return out, nil
}

func regQueryBytes(hKey uintptr, valueName string) ([]byte, uint32, error) {
	p, err := syscall.UTF16PtrFromString(valueName)
	if err != nil {
		return nil, 0, err
	}
	var vType uint32
	var sz uint32
	ret, _, _ := procRegQueryValueExW.Call(hKey, uintptr(unsafe.Pointer(p)), 0, uintptr(unsafe.Pointer(&vType)), 0, uintptr(unsafe.Pointer(&sz)))
	if ret != 0 {
		return nil, 0, syscall.Errno(ret)
	}
	if sz == 0 {
		return nil, vType, nil
	}
	buf := make([]byte, sz)
	ret, _, _ = procRegQueryValueExW.Call(hKey, uintptr(unsafe.Pointer(p)), 0, uintptr(unsafe.Pointer(&vType)), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&sz)))
	if ret != 0 {
		return nil, 0, syscall.Errno(ret)
	}
	return buf[:sz], vType, nil
}

func regSetBytes(hKey uintptr, valueName string, vType uint32, data []byte) error {
	p, err := syscall.UTF16PtrFromString(valueName)
	if err != nil {
		return err
	}
	var ptr uintptr
	if len(data) > 0 {
		ptr = uintptr(unsafe.Pointer(&data[0]))
	}
	ret, _, _ := procRegSetValueExW.Call(hKey, uintptr(unsafe.Pointer(p)), 0, uintptr(vType), ptr, uintptr(len(data)))
	if ret != 0 {
		return syscall.Errno(ret)
	}
	return nil
}
