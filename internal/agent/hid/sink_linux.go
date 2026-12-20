//go:build linux

package hid

import (
	"fmt"
	"os"
	"sync"
	"syscall"
	"unsafe"

	"antport/internal/agent/hid/keymap"
	"antport/internal/hub/domain"
	"antport/pkg/protocol"
)

const (
	uiSetEvBit    = 0x40045564
	uiSetKeyBit   = 0x40045565
	uiSetRelBit   = 0x40045566
	uiDevCreate   = 0x5501
	uiDevDestroy  = 0x5502
	uiDevSetup    = 0x405c5503
	busUSB        = 0x03
	uinputMaxName = 80
)

type uinputID struct {
	BusType uint16
	Vendor  uint16
	Product uint16
	Version uint16
}

type uinputSetup struct {
	ID            uinputID
	Name          [uinputMaxName]byte
	FFEffectsMax  uint32
}

type linuxUinputSink struct {
	mu     sync.Mutex
	file   *os.File
	mapper *keymap.TableMapper
	desc   DeviceDescriptor
}

// NewPlatformSink creates the Pure Go Linux /dev/uinput composite keyboard+mouse HIDSink.
func NewPlatformSink() (Sink, error) {
	f, err := os.OpenFile("/dev/uinput", os.O_WRONLY|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, fmt.Errorf("hid(linux): open /dev/uinput: %w", err)
	}
	fd := f.Fd()

	// Enable EV_KEY (0x01), EV_REL (0x02), and EV_REP (0x14) for native kernel key auto-repeat.
	for _, ev := range []uintptr{0x01, 0x02, 0x14} {
		if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, uiSetEvBit, ev); errno != 0 {
			_ = f.Close()
			return nil, fmt.Errorf("hid(linux): UI_SET_EVBIT(0x%x): %w", ev, errno)
		}
	}
	// Enable keyboard keys 1..248 and mouse buttons.
	for key := uintptr(1); key <= 248; key++ {
		_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, fd, uiSetKeyBit, key)
	}
	for _, btn := range []uintptr{0x110, 0x111, 0x112, 0x113, 0x114} {
		_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, fd, uiSetKeyBit, btn)
	}
	// Enable relative axes (X, Y, HWHEEL, WHEEL).
	for _, rel := range []uintptr{0x00, 0x01, 0x06, 0x08} {
		_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, fd, uiSetRelBit, rel)
	}

	var setup uinputSetup
	setup.ID = uinputID{BusType: busUSB, Vendor: 0x1D6B, Product: 0xA201, Version: 1}
	copy(setup.Name[:], "AntPort Virtual HID")
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, uiDevSetup, uintptr(unsafe.Pointer(&setup))); errno != 0 {
		_ = f.Close()
		return nil, fmt.Errorf("hid(linux): UI_DEV_SETUP: %w", errno)
	}
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, uiDevCreate, 0); errno != 0 {
		_ = f.Close()
		return nil, fmt.Errorf("hid(linux): UI_DEV_CREATE: %w", errno)
	}

	return &linuxUinputSink{
		file:   f,
		mapper: keymap.NewLinuxMapper(),
		desc: DeviceDescriptor{
			LocalID:   "vhid0",
			DeviceID:  "linux-uinput-vhid0",
			Name:      "Linux Virtual Keyboard & Mouse (uinput)",
			Transport: "UINPUT",
		},
	}, nil
}

func (s *linuxUinputSink) Descriptor() DeviceDescriptor { return s.desc }

func (s *linuxUinputSink) Inject(ev protocol.HIDEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.file == nil {
		return nil
	}
	switch ev.Kind {
	case protocol.HIDKindKey:
		// Ignore synthetic auto-repeat frames (ValueX==2) because EV_REP makes the Linux
		// kernel emit native smooth repeats between KeyDown(1) and KeyUp(0) with zero double-repeat.
		if ev.ValueX == 2 {
			return nil
		}
		code, ok := s.mapper.FromCanonical(ev.UsagePage, ev.UsageID, domain.ModifierRaw)
		if !ok {
			return nil
		}
		if err := s.writeEvent(0x01, uint16(code), ev.ValueX); err != nil {
			return err
		}
		return s.writeSync()
	case protocol.HIDKindMouseButton:
		code, ok := hidBtnToLinux(ev.UsageID)
		if !ok {
			return nil
		}
		if err := s.writeEvent(0x01, code, ev.ValueX); err != nil {
			return err
		}
		return s.writeSync()
	case protocol.HIDKindMouseRel:
		if ev.ValueX != 0 {
			if err := s.writeEvent(0x02, 0x00, ev.ValueX); err != nil {
				return err
			}
		}
		if ev.ValueY != 0 {
			if err := s.writeEvent(0x02, 0x01, ev.ValueY); err != nil {
				return err
			}
		}
		return s.writeSync()
	case protocol.HIDKindWheelV:
		if err := s.writeEvent(0x02, 0x08, ev.ValueX); err != nil {
			return err
		}
		return s.writeSync()
	case protocol.HIDKindWheelH:
		if err := s.writeEvent(0x02, 0x06, ev.ValueX); err != nil {
			return err
		}
		return s.writeSync()
	default:
		return nil
	}
}

func (s *linuxUinputSink) ReleaseAll() error {
	return s.writeSync()
}

func (s *linuxUinputSink) Close() error {
	s.mu.Lock()
	f := s.file
	s.file = nil
	s.mu.Unlock()
	if f == nil {
		return nil
	}
	_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), uiDevDestroy, 0)
	return f.Close()
}

func (s *linuxUinputSink) writeEvent(evType, code uint16, value int32) error {
	ev := linuxInputEvent{Type: evType, Code: code, Value: value}
	b := (*[unsafe.Sizeof(ev)]byte)(unsafe.Pointer(&ev))[:]
	_, err := s.file.Write(b)
	return err
}

func (s *linuxUinputSink) writeSync() error {
	return s.writeEvent(0x00, 0x00, 0)
}

func hidBtnToLinux(btn uint16) (uint16, bool) {
	switch btn {
	case protocol.UsageMouseLeft:
		return 0x110, true
	case protocol.UsageMouseRight:
		return 0x111, true
	case protocol.UsageMouseMiddle:
		return 0x112, true
	case protocol.UsageMouseBack:
		return 0x113, true
	case protocol.UsageMouseForward:
		return 0x114, true
	default:
		return 0, false
	}
}
