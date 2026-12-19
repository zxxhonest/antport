package protocol

// Canonical USB HID Usage Pages used across Linux, Windows, and macOS.
const (
	UsagePageKeyboard uint8 = 0x07
	UsagePageButton   uint8 = 0x09
	UsagePageConsumer uint8 = 0x0C
)

// Selected canonical USB HID Keyboard/Keypad Usage IDs (Page 0x07).
const (
	UsageKeyA          uint16 = 0x04
	UsageKeyZ          uint16 = 0x1D
	UsageKey1          uint16 = 0x1E
	UsageKey0          uint16 = 0x27
	UsageKeyEnter      uint16 = 0x28
	UsageKeyEscape     uint16 = 0x29
	UsageKeyBackspace  uint16 = 0x2A
	UsageKeyTab        uint16 = 0x2B
	UsageKeySpace      uint16 = 0x2C
	UsageKeyScrollLock uint16 = 0x47
	UsageKeyLeftCtrl   uint16 = 0xE0
	UsageKeyLeftShift  uint16 = 0xE1
	UsageKeyLeftAlt    uint16 = 0xE2
	UsageKeyLeftGUI    uint16 = 0xE3 // Windows / Super / macOS Left Command
	UsageKeyRightCtrl  uint16 = 0xE4
	UsageKeyRightShift uint16 = 0xE5
	UsageKeyRightAlt   uint16 = 0xE6
	UsageKeyRightGUI   uint16 = 0xE7 // Right Windows / Super / macOS Right Command
)

// Canonical USB HID Mouse Button Usage IDs (Page 0x09).
const (
	UsageMouseLeft    uint16 = 0x01
	UsageMouseRight   uint16 = 0x02
	UsageMouseMiddle  uint16 = 0x03
	UsageMouseBack    uint16 = 0x04
	UsageMouseForward uint16 = 0x05
)
