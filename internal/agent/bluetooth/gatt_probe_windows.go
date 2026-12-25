//go:build windows && !no_bt_roam

package bluetooth

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"antport/internal/hub/domain"
)

var (
	modBluetoothAPIs                     = syscall.NewLazyDLL("bluetoothapis.dll")
	procBluetoothGATTGetCharacteristics  = modBluetoothAPIs.NewProc("BluetoothGATTGetCharacteristics")
	procBluetoothGATTGetCharValue        = modBluetoothAPIs.NewProc("BluetoothGATTGetCharacteristicValue")
	procSetupDiEnumDeviceInterfaces      = modSetupAPI.NewProc("SetupDiEnumDeviceInterfaces")
	procSetupDiGetDeviceInterfaceDetailW = modSetupAPI.NewProc("SetupDiGetDeviceInterfaceDetailW")

	// GUID_BLUETOOTH_GATT_SERVICE_DEVICE_INTERFACE {6E3BB679-4372-40C8-9EAA-4509DF260CD8}
	guidBTGATTServiceInterface = winGUID{
		0x6E3BB679, 0x4372, 0x40C8,
		[8]byte{0x9E, 0xAA, 0x45, 0x09, 0xDF, 0x26, 0x0C, 0xD8},
	}
)

const (
	digcfDeviceInterface = 0x00000010

	bthGattFlagConnectionEncrypted   = 0x00000001
	bthGattFlagForceReadFromDevice   = 0x00000004
	hresultMoreData                  = uint32(0x800700EA)
	hresultAttInsufficientAuth       = uint32(0x80650005)
	hresultAttInsufficientEncryption = uint32(0x8065000F)
	gattProbeInterval                = 2500 * time.Millisecond
)

type spDeviceInterfaceData struct {
	CbSize             uint32
	InterfaceClassGUID winGUID
	Flags              uint32
	Reserved           uintptr
}

// BTH_LE_UUID on 64-bit Windows: 1B IsShortUuid + 3B align pad + 16B GUID/ShortUuid union = 20 bytes.
type bthLeUUID struct {
	IsShortUuid uint8
	_           [3]byte
	Value       [16]byte
}

// BTH_LE_GATT_CHARACTERISTIC on 64-bit Windows = 36 bytes.
type bthLeGattCharacteristic struct {
	ServiceHandle             uint16
	_                         [2]byte
	CharacteristicUuid        bthLeUUID
	AttributeHandle           uint16
	CharacteristicValueHandle uint16
	IsBroadcastable           uint8
	IsReadable                uint8
	IsWritable                uint8
	IsWritableWithoutResponse uint8
	IsSignedWritable          uint8
	IsNotifiable              uint8
	IsIndicatable             uint8
	HasExtendedProperties     uint8
}

// BTH_LE_GATT_SERVICE on 64-bit Windows = 24 bytes (retained for layout verification).
type bthLeGattService struct {
	ServiceUuid     bthLeUUID
	AttributeHandle uint16
	_               [2]byte
}

func (u bthLeUUID) shortID() uint16 {
	if u.IsShortUuid != 0 {
		return binary.LittleEndian.Uint16(u.Value[0:2])
	}
	// Check standard Bluetooth SIG Base UUID suffix: 0000xxxx-0000-1000-8000-00805F9B34FB.
	base := [12]byte{0x00, 0x00, 0x00, 0x10, 0x80, 0x00, 0x00, 0x80, 0x5F, 0x9B, 0x34, 0xFB}
	var suffix [12]byte
	copy(suffix[:], u.Value[4:16])
	if suffix == base {
		return uint16(binary.LittleEndian.Uint32(u.Value[0:4]))
	}
	return 0
}

// StartGATTQualityLoop periodically forces a lightweight over-the-air GATT characteristic read
// (preferring Battery Level 0x2A19) for each connected BLE device on Windows to measure
// real RTT (ms) and loss rate (%) without holding handles open between probes.
func StartGATTQualityLoop(ctx context.Context, getTargets func() []string, onSample func(GattQualitySample)) {
	if getTargets == nil || onSample == nil {
		return
	}
	windows := make(map[string]*GattProbeWindow)
	loggedOnce := make(map[string]bool)
	pausedReported := make(map[string]bool)
	timer := time.NewTimer(time.Duration(GetGattProbeConfig().IntervalMS) * time.Millisecond)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			cfg := GetGattProbeConfig()
			targets := getTargets()
			activeSet := make(map[string]bool, len(targets))
			now := time.Now()
			for _, rawMAC := range targets {
				mac := domain.NormalizeMAC(rawMAC)
				if mac == "" {
					continue
				}
				activeSet[mac] = true
				// Never open a GATT service handle while DISCONNECT_AND_BLOCK cooldown is active,
				// so CM_Disable_DevNode and pnputil /remove-device are never vetoed.
				if isWindowsBLEBlocked(mac) {
					continue
				}
				// Skip non-BLE (Classic BT) devices that have no GATT service interfaces.
				if !hasWindowsBLEServiceInterface(mac) {
					continue
				}
				// Respect sleep-saving active window (default: only probe within 180s after last input).
				if !isGattProbeAllowed(mac, cfg, now) {
					if !pausedReported[mac] {
						pausedReported[mac] = true
						delete(windows, mac)
						slog.Info("windows GATT quality probe paused (idle/disabled to preserve device sleep)",
							"mac", mac,
							"enabled", cfg.Enabled,
							"idle_window_s", cfg.IdleWindowS,
						)
						onSample(GattQualitySample{
							DeviceMAC: mac,
							Paused:    true,
							Observed:  now.UTC(),
						})
					}
					continue
				}
				if pausedReported[mac] {
					delete(pausedReported, mac)
					loggedOnce[mac] = false
				}
				// Read DIS Serial Number (0x180A / 0x2A25) at most once per active device so we
				// can promote stable DeviceID to Tier 1 ("serial") without extra battery drain.
				if !isBLESerialTried(mac) {
					sn, snErr := readWindowsDISSerialOnce(mac)
					normSN := domain.NormalizeSerialNumber(sn)
					setCachedBLESerial(mac, normSN)
					if normSN != "" {
						slog.Info("windows GATT DIS serial discovered", "mac", mac, "serial", normSN)
					} else if snErr != nil {
						slog.Debug("windows GATT DIS serial unavailable", "mac", mac, "err", snErr)
					} else {
						slog.Info("windows GATT DIS serial empty or placeholder; using VID:PID model fingerprint", "mac", mac, "raw_serial", sn)
					}
				}
				rttMS, svcUUID, charUUID, err := probeWindowsGATTOnce(mac)
				if ctx.Err() != nil {
					return
				}
				win := windows[mac]
				if win == nil {
					win = NewGattProbeWindow(gattProbeWindowSize)
					windows[mac] = win
				}
				avgRTT, lossPct, count := win.Record(err == nil, rttMS)
				if !loggedOnce[mac] {
					loggedOnce[mac] = true
					if err != nil {
						slog.Warn("windows GATT quality probe failed", "mac", mac, "err", err)
					} else {
						slog.Info("windows GATT quality probe active", "mac", mac, "service", svcUUID, "char", charUUID, "rtt_ms", rttMS)
					}
				}
				onSample(GattQualitySample{
					DeviceMAC:   mac,
					RTTMS:       avgRTT,
					LossPct:     lossPct,
					SampleCount: count,
					LastOK:      err == nil,
					Paused:      false,
					ServiceUUID: svcUUID,
					CharUUID:    charUUID,
					Observed:    time.Now().UTC(),
					Err:         err,
				})
			}
			// Reset sliding windows for devices that disconnected so reconnect starts fresh.
			for mac := range windows {
				if !activeSet[mac] {
					delete(windows, mac)
					delete(loggedOnce, mac)
				}
			}
			for mac := range pausedReported {
				if !activeSet[mac] {
					delete(pausedReported, mac)
				}
			}
			nextInterval := time.Duration(GetGattProbeConfig().IntervalMS) * time.Millisecond
			if nextInterval < 500*time.Millisecond {
				nextInterval = 2500 * time.Millisecond
			}
			timer.Reset(nextInterval)
		}
	}
}

func hasWindowsBLEServiceInterface(normMAC string) bool {
	paths := findBLEGATTServiceInterfaces(normMAC)
	return len(paths) > 0
}

func probeWindowsGATTOnce(normMAC string) (rttMS float64, svcLabel string, charLabel string, err error) {
	paths := findBLEGATTServiceInterfaces(normMAC)
	if len(paths) == 0 {
		return 0, "", "", errors.New("no non-HID BLE GATT service interface found")
	}

	var lastErr error
	for _, ifPath := range paths {
		hSvc, openErr := openGATTInterfaceHandle(ifPath)
		if openErr != nil {
			lastErr = openErr
			continue
		}
		rtt, charID, readErr := readBestReadableCharRTT(hSvc)
		_ = syscall.CloseHandle(hSvc)
		if readErr == nil {
			return rtt, extractServiceUUIDLabel(ifPath), charID, nil
		}
		lastErr = readErr
	}
	if lastErr == nil {
		lastErr = errors.New("no readable GATT characteristic found")
	}
	return 0, "", "", lastErr
}

func findBLEGATTServiceInterfaces(normMAC string) []string {
	compact := strings.ToUpper(strings.ReplaceAll(normMAC, ":", ""))
	hInfo, _, _ := procSetupDiGetClassDevsW.Call(
		uintptr(unsafe.Pointer(&guidBTGATTServiceInterface)),
		0,
		0,
		digcfPresent|digcfDeviceInterface,
	)
	if hInfo == invalidHandleValue || hInfo == 0 {
		return nil
	}
	defer procSetupDiDestroyDevInfoLst.Call(hInfo)

	type candidate struct {
		path string
		prio int
	}
	var cands []candidate
	for idx := uintptr(0); ; idx++ {
		var ifData spDeviceInterfaceData
		ifData.CbSize = uint32(unsafe.Sizeof(ifData))
		ok, _, _ := procSetupDiEnumDeviceInterfaces.Call(
			hInfo,
			0,
			uintptr(unsafe.Pointer(&guidBTGATTServiceInterface)),
			idx,
			uintptr(unsafe.Pointer(&ifData)),
		)
		if ok == 0 {
			break
		}
		path := getDeviceInterfaceDetailPath(hInfo, &ifData)
		if path == "" {
			continue
		}
		upper := strings.ToUpper(path)
		if !strings.Contains(upper, "_"+compact) && !strings.Contains(upper, "#"+compact) {
			continue
		}
		prio := gattServicePriority(upper)
		if prio == 0 {
			continue // skip HID-over-GATT
		}
		cands = append(cands, candidate{path: path, prio: prio})
	}
	// Simple insertion sort descending by priority (small slice, typically 3-6 entries).
	for i := 1; i < len(cands); i++ {
		for j := i; j > 0 && cands[j].prio > cands[j-1].prio; j-- {
			cands[j], cands[j-1] = cands[j-1], cands[j]
		}
	}
	out := make([]string, len(cands))
	for i, c := range cands {
		out[i] = c.path
	}
	return out
}

func getDeviceInterfaceDetailPath(hInfo uintptr, ifData *spDeviceInterfaceData) string {
	var reqBytes uint32
	procSetupDiGetDeviceInterfaceDetailW.Call(
		hInfo,
		uintptr(unsafe.Pointer(ifData)),
		0,
		0,
		uintptr(unsafe.Pointer(&reqBytes)),
		0,
	)
	if reqBytes < 8 || reqBytes > 4096 {
		return ""
	}
	buf := make([]byte, reqBytes)
	// On 64-bit Windows, sizeof(SP_DEVICE_INTERFACE_DETAIL_DATA_W) == 8 (4B DWORD cbSize + 2B WCHAR + 2B pad).
	binary.LittleEndian.PutUint32(buf[0:4], 8)
	ok, _, _ := procSetupDiGetDeviceInterfaceDetailW.Call(
		hInfo,
		uintptr(unsafe.Pointer(ifData)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(reqBytes),
		uintptr(unsafe.Pointer(&reqBytes)),
		0,
	)
	if ok == 0 {
		return ""
	}
	u16Len := (len(buf) - 4) / 2
	u16 := make([]uint16, u16Len)
	for i := 0; i < u16Len; i++ {
		u16[i] = binary.LittleEndian.Uint16(buf[4+i*2 : 6+i*2])
	}
	return syscall.UTF16ToString(u16)
}

func openGATTInterfaceHandle(path string) (syscall.Handle, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return syscall.InvalidHandle, err
	}
	h, err := syscall.CreateFile(
		p,
		syscall.GENERIC_READ,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE,
		nil,
		syscall.OPEN_EXISTING,
		syscall.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		return syscall.InvalidHandle, err
	}
	return h, nil
}

func readBestReadableCharRTT(hSvc syscall.Handle) (float64, string, error) {
	var count uint16
	r1, _, _ := procBluetoothGATTGetCharacteristics.Call(
		uintptr(hSvc),
		0,
		0,
		0,
		uintptr(unsafe.Pointer(&count)),
		0,
	)
	hr := uint32(r1)
	if (hr != 0 && hr != hresultMoreData) || count == 0 {
		return 0, "", fmt.Errorf("BluetoothGATTGetCharacteristics size query failed: hr=0x%08x count=%d", hr, count)
	}
	chars := make([]bthLeGattCharacteristic, count)
	var actual uint16
	r1, _, _ = procBluetoothGATTGetCharacteristics.Call(
		uintptr(hSvc),
		0,
		uintptr(count),
		uintptr(unsafe.Pointer(&chars[0])),
		uintptr(unsafe.Pointer(&actual)),
		0,
	)
	if uint32(r1) != 0 || actual == 0 {
		return 0, "", fmt.Errorf("BluetoothGATTGetCharacteristics failed: hr=0x%08x", uint32(r1))
	}

	bestIdx := -1
	bestPrio := -1
	for i := 0; i < int(actual); i++ {
		if chars[i].IsReadable == 0 {
			continue
		}
		p := gattCharPriority(chars[i].CharacteristicUuid.shortID())
		if p > bestPrio {
			bestPrio = p
			bestIdx = i
		}
	}
	if bestIdx < 0 {
		return 0, "", errors.New("service exposes no readable characteristics")
	}
	target := chars[bestIdx]
	buf := make([]byte, 128)
	var reqSize uint16
	flags := uintptr(bthGattFlagForceReadFromDevice)

	t0 := time.Now()
	r1, _, _ = procBluetoothGATTGetCharValue.Call(
		uintptr(hSvc),
		uintptr(unsafe.Pointer(&target)),
		uintptr(len(buf)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&reqSize)),
		flags,
	)
	hr = uint32(r1)
	if hr == hresultAttInsufficientAuth || hr == hresultAttInsufficientEncryption {
		flags = uintptr(bthGattFlagForceReadFromDevice | bthGattFlagConnectionEncrypted)
		t0 = time.Now()
		r1, _, _ = procBluetoothGATTGetCharValue.Call(
			uintptr(hSvc),
			uintptr(unsafe.Pointer(&target)),
			uintptr(len(buf)),
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(unsafe.Pointer(&reqSize)),
			flags,
		)
		hr = uint32(r1)
	}
	if hr == hresultMoreData && reqSize > 0 && reqSize <= 4096 {
		buf = make([]byte, reqSize)
		t0 = time.Now()
		r1, _, _ = procBluetoothGATTGetCharValue.Call(
			uintptr(hSvc),
			uintptr(unsafe.Pointer(&target)),
			uintptr(len(buf)),
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(unsafe.Pointer(&reqSize)),
			flags,
		)
		hr = uint32(r1)
	}
	elapsedMS := float64(time.Since(t0).Microseconds()) / 1000.0
	if hr != 0 {
		return elapsedMS, fmt.Sprintf("0x%04X", target.CharacteristicUuid.shortID()), fmt.Errorf("GATT read failed: hr=0x%08x", hr)
	}
	return elapsedMS, fmt.Sprintf("0x%04X", target.CharacteristicUuid.shortID()), nil
}

func readWindowsDISSerialOnce(normMAC string) (string, error) {
	paths := findBLEGATTServiceInterfaces(normMAC)
	var disPath string
	for _, p := range paths {
		if strings.Contains(strings.ToUpper(p), "{0000180A-0000-1000-8000-00805F9B34FB}") {
			disPath = p
			break
		}
	}
	if disPath == "" {
		return "", errors.New("no DIS (0x180A) service interface")
	}
	hSvc, err := openGATTInterfaceHandle(disPath)
	if err != nil {
		return "", err
	}
	defer syscall.CloseHandle(hSvc)

	var count uint16
	r1, _, _ := procBluetoothGATTGetCharacteristics.Call(uintptr(hSvc), 0, 0, 0, uintptr(unsafe.Pointer(&count)), 0)
	if (uint32(r1) != 0 && uint32(r1) != hresultMoreData) || count == 0 {
		return "", fmt.Errorf("DIS get characteristics size failed: hr=0x%08x", uint32(r1))
	}
	chars := make([]bthLeGattCharacteristic, count)
	var actual uint16
	r1, _, _ = procBluetoothGATTGetCharacteristics.Call(uintptr(hSvc), 0, uintptr(count), uintptr(unsafe.Pointer(&chars[0])), uintptr(unsafe.Pointer(&actual)), 0)
	if uint32(r1) != 0 || actual == 0 {
		return "", fmt.Errorf("DIS get characteristics failed: hr=0x%08x", uint32(r1))
	}
	for i := 0; i < int(actual); i++ {
		if chars[i].IsReadable == 0 || chars[i].CharacteristicUuid.shortID() != 0x2A25 {
			continue
		}
		target := chars[i]
		buf := make([]byte, 128)
		var reqSize uint16
		r1, _, _ = procBluetoothGATTGetCharValue.Call(
			uintptr(hSvc),
			uintptr(unsafe.Pointer(&target)),
			uintptr(len(buf)),
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(unsafe.Pointer(&reqSize)),
			uintptr(bthGattFlagForceReadFromDevice),
		)
		if uint32(r1) != 0 {
			return "", fmt.Errorf("read 0x2A25 failed: hr=0x%08x", uint32(r1))
		}
		if len(buf) < 4 {
			return "", nil
		}
		sz := int(binary.LittleEndian.Uint32(buf[0:4]))
		if sz <= 0 {
			return "", nil
		}
		if 4+sz > len(buf) {
			sz = len(buf) - 4
		}
		return strings.TrimRight(string(buf[4:4+sz]), "\x00 \t\r\n"), nil
	}
	return "", errors.New("DIS does not expose readable 0x2A25 Serial Number")
}

func extractServiceUUIDLabel(path string) string {
	upper := strings.ToUpper(path)
	start := strings.Index(upper, "{")
	end := strings.Index(upper, "}")
	if start >= 0 && end > start {
		inner := upper[start+1 : end]
		if len(inner) >= 8 {
			return "0x" + inner[4:8]
		}
		return inner
	}
	return "gatt"
}
