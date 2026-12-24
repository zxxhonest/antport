//go:build linux

package hid

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"

	"antport/internal/agent/hid/keymap"
	"antport/pkg/protocol"
)

const (
	evSyn = 0x00
	evKey = 0x01
	evRel = 0x02

	relX      = 0x00
	relY      = 0x01
	relHWheel = 0x06
	relWheel  = 0x08

	btnLeft    = 0x110
	btnRight   = 0x111
	btnMiddle  = 0x112
	btnSide    = 0x113
	btnExtra   = 0x114

	// Linux ioctl EVIOCGRAB = _IOW('E', 0x90, int)
	ioctlEVIOCGRAB = 0x40044590
)

type linuxInputEvent struct {
	Time  syscall.Timeval
	Type  uint16
	Code  uint16
	Value int32
}

type linuxEvdevSource struct {
	mu            sync.Mutex
	ctx           context.Context
	out           chan<- protocol.HIDEvent
	wg            sync.WaitGroup
	files         []*os.File
	filesByPath   map[string]*os.File
	activePaths   map[string]bool
	grabbed       atomic.Bool
	suppressLocal atomic.Bool
	mapper        *keymap.TableMapper
	desc          DeviceDescriptor
	closed        atomic.Bool
}

// NewPlatformSource creates the Pure Go Linux evdev + EVIOCGRAB HIDSource.
func NewPlatformSource() (Source, error) {
	return &linuxEvdevSource{
		filesByPath: make(map[string]*os.File),
		mapper:      keymap.NewLinuxMapper(),
		desc: DeviceDescriptor{
			LocalID:   "hid0",
			DeviceID:  "linux-evdev-hid0",
			Name:      "Linux Keyboard & Mouse (evdev)",
			Transport: "EVDEV",
		},
	}, nil
}

func (s *linuxEvdevSource) Descriptor() DeviceDescriptor { return s.desc }

func (s *linuxEvdevSource) Grab(exclusive bool) error {
	return s.SetCaptureMode(exclusive, exclusive)
}

func (s *linuxEvdevSource) SetCaptureMode(active bool, suppressLocal bool) error {
	s.grabbed.Store(active)
	s.suppressLocal.Store(active && suppressLocal)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.activePaths = nil
	val := uintptr(0)
	if active && suppressLocal {
		val = 1
	}
	var firstErr error
	for _, f := range s.files {
		_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), ioctlEVIOCGRAB, val)
		if errno != 0 && firstErr == nil {
			firstErr = errno
		}
	}
	return firstErr
}

// SetDeviceGrab selectively opens (if hot-plugged after startup) and sets EVIOCGRAB
// on a single /dev/input/eventX device path so roaming Bluetooth keyboards work seamlessly.
func (s *linuxEvdevSource) SetDeviceGrab(devicePath string, active bool, suppressLocal bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.filesByPath[devicePath]
	if !ok && active && devicePath != "" && !s.closed.Load() {
		opened, err := s.openAndWatchLocked(devicePath)
		if err != nil {
			return fmt.Errorf("hid(linux): open hot-plugged %s: %w", devicePath, err)
		}
		f = opened
		ok = true
	}
	if !ok {
		return fmt.Errorf("hid(linux): input device %s not present", devicePath)
	}
	if active {
		s.grabbed.Store(true)
		if s.activePaths == nil {
			s.activePaths = make(map[string]bool)
		}
		s.activePaths[devicePath] = true
	} else if s.activePaths != nil {
		delete(s.activePaths, devicePath)
		if len(s.activePaths) == 0 {
			s.grabbed.Store(false)
		}
	}
	val := uintptr(0)
	if active && suppressLocal {
		val = 1
	}
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), ioctlEVIOCGRAB, val)
	if errno != 0 {
		return errno
	}
	slog.Info("linux evdev device grab updated", "path", devicePath, "active", active, "suppress_local", suppressLocal)
	return nil
}

func (s *linuxEvdevSource) openAndWatchLocked(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	if isVirtualOrNonHIDDevice(f.Fd()) {
		_ = f.Close()
		return nil, fmt.Errorf("device %s is virtual/non-HID", path)
	}
	s.files = append(s.files, f)
	s.filesByPath[path] = f
	if s.ctx != nil && s.out != nil {
		s.wg.Add(1)
		go func(devPath string, dev *os.File) {
			defer s.wg.Done()
			s.readDeviceLoop(s.ctx, devPath, dev, s.out)
		}(path, f)
		slog.Info("linux evdev opened hot-plugged input device", "path", path)
	}
	return f, nil
}

func (s *linuxEvdevSource) Events(ctx context.Context, out chan<- protocol.HIDEvent) error {
	matches, err := filepath.Glob("/dev/input/event*")
	if err != nil {
		return err
	}
	if len(matches) == 0 {
		return errors.New("hid(linux): no /dev/input/event* devices found")
	}

	s.mu.Lock()
	s.ctx = ctx
	s.out = out
	for _, path := range matches {
		f, err := os.OpenFile(path, os.O_RDONLY, 0)
		if err != nil {
			continue
		}
		// Skip virtual/software input devices (AntPort Virtual HID, ydotoold, power buttons, etc.).
		if isVirtualOrNonHIDDevice(f.Fd()) {
			_ = f.Close()
			continue
		}
		s.files = append(s.files, f)
		s.filesByPath[path] = f
		if s.grabbed.Load() && s.suppressLocal.Load() {
			_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), ioctlEVIOCGRAB, 1)
		}
		s.wg.Add(1)
		go func(devPath string, dev *os.File) {
			defer s.wg.Done()
			s.readDeviceLoop(ctx, devPath, dev, out)
		}(path, f)
	}
	openedCount := len(s.files)
	s.mu.Unlock()

	if openedCount == 0 {
		return errors.New("hid(linux): unable to open any /dev/input/event* (check input group permission)")
	}

	<-ctx.Done()
	_ = s.Close()
	s.wg.Wait()
	return ctx.Err()
}

func (s *linuxEvdevSource) isPathAllowed(path string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.activePaths) == 0 {
		return true
	}
	return s.activePaths[path]
}

func (s *linuxEvdevSource) readDeviceLoop(ctx context.Context, path string, f *os.File, out chan<- protocol.HIDEvent) {
	defer func() {
		s.mu.Lock()
		if s.filesByPath[path] == f {
			delete(s.filesByPath, path)
			for i, cur := range s.files {
				if cur == f {
					s.files = append(s.files[:i], s.files[i+1:]...)
					break
				}
			}
			_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), ioctlEVIOCGRAB, 0)
			_ = f.Close()
		}
		s.mu.Unlock()
	}()
	evSize := int(unsafe.Sizeof(linuxInputEvent{}))
	buf := make([]byte, evSize)
	for {
		if ctx.Err() != nil || s.closed.Load() {
			return
		}
		if _, err := io.ReadFull(f, buf); err != nil {
			return
		}
		if !s.grabbed.Load() || !s.isPathAllowed(path) {
			continue
		}
		evType := binary.LittleEndian.Uint16(buf[16:18])
		code := binary.LittleEndian.Uint16(buf[18:20])
		value := int32(binary.LittleEndian.Uint32(buf[20:24]))
		if evType == evSyn {
			continue
		}
		var hidEv protocol.HIDEvent
		switch evType {
		case evKey:
			if btn, ok := linuxBtnToHID(code); ok {
				hidEv = protocol.HIDEvent{
					Kind:      protocol.HIDKindMouseButton,
					UsagePage: protocol.UsagePageButton,
					UsageID:   btn,
					ValueX:    value,
				}
			} else if page, usage, ok := s.mapper.ToCanonical(uint32(code)); ok {
				hidEv = protocol.HIDEvent{
					Kind:      protocol.HIDKindKey,
					UsagePage: page,
					UsageID:   usage,
					ValueX:    value,
				}
			} else {
				continue
			}
		case evRel:
			switch code {
			case relX:
				hidEv = protocol.HIDEvent{Kind: protocol.HIDKindMouseRel, UsagePage: protocol.UsagePageButton, ValueX: value}
			case relY:
				hidEv = protocol.HIDEvent{Kind: protocol.HIDKindMouseRel, UsagePage: protocol.UsagePageButton, ValueY: value}
			case relWheel:
				hidEv = protocol.HIDEvent{Kind: protocol.HIDKindWheelV, UsagePage: protocol.UsagePageButton, ValueX: value}
			case relHWheel:
				hidEv = protocol.HIDEvent{Kind: protocol.HIDKindWheelH, UsagePage: protocol.UsagePageButton, ValueX: value}
			default:
				continue
			}
		default:
			continue
		}
		select {
		case out <- hidEv:
		case <-ctx.Done():
			return
		}
	}
}

func (s *linuxEvdevSource) Close() error {
	if !s.closed.CompareAndSwap(false, true) {
		return nil
	}
	s.mu.Lock()
	files := s.files
	s.files = nil
	s.filesByPath = make(map[string]*os.File)
	s.activePaths = nil
	s.mu.Unlock()
	for _, f := range files {
		_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), ioctlEVIOCGRAB, 0)
		_ = f.Close()
	}
	return nil
}

func linuxBtnToHID(code uint16) (uint16, bool) {
	switch code {
	case btnLeft:
		return protocol.UsageMouseLeft, true
	case btnRight:
		return protocol.UsageMouseRight, true
	case btnMiddle:
		return protocol.UsageMouseMiddle, true
	case btnSide:
		return protocol.UsageMouseBack, true
	case btnExtra:
		return protocol.UsageMouseForward, true
	default:
		return 0, false
	}
}

func isVirtualOrNonHIDDevice(fd uintptr) bool {
	// EVIOCGNAME(len) = _IOC(_IOC_READ, 'E', 0x06, len)
	var name [128]byte
	const base = (2 << 30) | (128 << 16) | (uint32('E') << 8) | 0x06
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(base), uintptr(unsafe.Pointer(&name[0])))
	if errno != 0 {
		return false
	}
	lower := strings.ToLower(string(name[:minZero(name[:])]))
	for _, skip := range []string{"antport virtual", "ydotool", "virtual", "uinput", "power button", "sleep button", "video bus", "lid switch"} {
		if strings.Contains(lower, skip) {
			return true
		}
	}
	return false
}

func minZero(b []byte) int {
	for i, c := range b {
		if c == 0 {
			return i
		}
	}
	return len(b)
}

func _() { _ = fmt.Sprint }
