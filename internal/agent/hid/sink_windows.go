//go:build windows

package hid

import (
	"fmt"
	"unsafe"

	"antport/internal/agent/hid/keymap"
	"antport/internal/hub/domain"
	"antport/pkg/protocol"
)

var procSendInput = winUser32.NewProc("SendInput")

const (
	inputMouse    = 0
	inputKeyboard = 1

	keyEventKeyUp       = 0x0002
	mouseEventMove      = 0x0001
	mouseEventLeftDown  = 0x0002
	mouseEventLeftUp    = 0x0004
	mouseEventRightDown = 0x0008
	mouseEventRightUp   = 0x0010
	mouseEventMidDown   = 0x0020
	mouseEventMidUp     = 0x0040
	mouseEventXDown     = 0x0080
	mouseEventXUp       = 0x0100
	mouseEventWheel     = 0x0800
	mouseEventHWheel    = 0x1000
	wheelDelta          = 120
)

// On 64-bit Windows sizeof(INPUT) == 40 bytes (4-byte Type + 4-byte padding + 32-byte union).
type winInput struct {
	Type uint32
	_    uint32
	Data [32]byte
}

type winKeyboardInput struct {
	VK        uint16
	Scan      uint16
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

type winMouseInput struct {
	DX        int32
	DY        int32
	MouseData uint32
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

type winSendInputSink struct {
	mapper *keymap.TableMapper
	desc   DeviceDescriptor
}

// NewPlatformSink creates the Pure Go Windows SendInput HIDSink.
func NewPlatformSink() (Sink, error) {
	return &winSendInputSink{
		mapper: keymap.NewWindowsVKMapper(),
		desc: DeviceDescriptor{
			LocalID:   "vhid0",
			DeviceID:  "windows-sendinput-vhid0",
			Name:      "Windows Virtual Keyboard & Mouse (SendInput)",
			Transport: "WIN_SENDINPUT",
		},
	}, nil
}

func (s *winSendInputSink) Descriptor() DeviceDescriptor { return s.desc }

func (s *winSendInputSink) Inject(ev protocol.HIDEvent) error {
	var in winInput
	switch ev.Kind {
	case protocol.HIDKindKey:
		vk, ok := s.mapper.FromCanonical(ev.UsagePage, ev.UsageID, domain.ModifierRaw)
		if !ok {
			return nil
		}
		var flags uint32
		if ev.ValueX == 0 {
			flags |= keyEventKeyUp
		}
		in.Type = inputKeyboard
		kb := (*winKeyboardInput)(unsafe.Pointer(&in.Data[0]))
		kb.VK = uint16(vk)
		kb.Flags = flags
	case protocol.HIDKindMouseRel:
		in.Type = inputMouse
		ms := (*winMouseInput)(unsafe.Pointer(&in.Data[0]))
		ms.DX = ev.ValueX
		ms.DY = ev.ValueY
		ms.Flags = mouseEventMove
	case protocol.HIDKindMouseButton:
		in.Type = inputMouse
		ms := (*winMouseInput)(unsafe.Pointer(&in.Data[0]))
		down := ev.ValueX > 0
		switch ev.UsageID {
		case protocol.UsageMouseLeft:
			if down {
				ms.Flags = mouseEventLeftDown
			} else {
				ms.Flags = mouseEventLeftUp
			}
		case protocol.UsageMouseRight:
			if down {
				ms.Flags = mouseEventRightDown
			} else {
				ms.Flags = mouseEventRightUp
			}
		case protocol.UsageMouseMiddle:
			if down {
				ms.Flags = mouseEventMidDown
			} else {
				ms.Flags = mouseEventMidUp
			}
		case protocol.UsageMouseBack:
			ms.MouseData = 1
			if down {
				ms.Flags = mouseEventXDown
			} else {
				ms.Flags = mouseEventXUp
			}
		case protocol.UsageMouseForward:
			ms.MouseData = 2
			if down {
				ms.Flags = mouseEventXDown
			} else {
				ms.Flags = mouseEventXUp
			}
		default:
			return nil
		}
	case protocol.HIDKindWheelV:
		in.Type = inputMouse
		ms := (*winMouseInput)(unsafe.Pointer(&in.Data[0]))
		ms.MouseData = uint32(ev.ValueX * wheelDelta)
		ms.Flags = mouseEventWheel
	case protocol.HIDKindWheelH:
		in.Type = inputMouse
		ms := (*winMouseInput)(unsafe.Pointer(&in.Data[0]))
		ms.MouseData = uint32(ev.ValueX * wheelDelta)
		ms.Flags = mouseEventHWheel
	default:
		return nil
	}

	r, _, err := procSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
	if r == 0 {
		return fmt.Errorf("hid(windows): SendInput failed: %w", err)
	}
	return nil
}

func (s *winSendInputSink) ReleaseAll() error { return nil }
func (s *winSendInputSink) Close() error      { return nil }
