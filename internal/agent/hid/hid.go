package hid

import (
	"context"
	"errors"

	"antport/internal/hub/domain"
	"antport/pkg/protocol"
)

// ErrNotImplemented indicates a platform backend stub pending milestone implementation.
var ErrNotImplemented = errors.New("hid: platform driver not yet implemented")

// DeviceDescriptor identifies a local physical or virtual HID capability.
type DeviceDescriptor struct {
	LocalID   string
	DeviceID  string
	Name      string
	Transport string
}

// Source represents the logical Worker side: captures local physical keyboard & mouse input
// and suppresses local OS handling while Grab(true) is active.
type Source interface {
	Descriptor() DeviceDescriptor
	// Grab toggles exclusive capture of local input (evdev EVIOCGRAB / Win LLHook / macOS CGEventTap).
	Grab(exclusive bool) error
	// Events streams normalized canonical USB HID events until ctx is cancelled.
	Events(ctx context.Context, out chan<- protocol.HIDEvent) error
	Close() error
}

// Sink represents the logical Client side: injects remote normalized HID events into the local OS
// (Linux /dev/uinput, Windows SendInput, macOS CGEventPost).
type Sink interface {
	Descriptor() DeviceDescriptor
	Inject(ev protocol.HIDEvent) error
	ReleaseAll() error
	Close() error
}

// KeyMapper translates platform-native keycodes to/from canonical USB HID Usage IDs
// and applies optional cross-OS modifier remapping (e.g. macOS Cmd <-> Ctrl).
type KeyMapper interface {
	ToCanonical(nativeCode uint32) (usagePage uint8, usageID uint16, ok bool)
	FromCanonical(usagePage uint8, usageID uint16, profile domain.ModifierProfile) (nativeCode uint32, ok bool)
}

// HotkeyAction represents an intercepted local switching or escape command.
type HotkeyAction struct {
	Kind string // "SWITCH_SLOT" | "ESCAPE_LOCAL"
	Slot string
}

// HotkeyInterceptor inspects raw canonical HID events before P2P transmission.
// When consumed == true, the event triggers a local/hub switch action and is not forwarded.
type HotkeyInterceptor interface {
	SetEscapeHotkey(combo string) error
	SetSlots(slots []domain.HotkeySlot) error
	Inspect(ev protocol.HIDEvent) (action *HotkeyAction, consumed bool)
}

// StateGuard tracks pressed keys and mouse buttons on the Sink side and guarantees
// automatic RELEASE_ALL injection on route stop, epoch switch, or peer disconnect.
type StateGuard interface {
	Apply(ev protocol.HIDEvent) error
	ForceReleaseAll() error
	PressedCount() int
}
