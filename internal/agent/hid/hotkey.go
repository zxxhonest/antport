package hid

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"antport/internal/hub/domain"
	"antport/pkg/protocol"
)

type parsedCombo struct {
	ctrl      bool
	alt       bool
	shift     bool
	gui       bool
	trigger   uint16
	doubleTap bool
}

type slotBinding struct {
	slot  string
	combo parsedCombo
}

type hotkeyInterceptor struct {
	mu           sync.Mutex
	escape       parsedCombo
	slots        []slotBinding
	ctrlDown     bool
	altDown      bool
	shiftDown    bool
	guiDown      bool
	lastTapKey   uint16
	lastTapTime  time.Time
	doubleWindow time.Duration
}

// NewHotkeyInterceptor creates a thread-safe HotkeyInterceptor.
func NewHotkeyInterceptor() HotkeyInterceptor {
	hi := &hotkeyInterceptor{doubleWindow: 450 * time.Millisecond}
	_ = hi.SetEscapeHotkey("RShift+RShift")
	return hi
}

func (h *hotkeyInterceptor) SetEscapeHotkey(combo string) error {
	pc, err := parseCombo(combo)
	if err != nil {
		return err
	}
	h.mu.Lock()
	h.escape = pc
	h.mu.Unlock()
	return nil
}

func (h *hotkeyInterceptor) SetSlots(slots []domain.HotkeySlot) error {
	bindings := make([]slotBinding, 0, len(slots))
	for _, s := range slots {
		if strings.TrimSpace(s.Hotkey) == "" {
			continue
		}
		pc, err := parseCombo(s.Hotkey)
		if err != nil {
			continue
		}
		bindings = append(bindings, slotBinding{slot: s.Slot, combo: pc})
	}
	h.mu.Lock()
	h.slots = bindings
	h.mu.Unlock()
	return nil
}

func (h *hotkeyInterceptor) Inspect(ev protocol.HIDEvent) (*HotkeyAction, bool) {
	if ev.Kind != protocol.HIDKindKey || ev.UsagePage != protocol.UsagePageKeyboard {
		return nil, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()

	down := ev.ValueX > 0
	switch ev.UsageID {
	case protocol.UsageKeyLeftCtrl, protocol.UsageKeyRightCtrl:
		h.ctrlDown = down
	case protocol.UsageKeyLeftAlt, protocol.UsageKeyRightAlt:
		h.altDown = down
	case protocol.UsageKeyLeftShift, protocol.UsageKeyRightShift:
		h.shiftDown = down
	case protocol.UsageKeyLeftGUI, protocol.UsageKeyRightGUI:
		h.guiDown = down
	}

	if ev.ValueX != 1 { // Only trigger on fresh KeyDown, not Repeat or Up.
		return nil, false
	}

	// Check double-tap escape hotkey first.
	now := time.Now()
	if h.escape.doubleTap && ev.UsageID == h.escape.trigger {
		if h.lastTapKey == ev.UsageID && now.Sub(h.lastTapTime) <= h.doubleWindow {
			h.lastTapKey = 0
			return &HotkeyAction{Kind: "ESCAPE_LOCAL", Slot: "LOCAL"}, true
		}
		h.lastTapKey = ev.UsageID
		h.lastTapTime = now
	} else if !h.escape.doubleTap && h.matchesLocked(h.escape, ev.UsageID) {
		return &HotkeyAction{Kind: "ESCAPE_LOCAL", Slot: "LOCAL"}, true
	}

	// Check configured switching slots.
	for _, b := range h.slots {
		if h.matchesLocked(b.combo, ev.UsageID) {
			return &HotkeyAction{Kind: "SWITCH_SLOT", Slot: b.slot}, true
		}
	}
	return nil, false
}

func (h *hotkeyInterceptor) matchesLocked(c parsedCombo, key uint16) bool {
	if c.doubleTap || c.trigger != key {
		return false
	}
	return h.ctrlDown == c.ctrl && h.altDown == c.alt && h.shiftDown == c.shift && h.guiDown == c.gui
}

func parseCombo(raw string) (parsedCombo, error) {
	parts := strings.Split(strings.TrimSpace(raw), "+")
	if len(parts) == 0 {
		return parsedCombo{}, fmt.Errorf("empty hotkey")
	}
	if len(parts) == 2 && strings.EqualFold(strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])) {
		code, ok := tokenToUsage(parts[0])
		if !ok {
			return parsedCombo{}, fmt.Errorf("unknown hotkey token %q", parts[0])
		}
		return parsedCombo{trigger: code, doubleTap: true}, nil
	}
	var pc parsedCombo
	for _, p := range parts {
		tok := strings.ToLower(strings.TrimSpace(p))
		switch tok {
		case "ctrl", "control":
			pc.ctrl = true
		case "alt", "option", "opt":
			pc.alt = true
		case "shift":
			pc.shift = true
		case "gui", "cmd", "command", "win", "super", "meta":
			pc.gui = true
		default:
			code, ok := tokenToUsage(p)
			if !ok {
				return parsedCombo{}, fmt.Errorf("unknown hotkey token %q", p)
			}
			pc.trigger = code
		}
	}
	if pc.trigger == 0 {
		return parsedCombo{}, fmt.Errorf("hotkey %q missing trigger key", raw)
	}
	return pc, nil
}

func tokenToUsage(tok string) (uint16, bool) {
	t := strings.ToLower(strings.TrimSpace(tok))
	switch t {
	case "rshift", "rightshift":
		return protocol.UsageKeyRightShift, true
	case "lshift", "leftshift":
		return protocol.UsageKeyLeftShift, true
	case "rctrl", "rightctrl":
		return protocol.UsageKeyRightCtrl, true
	case "lctrl", "leftctrl":
		return protocol.UsageKeyLeftCtrl, true
	case "scrolllock", "scroll":
		return protocol.UsageKeyScrollLock, true
	case "esc", "escape":
		return protocol.UsageKeyEscape, true
	case "0":
		return protocol.UsageKey0, true
	case "1":
		return protocol.UsageKey1, true
	case "2":
		return 0x1F, true
	case "3":
		return 0x20, true
	case "4":
		return 0x21, true
	case "5":
		return 0x22, true
	case "6":
		return 0x23, true
	case "7":
		return 0x24, true
	case "8":
		return 0x25, true
	case "9":
		return 0x26, true
	default:
		if len(t) == 1 && t[0] >= 'a' && t[0] <= 'z' {
			return protocol.UsageKeyA + uint16(t[0]-'a'), true
		}
		return 0, false
	}
}
