package keymap

import (
	"antport/internal/hub/domain"
	"antport/pkg/protocol"
)

// ApplyModifierProfile applies cross-OS modifier remapping (e.g. macOS Cmd <-> Ctrl).
func ApplyModifierProfile(usagePage uint8, usageID uint16, profile domain.ModifierProfile) uint16 {
	if usagePage != protocol.UsagePageKeyboard || profile != domain.ModifierMacSwapCmdCtrl {
		return usageID
	}
	switch usageID {
	case protocol.UsageKeyLeftCtrl:
		return protocol.UsageKeyLeftGUI
	case protocol.UsageKeyLeftGUI:
		return protocol.UsageKeyLeftCtrl
	case protocol.UsageKeyRightCtrl:
		return protocol.UsageKeyRightGUI
	case protocol.UsageKeyRightGUI:
		return protocol.UsageKeyRightCtrl
	default:
		return usageID
	}
}

// TableMapper implements bidirectional mapping between an OS-native keycode set
// and canonical USB HID Keyboard Usage IDs (Page 0x07).
type TableMapper struct {
	toHID   map[uint32]uint16
	fromHID map[uint16]uint32
}

func newTableMapper(pairs [][2]uint32) *TableMapper {
	m := &TableMapper{
		toHID:   make(map[uint32]uint16, len(pairs)),
		fromHID: make(map[uint16]uint32, len(pairs)),
	}
	for _, p := range pairs {
		native := p[0]
		hid := uint16(p[1])
		m.toHID[native] = hid
		m.fromHID[hid] = native
	}
	return m
}

func (m *TableMapper) ToCanonical(nativeCode uint32) (uint8, uint16, bool) {
	if hid, ok := m.toHID[nativeCode]; ok {
		return protocol.UsagePageKeyboard, hid, true
	}
	return 0, 0, false
}

func (m *TableMapper) FromCanonical(usagePage uint8, usageID uint16, profile domain.ModifierProfile) (uint32, bool) {
	if usagePage != protocol.UsagePageKeyboard {
		return 0, false
	}
	mapped := ApplyModifierProfile(usagePage, usageID, profile)
	native, ok := m.fromHID[mapped]
	return native, ok
}

// NewLinuxMapper maps Linux evdev KEY_* codes <-> canonical USB HID Usage IDs.
func NewLinuxMapper() *TableMapper {
	// {linux_evdev_code, usb_hid_usage_id}
	pairs := [][2]uint32{
		{1, 0x29},   // ESC
		{2, 0x1E},   // 1
		{3, 0x1F},   // 2
		{4, 0x20},   // 3
		{5, 0x21},   // 4
		{6, 0x22},   // 5
		{7, 0x23},   // 6
		{8, 0x24},   // 7
		{9, 0x25},   // 8
		{10, 0x26},  // 9
		{11, 0x27},  // 0
		{12, 0x2D},  // -
		{13, 0x2E},  // =
		{14, 0x2A},  // Backspace
		{15, 0x2B},  // Tab
		{16, 0x14},  // Q
		{17, 0x1A},  // W
		{18, 0x08},  // E
		{19, 0x15},  // R
		{20, 0x17},  // T
		{21, 0x1C},  // Y
		{22, 0x18},  // U
		{23, 0x0C},  // I
		{24, 0x12},  // O
		{25, 0x13},  // P
		{26, 0x2F},  // [
		{27, 0x30},  // ]
		{28, 0x28},  // Enter
		{29, 0xE0},  // LeftCtrl
		{30, 0x04},  // A
		{31, 0x16},  // S
		{32, 0x07},  // D
		{33, 0x09},  // F
		{34, 0x0A},  // G
		{35, 0x0B},  // H
		{36, 0x0D},  // J
		{37, 0x0E},  // K
		{38, 0x0F},  // L
		{39, 0x33},  // ;
		{40, 0x34},  // '
		{41, 0x35},  // `
		{42, 0xE1},  // LeftShift
		{43, 0x31},  // \
		{44, 0x1D},  // Z
		{45, 0x1B},  // X
		{46, 0x06},  // C
		{47, 0x19},  // V
		{48, 0x05},  // B
		{49, 0x11},  // N
		{50, 0x10},  // M
		{51, 0x36},  // ,
		{52, 0x37},  // .
		{53, 0x38},  // /
		{54, 0xE5},  // RightShift
		{56, 0xE2},  // LeftAlt
		{57, 0x2C},  // Space
		{58, 0x39},  // CapsLock
		{59, 0x3A},  // F1
		{60, 0x3B},  // F2
		{61, 0x3C},  // F3
		{62, 0x3D},  // F4
		{63, 0x3E},  // F5
		{64, 0x3F},  // F6
		{65, 0x40},  // F7
		{66, 0x41},  // F8
		{67, 0x42},  // F9
		{68, 0x43},  // F10
		{70, 0x47},  // ScrollLock
		{87, 0x44},  // F11
		{88, 0x45},  // F12
		{97, 0xE4},  // RightCtrl
		{100, 0xE6}, // RightAlt
		{102, 0x4A}, // Home
		{103, 0x52}, // Up
		{104, 0x4B}, // PageUp
		{105, 0x50}, // Left
		{106, 0x4F}, // Right
		{107, 0x4D}, // End
		{108, 0x51}, // Down
		{109, 0x4E}, // PageDown
		{110, 0x49}, // Insert
		{111, 0x4C}, // Delete
		{125, 0xE3}, // LeftMeta/GUI
		{126, 0xE7}, // RightMeta/GUI
	}
	return newTableMapper(pairs)
}

// NewWindowsVKMapper maps Windows Virtual-Key (VK_*) codes <-> canonical USB HID Usage IDs.
func NewWindowsVKMapper() *TableMapper {
	// {win_vk_code, usb_hid_usage_id}
	pairs := [][2]uint32{
		{0x08, 0x2A}, // VK_BACK
		{0x09, 0x2B}, // VK_TAB
		{0x0D, 0x28}, // VK_RETURN
		{0x14, 0x39}, // VK_CAPITAL
		{0x1B, 0x29}, // VK_ESCAPE
		{0x20, 0x2C}, // VK_SPACE
		{0x21, 0x4B}, // VK_PRIOR (PageUp)
		{0x22, 0x4E}, // VK_NEXT (PageDown)
		{0x23, 0x4D}, // VK_END
		{0x24, 0x4A}, // VK_HOME
		{0x25, 0x50}, // VK_LEFT
		{0x26, 0x52}, // VK_UP
		{0x27, 0x4F}, // VK_RIGHT
		{0x28, 0x51}, // VK_DOWN
		{0x2D, 0x49}, // VK_INSERT
		{0x2E, 0x4C}, // VK_DELETE
		{0x30, 0x27}, // 0
		{0x31, 0x1E}, // 1
		{0x32, 0x1F}, // 2
		{0x33, 0x20}, // 3
		{0x34, 0x21}, // 4
		{0x35, 0x22}, // 5
		{0x36, 0x23}, // 6
		{0x37, 0x24}, // 7
		{0x38, 0x25}, // 8
		{0x39, 0x26}, // 9
		{0x41, 0x04}, // A
		{0x42, 0x05}, // B
		{0x43, 0x06}, // C
		{0x44, 0x07}, // D
		{0x45, 0x08}, // E
		{0x46, 0x09}, // F
		{0x47, 0x0A}, // G
		{0x48, 0x0B}, // H
		{0x49, 0x0C}, // I
		{0x4A, 0x0D}, // J
		{0x4B, 0x0E}, // K
		{0x4C, 0x0F}, // L
		{0x4D, 0x10}, // M
		{0x4E, 0x11}, // N
		{0x4F, 0x12}, // O
		{0x50, 0x13}, // P
		{0x51, 0x14}, // Q
		{0x52, 0x15}, // R
		{0x53, 0x16}, // S
		{0x54, 0x17}, // T
		{0x55, 0x18}, // U
		{0x56, 0x19}, // V
		{0x57, 0x1A}, // W
		{0x58, 0x1B}, // X
		{0x59, 0x1C}, // Y
		{0x5A, 0x1D}, // Z
		{0x5B, 0xE3}, // VK_LWIN
		{0x5C, 0xE7}, // VK_RWIN
		{0x70, 0x3A}, // F1
		{0x71, 0x3B}, // F2
		{0x72, 0x3C}, // F3
		{0x73, 0x3D}, // F4
		{0x74, 0x3E}, // F5
		{0x75, 0x3F}, // F6
		{0x76, 0x40}, // F7
		{0x77, 0x41}, // F8
		{0x78, 0x42}, // F9
		{0x79, 0x43}, // F10
		{0x7A, 0x44}, // F11
		{0x7B, 0x45}, // F12
		{0x91, 0x47}, // VK_SCROLL
		{0xA0, 0xE1}, // VK_LSHIFT
		{0xA1, 0xE5}, // VK_RSHIFT
		{0xA2, 0xE0}, // VK_LCONTROL
		{0xA3, 0xE4}, // VK_RCONTROL
		{0xA4, 0xE2}, // VK_LMENU (Left Alt)
		{0xA5, 0xE6}, // VK_RMENU (Right Alt)
		{0xBA, 0x33}, // ;
		{0xBB, 0x2E}, // =
		{0xBC, 0x36}, // ,
		{0xBD, 0x2D}, // -
		{0xBE, 0x37}, // .
		{0xBF, 0x38}, // /
		{0xC0, 0x35}, // `
		{0xDB, 0x2F}, // [
		{0xDC, 0x31}, // \
		{0xDD, 0x30}, // ]
		{0xDE, 0x34}, // '
	}
	return newTableMapper(pairs)
}

// NewMacCGMapper maps macOS CGKeyCode values <-> canonical USB HID Usage IDs.
func NewMacCGMapper() *TableMapper {
	// {macos_cg_keycode, usb_hid_usage_id}
	pairs := [][2]uint32{
		{0, 0x04},   // A
		{1, 0x16},   // S
		{2, 0x07},   // D
		{3, 0x09},   // F
		{4, 0x0B},   // H
		{5, 0x0A},   // G
		{6, 0x1D},   // Z
		{7, 0x1B},   // X
		{8, 0x06},   // C
		{9, 0x19},   // V
		{11, 0x05},  // B
		{12, 0x14},  // Q
		{13, 0x1A},  // W
		{14, 0x08},  // E
		{15, 0x15},  // R
		{16, 0x1C},  // Y
		{17, 0x17},  // T
		{18, 0x1E},  // 1
		{19, 0x1F},  // 2
		{20, 0x20},  // 3
		{21, 0x21},  // 4
		{22, 0x23},  // 6
		{23, 0x22},  // 5
		{24, 0x2E},  // =
		{25, 0x26},  // 9
		{26, 0x24},  // 7
		{27, 0x2D},  // -
		{28, 0x25},  // 8
		{29, 0x27},  // 0
		{30, 0x30},  // ]
		{31, 0x12},  // O
		{32, 0x18},  // U
		{33, 0x2F},  // [
		{34, 0x0C},  // I
		{35, 0x13},  // P
		{36, 0x28},  // Return
		{37, 0x0F},  // L
		{38, 0x0D},  // J
		{39, 0x34},  // '
		{40, 0x0E},  // K
		{41, 0x33},  // ;
		{42, 0x31},  // \
		{43, 0x36},  // ,
		{44, 0x38},  // /
		{45, 0x11},  // N
		{46, 0x10},  // M
		{47, 0x37},  // .
		{48, 0x2B},  // Tab
		{49, 0x2C},  // Space
		{50, 0x35},  // `
		{51, 0x2A},  // Delete (Backspace)
		{53, 0x29},  // Escape
		{54, 0xE7},  // RightCommand
		{55, 0xE3},  // LeftCommand
		{56, 0xE1},  // LeftShift
		{57, 0x39},  // CapsLock
		{58, 0xE2},  // LeftOption (Alt)
		{59, 0xE0},  // LeftControl
		{60, 0xE5},  // RightShift
		{61, 0xE6},  // RightOption
		{62, 0xE4},  // RightControl
		{96, 0x3E},  // F5
		{97, 0x3F},  // F6
		{98, 0x40},  // F7
		{99, 0x3C},  // F3
		{100, 0x41}, // F8
		{101, 0x42}, // F9
		{103, 0x44}, // F11
		{109, 0x43}, // F10
		{111, 0x45}, // F12
		{115, 0x4A}, // Home
		{116, 0x4B}, // PageUp
		{117, 0x4C}, // ForwardDelete
		{118, 0x3D}, // F4
		{119, 0x4D}, // End
		{120, 0x3B}, // F2
		{121, 0x4E}, // PageDown
		{122, 0x3A}, // F1
		{123, 0x50}, // LeftArrow
		{124, 0x4F}, // RightArrow
		{125, 0x51}, // DownArrow
		{126, 0x52}, // UpArrow
	}
	return newTableMapper(pairs)
}
