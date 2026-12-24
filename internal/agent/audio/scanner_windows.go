//go:build windows && !no_audio

package audio

import (
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"antport/internal/hub/domain"
)

var (
	modOle32             = syscall.NewLazyDLL("ole32.dll")
	procCoInitializeEx   = modOle32.NewProc("CoInitializeEx")
	procCoUninitialize   = modOle32.NewProc("CoUninitialize")
	procCoCreateInstance = modOle32.NewProc("CoCreateInstance")
	procCoTaskMemFree    = modOle32.NewProc("CoTaskMemFree")
	procPropVariantClear = modOle32.NewProc("PropVariantClear")
)

const (
	coinitMultithreaded = 0x0
	clsctxAll           = 0x17
	eRender             = 0
	eCapture            = 1
	eConsole            = 0
	deviceStateActive   = 0x00000001
	stgmRead            = 0

	vtUI4   = 19
	vtLPWStr = 31
)

type comGUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

type propertyKey struct {
	FmtID comGUID
	PID   uint32
}

// PROPVARIANT on 64-bit Windows (24 bytes).
type propVariant struct {
	VT         uint16
	WReserved1 uint16
	WReserved2 uint16
	WReserved3 uint16
	Val        uintptr
	Val2       uintptr
}

var (
	clsidMMDeviceEnumerator = comGUID{0xBCDE0395, 0xE52F, 0x467C, [8]byte{0x8E, 0x3D, 0xC4, 0x57, 0x92, 0x91, 0x69, 0x2E}}
	iidIMMDeviceEnumerator  = comGUID{0xA95664D2, 0x9614, 0x4F35, [8]byte{0xA7, 0x46, 0xDE, 0x8D, 0xB6, 0x36, 0x17, 0xE6}}

	// PKEY_Device_FriendlyName {A45C254E-DF1C-4EFD-8020-67D146A850E0}, 14
	pkeyFriendlyName = propertyKey{
		FmtID: comGUID{0xA45C254E, 0xDF1C, 0x4EFD, [8]byte{0x80, 0x20, 0x67, 0xD1, 0x46, 0xA8, 0x50, 0xE0}},
		PID:   14,
	}
	// PKEY_Device_EnumeratorName {A45C254E-DF1C-4EFD-8020-67D146A850E0}, 24
	pkeyEnumeratorName = propertyKey{
		FmtID: comGUID{0xA45C254E, 0xDF1C, 0x4EFD, [8]byte{0x80, 0x20, 0x67, 0xD1, 0x46, 0xA8, 0x50, 0xE0}},
		PID:   24,
	}
	// PKEY_Device_InstanceId {B3F8FA53-0004-438E-9003-51A46E139BFC}, 2
	pkeyDeviceInstanceID = propertyKey{
		FmtID: comGUID{0xB3F8FA53, 0x0004, 0x438E, [8]byte{0x90, 0x03, 0x51, 0xA4, 0x6E, 0x13, 0x9B, 0xFC}},
		PID:   2,
	}
	// PKEY_AudioEndpoint_FormFactor {1DA5D803-D492-4EDD-8C23-E0C0FFEE7F0E}, 0
	pkeyFormFactor = propertyKey{
		FmtID: comGUID{0x1DA5D803, 0xD492, 0x4EDD, [8]byte{0x8C, 0x23, 0xE0, 0xC0, 0xFF, 0xEE, 0x7F, 0x0E}},
		PID:   0,
	}
)

// Minimal COM vtable wrappers.
func comRelease(obj uintptr) {
	if obj == 0 {
		return
	}
	vtbl := *(*uintptr)(unsafe.Pointer(obj))
	release := *(*uintptr)(unsafe.Pointer(vtbl + 2*unsafe.Sizeof(uintptr(0))))
	syscall.SyscallN(release, obj)
}

func vtblMethod(obj uintptr, index uintptr) uintptr {
	vtbl := *(*uintptr)(unsafe.Pointer(obj))
	return *(*uintptr)(unsafe.Pointer(vtbl + index*unsafe.Sizeof(uintptr(0))))
}

// ScanAudioDevices enumerates real physical Windows audio hardware devices
// (filtering out ROOT/SWD software virtual devices like Steam Streaming or VB-Cable).
func ScanAudioDevices() ([]domain.AudioDeviceInfo, error) {
	return ScanAudioDevicesWithOptions(false)
}

// ScanAudioDevicesWithOptions enumerates active Windows audio devices; when includeVirtual
// is false (default), software/virtual audio drivers are excluded.
func ScanAudioDevicesWithOptions(includeVirtual bool) ([]domain.AudioDeviceInfo, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hr, _, _ := procCoInitializeEx.Call(0, coinitMultithreaded)
	if hr == 0 || hr == 1 {
		defer procCoUninitialize.Call()
	}

	var enum uintptr
	hr, _, _ = procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidMMDeviceEnumerator)),
		0,
		clsctxAll,
		uintptr(unsafe.Pointer(&iidIMMDeviceEnumerator)),
		uintptr(unsafe.Pointer(&enum)),
	)
	if hr != 0 || enum == 0 {
		return nil, nil
	}
	defer comRelease(enum)

	var out []domain.AudioDeviceInfo
	out = append(out, enumFlow(enum, eRender, "render")...)
	out = append(out, enumFlow(enum, eCapture, "capture")...)
	if !includeVirtual {
		out = FilterHardwareOnly(out)
	}
	return out, nil
}

func enumFlow(enum uintptr, dataFlow uint32, role string) []domain.AudioDeviceInfo {
	// Default endpoint ID (IMMDeviceEnumerator::GetDefaultAudioEndpoint = vtbl[4]).
	defaultID := ""
	var defDev uintptr
	if hr, _, _ := syscall.SyscallN(vtblMethod(enum, 4), enum, uintptr(dataFlow), eConsole, uintptr(unsafe.Pointer(&defDev))); hr == 0 && defDev != 0 {
		defaultID = getMMDeviceID(defDev)
		comRelease(defDev)
	}

	// IMMDeviceEnumerator::EnumAudioEndpoints = vtbl[3]
	var coll uintptr
	if hr, _, _ := syscall.SyscallN(vtblMethod(enum, 3), enum, uintptr(dataFlow), deviceStateActive, uintptr(unsafe.Pointer(&coll))); hr != 0 || coll == 0 {
		return nil
	}
	defer comRelease(coll)

	// IMMDeviceCollection::GetCount = vtbl[3]
	var count uint32
	if hr, _, _ := syscall.SyscallN(vtblMethod(coll, 3), coll, uintptr(unsafe.Pointer(&count))); hr != 0 {
		return nil
	}

	var out []domain.AudioDeviceInfo
	for i := uint32(0); i < count; i++ {
		// IMMDeviceCollection::Item = vtbl[4]
		var dev uintptr
		if hr, _, _ := syscall.SyscallN(vtblMethod(coll, 4), coll, uintptr(i), uintptr(unsafe.Pointer(&dev))); hr != 0 || dev == 0 {
			continue
		}
		devID := getMMDeviceID(dev)
		if devID == "" {
			comRelease(dev)
			continue
		}

		name := devID
		enumName := ""
		instID := ""
		formFactor := -1

		// IMMDevice::OpenPropertyStore = vtbl[4]
		var store uintptr
		if hr, _, _ := syscall.SyscallN(vtblMethod(dev, 4), dev, stgmRead, uintptr(unsafe.Pointer(&store))); hr == 0 && store != 0 {
			if s, ok := getPropString(store, pkeyFriendlyName); ok && s != "" {
				name = s
			}
			if s, ok := getPropString(store, pkeyEnumeratorName); ok {
				enumName = s
			}
			if s, ok := getPropString(store, pkeyDeviceInstanceID); ok {
				instID = s
			}
			if ff, ok := getPropUInt32(store, pkeyFormFactor); ok {
				formFactor = int(ff)
			}
			comRelease(store)
		}
		comRelease(dev)

		isSPDIF := formFactor == 8
		isHDMI := formFactor == 9
		transport := ClassifyTransport(name, enumName, isSPDIF, isHDMI, instID)
		category := ClassifyCategory(role, name, formFactor)

		// Windows Bluetooth HFP/A2DP devices may have empty EnumeratorName; refine by ID/name.
		upperID := strings.ToUpper(devID)
		if transport == "ANALOG" && (strings.Contains(upperID, "BTH") || strings.Contains(strings.ToLower(name), "stereo")) {
			if strings.Contains(strings.ToLower(name), "hands-free") || strings.Contains(strings.ToLower(name), "airpods") || strings.Contains(strings.ToLower(name), "wh-1000") {
				transport = "BLUETOOTH"
			}
		}

		out = append(out, domain.AudioDeviceInfo{
			DeviceID:   devID,
			Name:       name,
			Role:       role,
			Category:   category,
			Transport:  transport,
			IsDefault:  devID == defaultID,
			Connected:  true,
			SystemPath: devID,
		})
	}
	return out
}

func getMMDeviceID(dev uintptr) string {
	// IMMDevice::GetId = vtbl[5]
	var ptr *uint16
	if hr, _, _ := syscall.SyscallN(vtblMethod(dev, 5), dev, uintptr(unsafe.Pointer(&ptr))); hr != 0 || ptr == nil {
		return ""
	}
	defer procCoTaskMemFree.Call(uintptr(unsafe.Pointer(ptr)))
	return utf16PtrToString(ptr)
}

func getPropString(store uintptr, key propertyKey) (string, bool) {
	// IPropertyStore::GetValue = vtbl[5]
	var pv propVariant
	if hr, _, _ := syscall.SyscallN(vtblMethod(store, 5), store, uintptr(unsafe.Pointer(&key)), uintptr(unsafe.Pointer(&pv))); hr != 0 {
		return "", false
	}
	defer procPropVariantClear.Call(uintptr(unsafe.Pointer(&pv)))
	if pv.VT != vtLPWStr || pv.Val == 0 {
		return "", false
	}
	return utf16PtrToString((*uint16)(unsafe.Pointer(pv.Val))), true
}

func getPropUInt32(store uintptr, key propertyKey) (uint32, bool) {
	var pv propVariant
	if hr, _, _ := syscall.SyscallN(vtblMethod(store, 5), store, uintptr(unsafe.Pointer(&key)), uintptr(unsafe.Pointer(&pv))); hr != 0 {
		return 0, false
	}
	defer procPropVariantClear.Call(uintptr(unsafe.Pointer(&pv)))
	if pv.VT != vtUI4 {
		return 0, false
	}
	return uint32(pv.Val), true
}

func utf16PtrToString(p *uint16) string {
	if p == nil {
		return ""
	}
	var buf []uint16
	for i := 0; i < 1024; i++ {
		c := *(*uint16)(unsafe.Pointer(uintptr(unsafe.Pointer(p)) + uintptr(i)*2))
		if c == 0 {
			break
		}
		buf = append(buf, c)
	}
	return syscall.UTF16ToString(buf)
}
