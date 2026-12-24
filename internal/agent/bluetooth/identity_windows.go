//go:build windows && !no_bt_roam

package bluetooth

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"antport/internal/controlwire"
	"antport/internal/hub/domain"
)

var (
	procBluetoothFindFirstRadio = modBthProps.NewProc("BluetoothFindFirstRadio")
	procBluetoothFindRadioClose = modBthProps.NewProc("BluetoothFindRadioClose")
	procBluetoothGetRadioInfo   = modBthProps.NewProc("BluetoothGetRadioInfo")
)

type btFindRadioParams struct {
	DwSize uint32
}

// struct BLUETOOTH_RADIO_INFO (520 bytes on amd64: 4B dwSize + 4B pad + 8B address + 496B szName + 4B CoD + 2B lmp + 2B mfg).
type btRadioInfo struct {
	DwSize          uint32
	_               uint32
	Address         uint64
	SzName          [248]uint16
	UlClassofDevice uint32
	LmpSubversion   uint16
	Manufacturer    uint16
}

// ProbeLocalAdapter inspects the Windows Bluetooth radio via Pure Go bthprops.cpl.
// Windows native stack does not expose runtime Static Random or Public BD_ADDR overrides.
func ProbeLocalAdapter(stateDir string) domain.BTAdapterCapability {
	_ = stateDir
	params := btFindRadioParams{DwSize: uint32(unsafe.Sizeof(btFindRadioParams{}))}
	var hRadio uintptr
	hFind, _, _ := procBluetoothFindFirstRadio.Call(
		uintptr(unsafe.Pointer(&params)),
		uintptr(unsafe.Pointer(&hRadio)),
	)
	if hFind == 0 || hRadio == 0 {
		if name := findWindowsRadioNameViaSetupAPI(); name != "" {
			return domain.BTAdapterCapability{
				Available:        true,
				ControllerIndex:  0,
				ControllerName:   name,
				ActiveAddrType:   "public",
				Powered:          true,
				LESupported:      true,
				LEEnabled:        true,
				CanSetStaticAddr: false,
				CanSetPublicAddr: false,
				Reason:           "Windows 原生蓝牙栈不支持运行时修改 Static Random 或 Public 地址（可作为锚点节点或消费终端）",
				UpdatedAt:        time.Now().UTC(),
			}
		}
		return domain.BTAdapterCapability{
			Available:        false,
			CanSetStaticAddr: false,
			CanSetPublicAddr: false,
			Reason:           "未检测到可用的 Windows 蓝牙适配器（Windows 原生蓝牙栈不支持修改 Static Random 或 Public 地址）",
			UpdatedAt:        time.Now().UTC(),
		}
	}
	defer procBluetoothFindRadioClose.Call(hFind)
	defer syscall.CloseHandle(syscall.Handle(hRadio))

	var info btRadioInfo
	info.DwSize = uint32(unsafe.Sizeof(info))
	r, _, _ := procBluetoothGetRadioInfo.Call(hRadio, uintptr(unsafe.Pointer(&info)))
	if r != 0 {
		return domain.BTAdapterCapability{
			Available:        true,
			ActiveAddrType:   "public",
			Powered:          true,
			LESupported:      true,
			LEEnabled:        true,
			CanSetStaticAddr: false,
			CanSetPublicAddr: false,
			Reason:           fmt.Sprintf("Windows 原生蓝牙栈不支持修改 Static Random 或 Public 地址 (GetRadioInfo=0x%x)", r),
			UpdatedAt:        time.Now().UTC(),
		}
	}

	mac := formatBTAddr(info.Address)
	name := syscall.UTF16ToString(info.SzName[:])
	return domain.BTAdapterCapability{
		Available:        true,
		ControllerIndex:  0,
		ControllerName:   name,
		NativeBDAddr:     mac,
		ActiveBDAddr:     mac,
		ActiveAddrType:   "public",
		Powered:          true,
		LESupported:      true,
		LEEnabled:        true,
		CanSetStaticAddr: false,
		CanSetPublicAddr: false,
		Manufacturer:     info.Manufacturer,
		Reason:           "Windows 原生蓝牙栈不支持运行时修改 Static Random 或 Public 地址（可作为锚点节点或消费终端）",
		UpdatedAt:        time.Now().UTC(),
	}
}

func findWindowsRadioNameViaSetupAPI() string {
	hDevInfo, _, _ := procSetupDiGetClassDevsW.Call(
		uintptr(unsafe.Pointer(&guidDevClassBluetooth)),
		0,
		0,
		digcfPresent,
	)
	if hDevInfo == 0 || hDevInfo == invalidHandleValue {
		return ""
	}
	defer procSetupDiDestroyDevInfoLst.Call(hDevInfo)

	var di spDevInfoData
	di.CbSize = uint32(unsafe.Sizeof(di))
	for i := uint32(0); ; i++ {
		r, _, _ := procSetupDiEnumDeviceInfo.Call(hDevInfo, uintptr(i), uintptr(unsafe.Pointer(&di)))
		if r == 0 {
			break
		}
		instID := getDeviceInstanceID(hDevInfo, &di)
		upper := strings.ToUpper(instID)
		if strings.HasPrefix(upper, "USB\\") || strings.HasPrefix(upper, "PCI\\") || strings.HasPrefix(upper, "ACPI\\") {
			if name := getDevRegString(hDevInfo, &di, spdrpFriendlyName); name != "" {
				return name
			}
			if name := getDevRegString(hDevInfo, &di, spdrpDeviceDesc); name != "" {
				return name
			}
		}
	}
	return ""
}

func ApplyLocalIdentity(stateDir string, controllerIdx uint16, addr, addrType string) (domain.BTAdapterCapability, error) {
	_ = controllerIdx
	_ = addr
	_ = addrType
	cap := ProbeLocalAdapter(stateDir)
	err := errors.New("windows native Bluetooth stack does not support changing Static Random or Public BD_ADDR")
	cap.LastIdentityStatus = "FAILED"
	cap.LastIdentityError = err.Error()
	return cap, err
}

func RestorePersistedIdentity(stateDir string) (domain.BTAdapterCapability, bool, error) {
	_ = stateDir
	return domain.BTAdapterCapability{}, false, nil
}

func ExecuteAPAction(stateDir string, act controlwire.RoamingAPActionPayload, onBid func(deviceID, mac, addrType string, rssi int32)) error {
	_ = stateDir
	_ = onBid
	switch act.Action {
	case "DISCONNECT_AND_BLOCK":
		return disconnectAndBlockWindowsBLE(act.DeviceMAC, act.BlockSeconds)
	case "UNBLOCK":
		return restoreWindowsBLE(act.DeviceMAC)
	case "CONNECT_DEVICE":
		// Ensure any locally suppressed GATT services for this peripheral are restored and re-scanned.
		return restoreWindowsBLE(act.DeviceMAC)
	case "PREHEAT_SCAN":
		slog.Debug("windows native Bluetooth stack skips mgmt PREHEAT_SCAN", "mac", act.DeviceMAC)
		return nil
	default:
		return fmt.Errorf("windows native Bluetooth stack does not support roaming AP action %q", act.Action)
	}
}
