package hid

import (
	"testing"

	"antport/internal/agent/hid/keymap"
	"antport/internal/hub/domain"
	"antport/pkg/protocol"
)

func TestCrossPlatformKeymapRoundTrip(t *testing.T) {
	lin := keymap.NewLinuxMapper()
	win := keymap.NewWindowsVKMapper()
	mac := keymap.NewMacCGMapper()

	// Verify letter 'A' round-trips cleanly across Linux (30) -> HID (0x04) -> Windows (0x41) -> macOS (0).
	page, hid, ok := lin.ToCanonical(30)
	if !ok || page != protocol.UsagePageKeyboard || hid != protocol.UsageKeyA {
		t.Fatalf("linux A mapping failed: page=%d hid=0x%x ok=%v", page, hid, ok)
	}
	winA, ok := win.FromCanonical(page, hid, domain.ModifierRaw)
	if !ok || winA != 0x41 {
		t.Fatalf("windows A mapping failed: got=0x%x ok=%v", winA, ok)
	}
	macA, ok := mac.FromCanonical(page, hid, domain.ModifierRaw)
	if !ok || macA != 0 {
		t.Fatalf("macOS A mapping failed: got=%d ok=%v", macA, ok)
	}

	// Verify macOS Cmd (55 -> 0xE3) swaps to Left Ctrl (0xE0) under MAC_SWAP_CMD_CTRL.
	_, cmdHID, ok := mac.ToCanonical(55)
	if !ok || cmdHID != protocol.UsageKeyLeftGUI {
		t.Fatalf("macOS Cmd mapping failed: 0x%x", cmdHID)
	}
	linCtrl, ok := lin.FromCanonical(protocol.UsagePageKeyboard, cmdHID, domain.ModifierMacSwapCmdCtrl)
	if !ok || linCtrl != 29 {
		t.Fatalf("macOS Cmd -> Linux Ctrl swap failed: got=%d ok=%v", linCtrl, ok)
	}
}

func TestHotkeyInterceptorDoubleTapAndSlot(t *testing.T) {
	hi := NewHotkeyInterceptor()
	_ = hi.SetEscapeHotkey("RShift+RShift")
	_ = hi.SetSlots([]domain.HotkeySlot{
		{Slot: "1", Hotkey: "Ctrl+Alt+1"},
	})

	// Press Ctrl+Alt+1 -> SWITCH_SLOT 1.
	_, _ = hi.Inspect(protocol.HIDEvent{Kind: protocol.HIDKindKey, UsagePage: protocol.UsagePageKeyboard, UsageID: protocol.UsageKeyLeftCtrl, ValueX: 1})
	_, _ = hi.Inspect(protocol.HIDEvent{Kind: protocol.HIDKindKey, UsagePage: protocol.UsagePageKeyboard, UsageID: protocol.UsageKeyLeftAlt, ValueX: 1})
	act, consumed := hi.Inspect(protocol.HIDEvent{Kind: protocol.HIDKindKey, UsagePage: protocol.UsagePageKeyboard, UsageID: protocol.UsageKey1, ValueX: 1})
	if !consumed || act == nil || act.Kind != "SWITCH_SLOT" || act.Slot != "1" {
		t.Fatalf("expected SWITCH_SLOT 1, got act=%+v consumed=%v", act, consumed)
	}

	// Double-tap RShift -> ESCAPE_LOCAL.
	_, _ = hi.Inspect(protocol.HIDEvent{Kind: protocol.HIDKindKey, UsagePage: protocol.UsagePageKeyboard, UsageID: protocol.UsageKeyRightShift, ValueX: 1})
	_, _ = hi.Inspect(protocol.HIDEvent{Kind: protocol.HIDKindKey, UsagePage: protocol.UsagePageKeyboard, UsageID: protocol.UsageKeyRightShift, ValueX: 0})
	act, consumed = hi.Inspect(protocol.HIDEvent{Kind: protocol.HIDKindKey, UsagePage: protocol.UsagePageKeyboard, UsageID: protocol.UsageKeyRightShift, ValueX: 1})
	if !consumed || act == nil || act.Kind != "ESCAPE_LOCAL" {
		t.Fatalf("expected ESCAPE_LOCAL, got act=%+v consumed=%v", act, consumed)
	}
}

func TestStateGuardForceReleaseAll(t *testing.T) {
	sink := NewMockSink("vhid0")
	guard := NewStateGuard(sink)

	_ = guard.Apply(protocol.HIDEvent{Kind: protocol.HIDKindKey, UsagePage: protocol.UsagePageKeyboard, UsageID: protocol.UsageKeyA, ValueX: 1})
	_ = guard.Apply(protocol.HIDEvent{Kind: protocol.HIDKindKey, UsagePage: protocol.UsagePageKeyboard, UsageID: protocol.UsageKeyLeftCtrl, ValueX: 1})
	_ = guard.Apply(protocol.HIDEvent{Kind: protocol.HIDKindMouseButton, UsagePage: protocol.UsagePageButton, UsageID: protocol.UsageMouseLeft, ValueX: 1})
	if got := guard.PressedCount(); got != 3 {
		t.Fatalf("expected 3 pressed, got %d", got)
	}

	if err := guard.ForceReleaseAll(); err != nil {
		t.Fatalf("ForceReleaseAll failed: %v", err)
	}
	if got := guard.PressedCount(); got != 0 {
		t.Fatalf("expected 0 pressed after release, got %d", got)
	}
	recs := sink.Snapshot()
	if len(recs) != 6 {
		t.Fatalf("expected 3 press + 3 release events = 6, got %d", len(recs))
	}
}
