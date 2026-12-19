//go:build darwin && cgo

package hid

/*
#cgo LDFLAGS: -framework CoreGraphics -framework ApplicationServices
#include <CoreGraphics/CoreGraphics.h>

static void postMacKey(uint16_t keycode, int down) {
    CGEventRef ev = CGEventCreateKeyboardEvent(NULL, (CGKeyCode)keycode, down ? true : false);
    if (!ev) return;
    CGEventSetIntegerValueField(ev, kCGEventSourceUserData, 0xA2A0);
    CGEventPost(kCGHIDEventTap, ev);
    CFRelease(ev);
}

static void postMacMouseRel(int32_t dx, int32_t dy) {
    CGEventRef cur = CGEventCreate(NULL);
    CGPoint pt = CGEventGetLocation(cur);
    CFRelease(cur);
    pt.x += dx;
    pt.y += dy;
    CGEventRef ev = CGEventCreateMouseEvent(NULL, kCGEventMouseMoved, pt, kCGMouseButtonLeft);
    if (!ev) return;
    CGEventSetIntegerValueField(ev, kCGMouseEventDeltaX, dx);
    CGEventSetIntegerValueField(ev, kCGMouseEventDeltaY, dy);
    CGEventSetIntegerValueField(ev, kCGEventSourceUserData, 0xA2A0);
    CGEventPost(kCGHIDEventTap, ev);
    CFRelease(ev);
}

static void postMacMouseBtn(uint16_t btn, int down) {
    CGEventRef cur = CGEventCreate(NULL);
    CGPoint pt = CGEventGetLocation(cur);
    CFRelease(cur);
    CGEventType t = kCGEventLeftMouseDown;
    CGMouseButton b = kCGMouseButtonLeft;
    if (btn == 1) { t = down ? kCGEventLeftMouseDown : kCGEventLeftMouseUp; b = kCGMouseButtonLeft; }
    else if (btn == 2) { t = down ? kCGEventRightMouseDown : kCGEventRightMouseUp; b = kCGMouseButtonRight; }
    else { t = down ? kCGEventOtherMouseDown : kCGEventOtherMouseUp; b = kCGMouseButtonCenter; }
    CGEventRef ev = CGEventCreateMouseEvent(NULL, t, pt, b);
    if (!ev) return;
    CGEventSetIntegerValueField(ev, kCGEventSourceUserData, 0xA2A0);
    CGEventPost(kCGHIDEventTap, ev);
    CFRelease(ev);
}

static void postMacScroll(int32_t vy, int32_t vx) {
    CGEventRef ev = CGEventCreateScrollWheelEvent(NULL, kCGScrollEventUnitLine, 2, vy, vx);
    if (!ev) return;
    CGEventSetIntegerValueField(ev, kCGEventSourceUserData, 0xA2A0);
    CGEventPost(kCGHIDEventTap, ev);
    CFRelease(ev);
}
*/
import "C"

import (
	"antport/internal/agent/hid/keymap"
	"antport/internal/hub/domain"
	"antport/pkg/protocol"
)

type macCGEventSink struct {
	mapper *keymap.TableMapper
	desc   DeviceDescriptor
}

// NewPlatformSink creates the macOS CoreGraphics CGEventPost HIDSink.
func NewPlatformSink() (Sink, error) {
	return &macCGEventSink{
		mapper: keymap.NewMacCGMapper(),
		desc: DeviceDescriptor{
			LocalID:   "vhid0",
			DeviceID:  "macos-cgpost-vhid0",
			Name:      "macOS Virtual Keyboard & Mouse (CGEventPost)",
			Transport: "MAC_CGPOST",
		},
	}, nil
}

func (s *macCGEventSink) Descriptor() DeviceDescriptor { return s.desc }

func (s *macCGEventSink) Inject(ev protocol.HIDEvent) error {
	switch ev.Kind {
	case protocol.HIDKindKey:
		kc, ok := s.mapper.FromCanonical(ev.UsagePage, ev.UsageID, domain.ModifierRaw)
		if !ok {
			return nil
		}
		down := C.int(0)
		if ev.ValueX > 0 {
			down = 1
		}
		C.postMacKey(C.uint16_t(kc), down)
	case protocol.HIDKindMouseRel:
		C.postMacMouseRel(C.int32_t(ev.ValueX), C.int32_t(ev.ValueY))
	case protocol.HIDKindMouseButton:
		down := C.int(0)
		if ev.ValueX > 0 {
			down = 1
		}
		C.postMacMouseBtn(C.uint16_t(ev.UsageID), down)
	case protocol.HIDKindWheelV:
		C.postMacScroll(C.int32_t(ev.ValueX), 0)
	case protocol.HIDKindWheelH:
		C.postMacScroll(0, C.int32_t(ev.ValueX))
	}
	return nil
}

func (s *macCGEventSink) ReleaseAll() error { return nil }
func (s *macCGEventSink) Close() error      { return nil }
