//go:build windows

package hid

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"

	"antport/internal/agent/hid/keymap"
	"antport/pkg/protocol"
)

var (
	winUser32            = syscall.NewLazyDLL("user32.dll")
	winKernel32          = syscall.NewLazyDLL("kernel32.dll")
	procSetWindowsHookEx = winUser32.NewProc("SetWindowsHookExW")
	procUnhookWindowsEx  = winUser32.NewProc("UnhookWindowsHookEx")
	procCallNextHookEx   = winUser32.NewProc("CallNextHookEx")
	procGetMessageW      = winUser32.NewProc("GetMessageW")
	procPostThreadMsgW   = winUser32.NewProc("PostThreadMessageW")
	procGetCurrentTID    = winKernel32.NewProc("GetCurrentThreadId")
)

const (
	whKeyboardLL = 13
	whMouseLL    = 14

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
)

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
	VKCode      uint32
	ScanCode    uint32
	Flags       uint32
	Time        uint32
	ExtraInfo   uintptr
}

type msLLHookStruct struct {
	Pt        winPoint
	MouseData uint32
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

var (
	activeWinSourceMu sync.RWMutex
	activeWinSource   *winHookSource
)

type winHookSource struct {
	grabbed  atomic.Bool
	mapper   *keymap.TableMapper
	desc     DeviceDescriptor
	out      chan<- protocol.HIDEvent
	threadID atomic.Uint32
	hasLast  atomic.Bool
	lastX    atomic.Int32
	lastY    atomic.Int32
}

// NewPlatformSource creates the Pure Go Windows WH_KEYBOARD_LL + WH_MOUSE_LL HIDSource.
func NewPlatformSource() (Source, error) {
	return &winHookSource{
		mapper: keymap.NewWindowsVKMapper(),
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
	s.hasLast.Store(false)
	s.grabbed.Store(exclusive)
	return nil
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
	if code < 0 || src == nil || !src.grabbed.Load() {
		r, _, _ := procCallNextHookEx.Call(0, uintptr(code), wParam, lParam)
		return r
	}
	//nolint:govet // lParam is a valid OS pointer supplied directly by WH_KEYBOARD_LL for the callback duration.
	kb := *(*kbdLLHookStruct)(unsafe.Pointer(lParam)) // #nosec G103
	// Ignore synthetic events injected by AntPort's own SendInput sink.
	if kb.Flags&llkhfInjected != 0 {
		r, _, _ := procCallNextHookEx.Call(0, uintptr(code), wParam, lParam)
		return r
	}
	val := int32(0)
	if wParam == wmKeyDown || wParam == wmSysKeyDown {
		val = 1
	} else if wParam != wmKeyUp && wParam != wmSysKeyUp {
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
	return 1 // Suppress local OS processing while grabbing.
}

func winMouseProc(code int, wParam uintptr, lParam uintptr) uintptr {
	activeWinSourceMu.RLock()
	src := activeWinSource
	activeWinSourceMu.RUnlock()
	if code < 0 || src == nil || !src.grabbed.Load() {
		r, _, _ := procCallNextHookEx.Call(0, uintptr(code), wParam, lParam)
		return r
	}
	//nolint:govet // lParam is a valid OS pointer supplied directly by WH_MOUSE_LL for the callback duration.
	ms := *(*msLLHookStruct)(unsafe.Pointer(lParam)) // #nosec G103
	if ms.Flags&llmhfInjected != 0 {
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
			return 1
		}
		dx := ms.Pt.X - src.lastX.Load()
		dy := ms.Pt.Y - src.lastY.Load()
		if dx == 0 && dy == 0 {
			return 1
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
	return 1 // Suppress local mouse movement/clicks while grabbing.
}
