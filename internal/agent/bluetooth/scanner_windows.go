//go:build windows

package bluetooth

import (
	"fmt"
	"regexp"
	"strings"
	"syscall"
	"unsafe"

	"antport/internal/hub/domain"
)

var (
	modSetupAPI                  = syscall.NewLazyDLL("setupapi.dll")
	procSetupDiGetClassDevsW     = modSetupAPI.NewProc("SetupDiGetClassDevsW")
	procSetupDiEnumDeviceInfo    = modSetupAPI.NewProc("SetupDiEnumDeviceInfo")
	procSetupDiGetDeviceInstIDW  = modSetupAPI.NewProc("SetupDiGetDeviceInstanceIdW")
	procSetupDiGetDeviceRegPropW = modSetupAPI.NewProc("SetupDiGetDeviceRegistryPropertyW")
	procSetupDiGetDevicePropW    = modSetupAPI.NewProc("SetupDiGetDevicePropertyW")
	procSetupDiDestroyDevInfoLst = modSetupAPI.NewProc("SetupDiDestroyDeviceInfoList")

	modBthProps                  = syscall.NewLazyDLL("bthprops.cpl")
	procBluetoothFindFirstDevice = modBthProps.NewProc("BluetoothFindFirstDevice")
	procBluetoothFindNextDevice  = modBthProps.NewProc("BluetoothFindNextDevice")
	procBluetoothFindDeviceClose = modBthProps.NewProc("BluetoothFindDeviceClose")
)

const (
	digcfPresent         = 0x00000002
	spdrpDeviceDesc      = 0x00000000
	spdrpFriendlyName    = 0x0000000C
	invalidHandleValue   = ^uintptr(0)
	devPropTypeBoolean   = 0x00000011
	devPropTypeUInt32    = 0x00000007
	devPropTypeUInt64    = 0x00000009
	devPropTypeUInt16    = 0x00000005
	devPropTypeString    = 0x00000012
)

type winGUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

type devPropKey struct {
	FmtID winGUID
	PID   uint32
}

type spDevInfoData struct {
	CbSize    uint32
	ClassGUID winGUID
	DevInst   uint32
	Reserved  uintptr
}

var (
	// GUID_DEVCLASS_BLUETOOTH {E0CBF06C-CD8B-4647-BB8A-263B43F0F974}
	guidDevClassBluetooth = winGUID{0xE0CBF06C, 0xCD8B, 0x4647, [8]byte{0xBB, 0x8A, 0x26, 0x3B, 0x43, 0xF0, 0xF9, 0x74}}
	// GUID_DEVCLASS_KEYBOARD {4D36E96B-E325-11CE-BFC1-08002BE10318}
	guidDevClassKeyboard = winGUID{0x4D36E96B, 0xE325, 0x11CE, [8]byte{0xBF, 0xC1, 0x08, 0x00, 0x2B, 0xE1, 0x03, 0x18}}
	// GUID_DEVCLASS_MOUSE {4D36E96F-E325-11CE-BFC1-08002BE10318}
	guidDevClassMouse = winGUID{0x4D36E96F, 0xE325, 0x11CE, [8]byte{0xBF, 0xC1, 0x08, 0x00, 0x2B, 0xE1, 0x03, 0x18}}

	// DEVPKEY_Device_IsConnected {83DA6326-97A6-4088-9453-A1923F573B29}, 15
	devKeyIsConnected = devPropKey{
		FmtID: winGUID{0x83DA6326, 0x97A6, 0x4088, [8]byte{0x94, 0x53, 0xA1, 0x92, 0x3F, 0x57, 0x3B, 0x29}},
		PID:   15,
	}
	// DEVPKEY_Device_ContainerId {8C7ED206-3F8A-4827-B3AB-AE9E1FAEFC6C}, 2
	devKeyContainerID = devPropKey{
		FmtID: winGUID{0x8C7ED206, 0x3F8A, 0x4827, [8]byte{0xB3, 0xAB, 0xAE, 0x9E, 0x1F, 0xAE, 0xFC, 0x6C}},
		PID:   2,
	}
	// DEVPKEY_Bluetooth_DeviceAddress {2BD67D8B-8BEB-48D5-87E0-6CDA3428040A}, 1
	devKeyBTAddress = devPropKey{
		FmtID: winGUID{0x2BD67D8B, 0x8BEB, 0x48D5, [8]byte{0x87, 0xE0, 0x6C, 0xDA, 0x34, 0x28, 0x04, 0x0A}},
		PID:   1,
	}
	// DEVPKEY_Bluetooth_ClassOfDevice {2BD67D8B-8BEB-48D5-87E0-6CDA3428040A}, 10
	devKeyBTCOD = devPropKey{
		FmtID: winGUID{0x2BD67D8B, 0x8BEB, 0x48D5, [8]byte{0x87, 0xE0, 0x6C, 0xDA, 0x34, 0x28, 0x04, 0x0A}},
		PID:   10,
	}
	// DEVPKEY_Bluetooth_DeviceFlags / Appearance fallback {2BD67D8B-8BEB-48D5-87E0-6CDA3428040A}, 12
	devKeyBTFlags = devPropKey{
		FmtID: winGUID{0x2BD67D8B, 0x8BEB, 0x48D5, [8]byte{0x87, 0xE0, 0x6C, 0xDA, 0x34, 0x28, 0x04, 0x0A}},
		PID:   12,
	}
)

var (
	reBTDevMAC   = regexp.MustCompile(`(?i)DEV_([0-9A-F]{12})`)
	reBTVIDPID   = regexp.MustCompile(`(?i)VID&([0-9A-F]{4,6})_PID&([0-9A-F]{4})`)
)

type btSystemTime struct {
	Year, Month, DayOfWeek, Day, Hour, Minute, Second, Milliseconds uint16
}

type btDeviceSearchParams struct {
	DwSize               uint32
	FReturnAuthenticated int32
	FReturnRemembered    int32
	FReturnUnknown       int32
	FReturnConnected     int32
	FIssueInquiry        int32
	CTimeoutMultiplier   uint8
	_                    [7]byte
	HRadio               uintptr
}

type btDeviceInfo struct {
	DwSize          uint32
	_               uint32
	Address         uint64
	UlClassofDevice uint32
	FConnected      int32
	FRemembered     int32
	FAuthenticated  int32
	StLastSeen      btSystemTime
	StLastUsed      btSystemTime
	SzName          [248]uint16
}

// ScanConnectedDevices enumerates BOTH Classic Bluetooth (BR/EDR) and Bluetooth Low Energy
// (BLE / Bluetooth 5.0) devices currently connected on Windows using Pure Go Win32 APIs.
// ContainerId correlation accurately tags BLE keyboards/mice even when CoD is zero.
func ScanConnectedDevices() ([]domain.BTDeviceInfo, error) {
	// Step 1: Collect ContainerIDs belonging to present Keyboard & Mouse PnP devices.
	kbdContainers := collectClassContainers(guidDevClassKeyboard)
	mouseContainers := collectClassContainers(guidDevClassMouse)

	// Step 2: Enumerate Bluetooth PnP devices (covers both BTHLE\DEV_* and BTHENUM\DEV_*).
	byMAC := make(map[string]domain.BTDeviceInfo)
	order := make([]string, 0)

	scanPnPBluetooth(byMAC, &order, kbdContainers, mouseContainers)

	// Step 3: Merge legacy bthprops.cpl results for any Classic BT devices with richer metadata.
	scanClassicBthProps(byMAC, &order)

	out := make([]domain.BTDeviceInfo, 0, len(order))
	for _, mac := range order {
		d := byMAC[mac]
		if !d.Connected {
			continue
		}
		out = append(out, d)
	}
	return out, nil
}

func scanPnPBluetooth(byMAC map[string]domain.BTDeviceInfo, order *[]string, kbdContainers, mouseContainers map[winGUID]bool) {
	hInfo, _, _ := procSetupDiGetClassDevsW.Call(
		uintptr(unsafe.Pointer(&guidDevClassBluetooth)),
		0, 0,
		digcfPresent,
	)
	if hInfo == invalidHandleValue || hInfo == 0 {
		return
	}
	defer procSetupDiDestroyDevInfoLst.Call(hInfo)

	// Collect VID/PID from present BTHLEDEVICE\ / BTHENUM\ child instance IDs (zero air traffic).
	vidPidByMAC := make(map[string][2]string)
	for idx := uintptr(0); ; idx++ {
		var dev spDevInfoData
		dev.CbSize = uint32(unsafe.Sizeof(dev))
		ok, _, _ := procSetupDiEnumDeviceInfo.Call(hInfo, idx, uintptr(unsafe.Pointer(&dev)))
		if ok == 0 {
			break
		}
		instID := getDeviceInstanceID(hInfo, &dev)
		if m := reBTVIDPID.FindStringSubmatch(instID); len(m) == 3 {
			if mm := reBTDevMAC.FindStringSubmatch(instID); len(mm) == 2 {
				vid := domain.NormalizeUSBHexID(m[1])
				pid := domain.NormalizeUSBHexID(m[2])
				if vid != "" && pid != "" {
					vidPidByMAC[domain.NormalizeMAC(mm[1])] = [2]string{vid, pid}
				}
			} else {
				// BTHLEDEVICE\{...}_DEV_VID&023151_PID&5027_REV&0300_F4EE254E486D\...
				upper := strings.ToUpper(instID)
				if idx2 := strings.LastIndex(upper, "_"); idx2 >= 0 {
					tail := upper[idx2+1:]
					if slash := strings.IndexAny(tail, "\\&"); slash >= 0 {
						tail = tail[:slash]
					}
					if len(tail) == 12 {
						vid := domain.NormalizeUSBHexID(m[1])
						pid := domain.NormalizeUSBHexID(m[2])
						if vid != "" && pid != "" {
							vidPidByMAC[domain.NormalizeMAC(tail)] = [2]string{vid, pid}
						}
					}
				}
			}
		}
	}

	for idx := uintptr(0); ; idx++ {
		var dev spDevInfoData
		dev.CbSize = uint32(unsafe.Sizeof(dev))
		ok, _, _ := procSetupDiEnumDeviceInfo.Call(hInfo, idx, uintptr(unsafe.Pointer(&dev)))
		if ok == 0 {
			break
		}
		instID := getDeviceInstanceID(hInfo, &dev)
		upper := strings.ToUpper(instID)
		// Only root paired/connected device nodes: BTHLE\DEV_<MAC>\... or BTHENUM\DEV_<MAC>\...
		if !strings.HasPrefix(upper, "BTHLE\\DEV_") && !strings.HasPrefix(upper, "BTHENUM\\DEV_") {
			continue
		}

		// Check real-time connection state via DEVPKEY_Device_IsConnected.
		connected, hasConnProp := getDevPropBool(hInfo, &dev, devKeyIsConnected)
		if hasConnProp && !connected {
			continue
		}
		if !hasConnProp {
			// Skip ambiguous nodes without connection state unless bthprops confirms connected.
			continue
		}

		mac := extractMACFromDev(hInfo, &dev, instID)
		if mac == "" {
			continue
		}

		name := getDevRegString(hInfo, &dev, spdrpFriendlyName)
		if name == "" {
			name = getDevRegString(hInfo, &dev, spdrpDeviceDesc)
		}
		if name == "" {
			name = "Bluetooth Device"
		}

		cod, _ := getDevPropUInt32(hInfo, &dev, devKeyBTCOD)
		cat := ClassifyCoD(cod)

		// Correlate with Windows Keyboard / Mouse device classes via ContainerId (works reliably for BLE HOGP!).
		cid, hasCID := getDevPropGUID(hInfo, &dev, devKeyContainerID)
		if hasCID {
			isKbd := kbdContainers[cid]
			isMouse := mouseContainers[cid]
			switch {
			case isKbd && isMouse:
				cat = "combo"
			case isKbd:
				cat = "keyboard"
			case isMouse:
				cat = "mouse"
			}
		}

		// Fallback name heuristics when CoD & ContainerId are absent.
		if cat == "other" || cat == "ble" || cat == "hid" {
			cat = refineCategoryByName(name, cat)
		}

		if existing, exists := byMAC[mac]; exists {
			existing.Connected = existing.Connected || connected
			if existing.Name == "Bluetooth Device" && name != "" {
				existing.Name = name
			}
			if (existing.Category == "ble" || existing.Category == "other") && cat != "ble" && cat != "other" {
				existing.Category = cat
			}
			if existing.ClassOfDevice == 0 && cod != 0 {
				existing.ClassOfDevice = cod
			}
			byMAC[mac] = existing
			continue
		}

		vp := vidPidByMAC[domain.NormalizeMAC(mac)]
		_ = devKeyBTFlags
		byMAC[mac] = domain.BTDeviceInfo{
			MAC:           mac,
			Name:          name,
			ClassOfDevice: cod,
			Category:      cat,
			Connected:     connected,
			Paired:        true,
			VendorID:      vp[0],
			ProductID:     vp[1],
			SerialNumber:  getCachedBLESerial(mac),
		}
		*order = append(*order, mac)
	}
}

func scanClassicBthProps(byMAC map[string]domain.BTDeviceInfo, order *[]string) {
	if err := procBluetoothFindFirstDevice.Find(); err != nil {
		return
	}
	params := btDeviceSearchParams{
		DwSize:               uint32(unsafe.Sizeof(btDeviceSearchParams{})),
		FReturnAuthenticated: 0,
		FReturnRemembered:    0,
		FReturnUnknown:       0,
		FReturnConnected:     1,
		FIssueInquiry:        0,
	}
	var info btDeviceInfo
	info.DwSize = uint32(unsafe.Sizeof(info))

	hFind, _, _ := procBluetoothFindFirstDevice.Call(
		uintptr(unsafe.Pointer(&params)),
		uintptr(unsafe.Pointer(&info)),
	)
	if hFind == 0 {
		return
	}
	defer procBluetoothFindDeviceClose.Call(hFind)

	for {
		mac := formatBTAddr(info.Address)
		name := syscall.UTF16ToString(info.SzName[:])
		if name == "" {
			name = "Bluetooth Device"
		}
		cat := refineCategoryByName(name, ClassifyCoD(info.UlClassofDevice))
		if existing, exists := byMAC[mac]; exists {
			existing.Connected = existing.Connected || info.FConnected != 0
			if existing.ClassOfDevice == 0 && info.UlClassofDevice != 0 {
				existing.ClassOfDevice = info.UlClassofDevice
			}
			if (existing.Category == "ble" || existing.Category == "other") && cat != "ble" && cat != "other" {
				existing.Category = cat
			}
			byMAC[mac] = existing
		} else if info.FConnected != 0 {
			byMAC[mac] = domain.BTDeviceInfo{
				MAC:           mac,
				Name:          name,
				ClassOfDevice: info.UlClassofDevice,
				Category:      cat,
				Connected:     true,
				Paired:        info.FRemembered != 0 || info.FAuthenticated != 0,
			}
			*order = append(*order, mac)
		}

		info = btDeviceInfo{DwSize: uint32(unsafe.Sizeof(btDeviceInfo{}))}
		r, _, _ := procBluetoothFindNextDevice.Call(hFind, uintptr(unsafe.Pointer(&info)))
		if r == 0 {
			break
		}
	}
}

func collectClassContainers(classGUID winGUID) map[winGUID]bool {
	out := make(map[winGUID]bool)
	hInfo, _, _ := procSetupDiGetClassDevsW.Call(
		uintptr(unsafe.Pointer(&classGUID)),
		0, 0,
		digcfPresent,
	)
	if hInfo == invalidHandleValue || hInfo == 0 {
		return out
	}
	defer procSetupDiDestroyDevInfoLst.Call(hInfo)

	for idx := uintptr(0); ; idx++ {
		var dev spDevInfoData
		dev.CbSize = uint32(unsafe.Sizeof(dev))
		ok, _, _ := procSetupDiEnumDeviceInfo.Call(hInfo, idx, uintptr(unsafe.Pointer(&dev)))
		if ok == 0 {
			break
		}
		if cid, has := getDevPropGUID(hInfo, &dev, devKeyContainerID); has {
			out[cid] = true
		}
	}
	return out
}

func getDeviceInstanceID(hInfo uintptr, dev *spDevInfoData) string {
	var buf [512]uint16
	var needed uint32
	ok, _, _ := procSetupDiGetDeviceInstIDW.Call(
		hInfo,
		uintptr(unsafe.Pointer(dev)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)),
		uintptr(unsafe.Pointer(&needed)),
	)
	if ok == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:])
}

func getDevRegString(hInfo uintptr, dev *spDevInfoData, prop uint32) string {
	var buf [512]uint16
	var regType, needed uint32
	ok, _, _ := procSetupDiGetDeviceRegPropW.Call(
		hInfo,
		uintptr(unsafe.Pointer(dev)),
		uintptr(prop),
		uintptr(unsafe.Pointer(&regType)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)*2),
		uintptr(unsafe.Pointer(&needed)),
	)
	if ok == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:])
}

func getDevPropBool(hInfo uintptr, dev *spDevInfoData, key devPropKey) (bool, bool) {
	var propType, needed uint32
	var val byte
	ok, _, _ := procSetupDiGetDevicePropW.Call(
		hInfo,
		uintptr(unsafe.Pointer(dev)),
		uintptr(unsafe.Pointer(&key)),
		uintptr(unsafe.Pointer(&propType)),
		uintptr(unsafe.Pointer(&val)),
		1,
		uintptr(unsafe.Pointer(&needed)),
		0,
	)
	if ok == 0 || propType != devPropTypeBoolean {
		return false, false
	}
	return val != 0, true
}

func getDevPropUInt32(hInfo uintptr, dev *spDevInfoData, key devPropKey) (uint32, bool) {
	var propType, needed uint32
	var val uint32
	ok, _, _ := procSetupDiGetDevicePropW.Call(
		hInfo,
		uintptr(unsafe.Pointer(dev)),
		uintptr(unsafe.Pointer(&key)),
		uintptr(unsafe.Pointer(&propType)),
		uintptr(unsafe.Pointer(&val)),
		4,
		uintptr(unsafe.Pointer(&needed)),
		0,
	)
	if ok == 0 || (propType != devPropTypeUInt32 && propType != devPropTypeUInt16) {
		return 0, false
	}
	return val, true
}

func getDevPropGUID(hInfo uintptr, dev *spDevInfoData, key devPropKey) (winGUID, bool) {
	var propType, needed uint32
	var val winGUID
	ok, _, _ := procSetupDiGetDevicePropW.Call(
		hInfo,
		uintptr(unsafe.Pointer(dev)),
		uintptr(unsafe.Pointer(&key)),
		uintptr(unsafe.Pointer(&propType)),
		uintptr(unsafe.Pointer(&val)),
		uintptr(unsafe.Sizeof(val)),
		uintptr(unsafe.Pointer(&needed)),
		0,
	)
	if ok == 0 {
		return winGUID{}, false
	}
	return val, true
}

func extractMACFromDev(hInfo uintptr, dev *spDevInfoData, instID string) string {
	var propType, needed uint32
	var buf [64]byte
	ok, _, _ := procSetupDiGetDevicePropW.Call(
		hInfo,
		uintptr(unsafe.Pointer(dev)),
		uintptr(unsafe.Pointer(&devKeyBTAddress)),
		uintptr(unsafe.Pointer(&propType)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)),
		uintptr(unsafe.Pointer(&needed)),
		0,
	)
	if ok != 0 {
		switch propType {
		case devPropTypeUInt64:
			if needed >= 8 {
				return formatBTAddr(*(*uint64)(unsafe.Pointer(&buf[0])))
			}
		case devPropTypeString:
			u16 := make([]uint16, needed/2)
			for i := range u16 {
				u16[i] = uint16(buf[i*2]) | uint16(buf[i*2+1])<<8
			}
			s := strings.ToUpper(strings.TrimSpace(syscall.UTF16ToString(u16)))
			if len(s) == 12 {
				return fmt.Sprintf("%s:%s:%s:%s:%s:%s", s[0:2], s[2:4], s[4:6], s[6:8], s[8:10], s[10:12])
			}
		}
	}
	if m := reBTDevMAC.FindStringSubmatch(instID); len(m) == 2 {
		s := strings.ToUpper(m[1])
		return fmt.Sprintf("%s:%s:%s:%s:%s:%s", s[0:2], s[2:4], s[4:6], s[6:8], s[8:10], s[10:12])
	}
	return ""
}

func refineCategoryByName(name, fallback string) string {
	lower := strings.ToLower(name)
	switch {
	case strings.Contains(lower, "keyboard") || strings.Contains(lower, "kbd") || strings.Contains(lower, "keychron") || strings.Contains(lower, "magic k"):
		return "keyboard"
	case strings.Contains(lower, "mouse") || strings.Contains(lower, "trackpad") || strings.Contains(lower, "mx master") || strings.Contains(lower, "anywhere"):
		return "mouse"
	case strings.Contains(lower, "airpods") || strings.Contains(lower, "headphone") || strings.Contains(lower, "headset") || strings.Contains(lower, "speaker") || strings.Contains(lower, "buds") || strings.Contains(lower, "wh-1000"):
		return "audio"
	default:
		return fallback
	}
}

func formatBTAddr(addr uint64) string {
	return fmt.Sprintf("%02X:%02X:%02X:%02X:%02X:%02X",
		byte(addr>>40), byte(addr>>32), byte(addr>>24),
		byte(addr>>16), byte(addr>>8), byte(addr))
}
