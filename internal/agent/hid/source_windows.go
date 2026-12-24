//go:build windows

package hid

import (
	"context"
	"log/slog"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"

	"antport/internal/agent/hid/keymap"
	"antport/pkg/protocol"
)

var (
	winUser32                = syscall.NewLazyDLL("user32.dll")
	winKernel32              = syscall.NewLazyDLL("kernel32.dll")
	procSetWindowsHookEx     = winUser32.NewProc("SetWindowsHookExW")
	procUnhookWindowsEx      = winUser32.NewProc("UnhookWindowsHookEx")
	procCallNextHookEx       = winUser32.NewProc("CallNextHookEx")
	procGetMessageW          = winUser32.NewProc("GetMessageW")
	procTranslateMessage     = winUser32.NewProc("TranslateMessage")
	procDispatchMessageW     = winUser32.NewProc("DispatchMessageW")
	procPostThreadMsgW       = winUser32.NewProc("PostThreadMessageW")
	procCreateWindowExW      = winUser32.NewProc("CreateWindowExW")
	procDestroyWindow        = winUser32.NewProc("DestroyWindow")
	procRegisterRawInputDevs = winUser32.NewProc("RegisterRawInputDevices")
	procGetRawInputData      = winUser32.NewProc("GetRawInputData")
	procGetRawInputDevInfoW  = winUser32.NewProc("GetRawInputDeviceInfoW")
	procGetCurrentTID        = winKernel32.NewProc("GetCurrentThreadId")
)

const (
	whKeyboardLL = 13
	whMouseLL    = 14

	wmInput      = 0x00FF
	wmKeyDown    = 0x0100
	wmKeyUp      = 0x0101
	wmSysKeyDown = 0x0104
	wmSysKeyUp   = 0x0105

	wmMouseMove   = 0x0200
	wmLButtonDown = 0x0201
	wmLButtonUp   = 0x0202
	wmRButtonDown = 0x0204
	wmRButtonUp   = 0x0205
	wmMButtonDown = 0x0207
	wmMButtonUp   = 0x0208
	wmMouseWheel  = 0x020A
	wmXButtonDown = 0x020B
	wmXButtonUp   = 0x020C
	wmMouseHWheel = 0x020E
	wmQuit        = 0x0012

	llkhfInjected = 0x10
	llmhfInjected = 0x01

	ridHeader      = 0x10000005
	ridiDeviceName = 0x20000007
	ridevInputSink = 0x00000100
	rimTypeMouse   = 0
	rimTypeKbd     = 1

	// HWND_MESSAGE = (HWND)-3
	hwndMessage = ^uintptr(2)
)

var reRawInputMAC = regexp.MustCompile(`(?i)(?:DEV_|_)([0-9A-F]{12})(?:&|#|\\|$)`)

type winPoint struct {
	X int32
	Y int32
}

type winMsg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      winPoint
}

type kbdLLHookStruct struct {
	VKCode    uint32
	ScanCode  uint32
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

type msLLHookStruct struct {
	Pt        winPoint
	MouseData uint32
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

// RAWINPUTDEVICE (16 bytes on amd64).
type rawInputDevice struct {
	UsagePage uint16
	Usage     uint16
	Flags     uint32
	Target    uintptr
}

// RAWINPUTHEADER (24 bytes on amd64).
type rawInputHeader struct {
	Type   uint32
	Size   uint32
	Device uintptr
	WParam uintptr
}

type winRouteRule struct {
	mac           string // Uppercase 12-hex Bluetooth MAC without colons (empty = global all devices)
	suppressLocal bool
}

var (
	activeWinSourceMu sync.RWMutex
	activeWinSource   *winHookSource
)

type winHookSource struct {
	rulesMu     sync.RWMutex
	rules       []winRouteRule
	pressedKeys [256]bool

	rawMu        sync.RWMutex
	devMACCache  map[uintptr]string
	lastKbdMAC   string
	lastMouseMAC string

	mapper   *keymap.TableMapper
	desc     DeviceDescriptor
	out      chan<- protocol.HIDEvent
	threadID atomic.Uint32
	hasLast  atomic.Bool
	lastX    atomic.Int32
	lastY    atomic.Int32
}

// NewPlatformSource creates the Pure Go Windows LLHook + RawInput per-device HIDSource.
func NewPlatformSource() (Source, error) {
	return &winHookSource{
		devMACCache: make(map[uintptr]string),
		mapper:      keymap.NewWindowsVKMapper(),
		desc: DeviceDescriptor{
			LocalID:   "hid0",
			DeviceID:  "windows-llhook-hid0",
			Name:      "Windows Keyboard & Mouse (LLHook)",
			Transport: "WIN_RAWINPUT",
		},
	}, nil
}

func (s *winHookSource) Descriptor() DeviceDescriptor { return s.desc }

func (s *winHookSource) Grab(exclusive bool) error {
	return s.SetCaptureMode(exclusive, exclusive)
}

func (s *winHookSource) SetCaptureMode(active bool, suppressLocal bool) error {
	if !active {
		return s.SetCaptureTargets(nil)
	}
	return s.SetCaptureTargets([]CaptureTarget{{
		DeviceID:      "",
		SuppressLocal: suppressLocal,
	}})
}

// SetCaptureTargets configures per-device filtering rules on Windows using Bluetooth MACs
// resolved from RawInput device paths so unrelated devices (e.g. MX Master 3 when exclusively
// sharing V99 5.0) are left completely untouched.
func (s *winHookSource) SetCaptureTargets(targets []CaptureTarget) error {
	s.hasLast.Store(false)
	rules := make([]winRouteRule, 0, len(targets))
	for _, t := range targets {
		rules = append(rules, winRouteRule{
			mac:           normalizeMAC(t.DeviceID),
			suppressLocal: t.SuppressLocal,
		})
	}
	s.rulesMu.Lock()
	s.rules = rules
	if len(rules) == 0 {
		s.pressedKeys = [256]bool{}
	}
	s.rulesMu.Unlock()
	return nil
}

func (s *winHookSource) matchDevice(isMouse bool, observedMAC string) (capture bool, suppress bool) {
	s.rulesMu.RLock()
	rules := s.rules
	s.rulesMu.RUnlock()
	if len(rules) == 0 {
		return false, false
	}
	for _, r := range rules {
		if r.mac == "" {
			capture = true
			if r.suppressLocal {
				suppress = true
			}
			continue
		}
		if observedMAC != "" {
			if observedMAC == r.mac {
				capture = true
				if r.suppressLocal {
					suppress = true
				}
			}
			continue
		}
		// Observed MAC unknown (e.g. very first keystroke before RawInput arrives):
		// NEVER swallow mouse events for an unrelated/unknown device so MX Master 3 stays free.
		if !isMouse {
			capture = true
			if r.suppressLocal {
				suppress = true
			}
		}
	}
	return capture, suppress
}

func (s *winHookSource) recordRawInput(lParam uintptr) {
	var hdr rawInputHeader
	hdrSize := uint32(unsafe.Sizeof(hdr))
	size := hdrSize
	r, _, _ := procGetRawInputData.Call(
		lParam,
		ridHeader,
		uintptr(unsafe.Pointer(&hdr)),
		uintptr(unsafe.Pointer(&size)),
		uintptr(hdrSize),
	)
	if int32(r) <= 0 || hdr.Device == 0 {
		return
	}
	mac := s.resolveDeviceMAC(hdr.Device)
	if mac == "" {
		return
	}
	notifyRawInputActivity(mac)
	s.rawMu.Lock()
	if hdr.Type == rimTypeKbd {
		if s.lastKbdMAC != mac {
			slog.Info("rawinput keyboard device active", "bt_mac", mac)
		}
		s.lastKbdMAC = mac
	} else if hdr.Type == rimTypeMouse {
		if s.lastMouseMAC != mac {
			slog.Info("rawinput mouse device active", "bt_mac", mac)
		}
		s.lastMouseMAC = mac
	}
	s.rawMu.Unlock()
}

func (s *winHookSource) resolveDeviceMAC(hDevice uintptr) string {
	s.rawMu.RLock()
	cached, ok := s.devMACCache[hDevice]
	s.rawMu.RUnlock()
	if ok {
		return cached
	}

	var nameLen uint32
	procGetRawInputDevInfoW.Call(hDevice, ridiDeviceName, 0, uintptr(unsafe.Pointer(&nameLen)))
	if nameLen == 0 {
		return ""
	}
	buf := make([]uint16, nameLen+1)
	r, _, _ := procGetRawInputDevInfoW.Call(hDevice, ridiDeviceName, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&nameLen)))
	if int32(r) <= 0 {
		return ""
	}
	devPath := syscall.UTF16ToString(buf)
	mac := extractMACFromPath(devPath)
	s.rawMu.Lock()
	s.devMACCache[hDevice] = mac
	s.rawMu.Unlock()
	return mac
}

func (s *winHookSource) Events(ctx context.Context, out chan<- protocol.HIDEvent) error {
	s.out = out
	activeWinSourceMu.Lock()
	activeWinSource = s
	activeWinSourceMu.Unlock()

	errCh := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		tid, _, _ := procGetCurrentTID.Call()
		s.threadID.Store(uint32(tid))

		// Create a hidden message-only window to receive RawInput WM_INPUT device identifiers.
		clsName, _ := syscall.UTF16PtrFromString("STATIC")
		empty, _ := syscall.UTF16PtrFromString("")
		hwnd, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(clsName)), uintptr(unsafe.Pointer(empty)), 0, 0, 0, 0, 0, hwndMessage, 0, 0, 0)
		if hwnd != 0 {
			defer procDestroyWindow.Call(hwnd)
			devs := [2]rawInputDevice{
				{UsagePage: 0x01, Usage: 0x06, Flags: ridevInputSink, Target: hwnd}, // Keyboard
				{UsagePage: 0x01, Usage: 0x02, Flags: ridevInputSink, Target: hwnd}, // Mouse
			}
			_, _, _ = procRegisterRawInputDevs.Call(uintptr(unsafe.Pointer(&devs[0])), 2, unsafe.Sizeof(devs[0]))
		}

		kbdCB := syscall.NewCallback(winKeyboardProc)
		msCB := syscall.NewCallback(winMouseProc)

		hKbd, _, err := procSetWindowsHookEx.Call(whKeyboardLL, kbdCB, 0, 0)
		if hKbd == 0 {
			errCh <- err
			return
		}
		defer procUnhookWindowsEx.Call(hKbd)

		hMs, _, err := procSetWindowsHookEx.Call(whMouseLL, msCB, 0, 0)
		if hMs == 0 {
			errCh <- err
			return
		}
		defer procUnhookWindowsEx.Call(hMs)

		var msg winMsg
		for {
			ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
			if int32(ret) <= 0 {
				break
			}
			if msg.Message == wmInput {
				s.recordRawInput(msg.LParam)
				continue
			}
			_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
			_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
		}
		errCh <- nil
	}()

	select {
	case <-ctx.Done():
		if tid := s.threadID.Load(); tid != 0 {
			_, _, _ = procPostThreadMsgW.Call(uintptr(tid), wmQuit, 0, 0)
		}
		<-errCh
		return ctx.Err()
	case err := <-errCh:
		return err
	}
}

func (s *winHookSource) Close() error {
	if tid := s.threadID.Load(); tid != 0 {
		_, _, _ = procPostThreadMsgW.Call(uintptr(tid), wmQuit, 0, 0)
	}
	activeWinSourceMu.Lock()
	if activeWinSource == s {
		activeWinSource = nil
	}
	activeWinSourceMu.Unlock()
	return nil
}

func winKeyboardProc(code int, wParam uintptr, lParam uintptr) uintptr {
	activeWinSourceMu.RLock()
	src := activeWinSource
	activeWinSourceMu.RUnlock()
	if code < 0 || src == nil {
		r, _, _ := procCallNextHookEx.Call(0, uintptr(code), wParam, lParam)
		return r
	}
	//nolint:govet // lParam is a valid OS pointer supplied directly by WH_KEYBOARD_LL for the callback duration.
	kb := *(*kbdLLHookStruct)(unsafe.Pointer(lParam)) // #nosec G103
	if kb.Flags&llkhfInjected != 0 {
		r, _, _ := procCallNextHookEx.Call(0, uintptr(code), wParam, lParam)
		return r
	}

	src.rawMu.RLock()
	obsMAC := src.lastKbdMAC
	src.rawMu.RUnlock()
	capture, suppress := src.matchDevice(false, obsMAC)
	if !capture {
		r, _, _ := procCallNextHookEx.Call(0, uintptr(code), wParam, lParam)
		return r
	}

	var val int32
	switch wParam {
	case wmKeyDown, wmSysKeyDown:
		val = 1
		if kb.VKCode < 256 {
			src.rulesMu.Lock()
			if src.pressedKeys[kb.VKCode] {
				val = 2 // Auto-repeat
			} else {
				src.pressedKeys[kb.VKCode] = true
			}
			src.rulesMu.Unlock()
		}
	case wmKeyUp, wmSysKeyUp:
		val = 0
		if kb.VKCode < 256 {
			src.rulesMu.Lock()
			src.pressedKeys[kb.VKCode] = false
			src.rulesMu.Unlock()
		}
	default:
		r, _, _ := procCallNextHookEx.Call(0, uintptr(code), wParam, lParam)
		return r
	}

	if page, usage, ok := src.mapper.ToCanonical(kb.VKCode); ok && src.out != nil {
		select {
		case src.out <- protocol.HIDEvent{
			Kind:      protocol.HIDKindKey,
			UsagePage: page,
			UsageID:   usage,
			ValueX:    val,
		}:
		default:
		}
	}
	if suppress {
		return 1 // EXCLUSIVE: suppress local OS processing for this device.
	}
	r, _, _ := procCallNextHookEx.Call(0, uintptr(code), wParam, lParam)
	return r
}

func winMouseProc(code int, wParam uintptr, lParam uintptr) uintptr {
	activeWinSourceMu.RLock()
	src := activeWinSource
	activeWinSourceMu.RUnlock()
	if code < 0 || src == nil {
		r, _, _ := procCallNextHookEx.Call(0, uintptr(code), wParam, lParam)
		return r
	}
	//nolint:govet // lParam is a valid OS pointer supplied directly by WH_MOUSE_LL for the callback duration.
	ms := *(*msLLHookStruct)(unsafe.Pointer(lParam)) // #nosec G103
	if ms.Flags&llmhfInjected != 0 {
		r, _, _ := procCallNextHookEx.Call(0, uintptr(code), wParam, lParam)
		return r
	}

	src.rawMu.RLock()
	obsMAC := src.lastMouseMAC
	src.rawMu.RUnlock()
	capture, suppress := src.matchDevice(true, obsMAC)
	if !capture {
		src.lastX.Store(ms.Pt.X)
		src.lastY.Store(ms.Pt.Y)
		src.hasLast.Store(true)
		r, _, _ := procCallNextHookEx.Call(0, uintptr(code), wParam, lParam)
		return r
	}

	var ev protocol.HIDEvent
	emit := true
	switch wParam {
	case wmMouseMove:
		if !src.hasLast.Swap(true) {
			src.lastX.Store(ms.Pt.X)
			src.lastY.Store(ms.Pt.Y)
			if suppress {
				return 1
			}
			r, _, _ := procCallNextHookEx.Call(0, uintptr(code), wParam, lParam)
			return r
		}
		dx := ms.Pt.X - src.lastX.Load()
		dy := ms.Pt.Y - src.lastY.Load()
		if dx == 0 && dy == 0 {
			if suppress {
				return 1
			}
			r, _, _ := procCallNextHookEx.Call(0, uintptr(code), wParam, lParam)
			return r
		}
		ev = protocol.HIDEvent{Kind: protocol.HIDKindMouseRel, UsagePage: protocol.UsagePageButton, ValueX: dx, ValueY: dy}
	case wmLButtonDown:
		ev = protocol.HIDEvent{Kind: protocol.HIDKindMouseButton, UsagePage: protocol.UsagePageButton, UsageID: protocol.UsageMouseLeft, ValueX: 1}
	case wmLButtonUp:
		ev = protocol.HIDEvent{Kind: protocol.HIDKindMouseButton, UsagePage: protocol.UsagePageButton, UsageID: protocol.UsageMouseLeft, ValueX: 0}
	case wmRButtonDown:
		ev = protocol.HIDEvent{Kind: protocol.HIDKindMouseButton, UsagePage: protocol.UsagePageButton, UsageID: protocol.UsageMouseRight, ValueX: 1}
	case wmRButtonUp:
		ev = protocol.HIDEvent{Kind: protocol.HIDKindMouseButton, UsagePage: protocol.UsagePageButton, UsageID: protocol.UsageMouseRight, ValueX: 0}
	case wmMButtonDown:
		ev = protocol.HIDEvent{Kind: protocol.HIDKindMouseButton, UsagePage: protocol.UsagePageButton, UsageID: protocol.UsageMouseMiddle, ValueX: 1}
	case wmMButtonUp:
		ev = protocol.HIDEvent{Kind: protocol.HIDKindMouseButton, UsagePage: protocol.UsagePageButton, UsageID: protocol.UsageMouseMiddle, ValueX: 0}
	case wmXButtonDown, wmXButtonUp:
		xBtn := (ms.MouseData >> 16) & 0xFFFF
		usage := protocol.UsageMouseBack
		if xBtn == 2 {
			usage = protocol.UsageMouseForward
		}
		val := int32(0)
		if wParam == wmXButtonDown {
			val = 1
		}
		ev = protocol.HIDEvent{Kind: protocol.HIDKindMouseButton, UsagePage: protocol.UsagePageButton, UsageID: usage, ValueX: val}
	case wmMouseWheel:
		delta := int16((ms.MouseData >> 16) & 0xFFFF)
		ev = protocol.HIDEvent{Kind: protocol.HIDKindWheelV, UsagePage: protocol.UsagePageButton, ValueX: int32(delta) / 120}
	case wmMouseHWheel:
		delta := int16((ms.MouseData >> 16) & 0xFFFF)
		ev = protocol.HIDEvent{Kind: protocol.HIDKindWheelH, UsagePage: protocol.UsagePageButton, ValueX: int32(delta) / 120}
	default:
		emit = false
	}

	if emit && src.out != nil {
		select {
		case src.out <- ev:
		default:
		}
	}
	if suppress {
		return 1
	}
	if wParam == wmMouseMove {
		src.lastX.Store(ms.Pt.X)
		src.lastY.Store(ms.Pt.Y)
	}
	r, _, _ := procCallNextHookEx.Call(0, uintptr(code), wParam, lParam)
	return r
}

func normalizeMAC(devID string) string {
	cleaned := strings.ToUpper(strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(devID), ":", ""), "-", ""))
	// Only treat exact 12-hex Bluetooth MACs as hardware MAC filters;
	// generic fallback device IDs like "node-windows-llhook-hid0" return "".
	if len(cleaned) != 12 {
		return ""
	}
	for i := 0; i < len(cleaned); i++ {
		c := cleaned[i]
		if !((c >= '0' && c <= '9') || (c >= 'A' && c <= 'F')) {
			return ""
		}
	}
	return cleaned
}

func extractMACFromPath(devPath string) string {
	if m := reRawInputMAC.FindStringSubmatch(devPath); len(m) == 2 {
		return strings.ToUpper(m[1])
	}
	return ""
}
