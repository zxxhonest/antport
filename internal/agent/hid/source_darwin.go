//go:build darwin && cgo

package hid

/*
#cgo LDFLAGS: -framework CoreGraphics -framework ApplicationServices -framework CoreFoundation
#include <CoreGraphics/CoreGraphics.h>
#include <ApplicationServices/ApplicationServices.h>

extern void goMacHIDCallback(int kind, uint32_t code, int32_t vx, int32_t vy);

static CFRunLoopRef gRunLoop = NULL;
static CFMachPortRef gEventTap = NULL;
static volatile int gGrabbed = 0;
static volatile int gSuppress = 0;

static void setMacCaptureMode(int active, int suppress) {
    gGrabbed = active;
    gSuppress = (active && suppress) ? 1 : 0;
    CGAssociateMouseAndMouseCursorPosition(gSuppress ? false : true);
}

static CGEventRef eventTapCallback(CGEventTapProxy proxy, CGEventType type, CGEventRef event, void *userInfo) {
    if (type == kCGEventTapDisabledByTimeout || type == kCGEventTapDisabledByUserInput) {
        if (gEventTap) CGEventTapEnable(gEventTap, true);
        return event;
    }
    if (!gGrabbed) return event;
    // Ignore events injected by AntPort's own CGEventPost sink (magic marker 0xA2A0).
    if (CGEventGetIntegerValueField(event, kCGEventSourceUserData) == 0xA2A0) {
        return event;
    }
    CGEventRef ret = gSuppress ? NULL : event;
    switch (type) {
        case kCGEventKeyDown:
            goMacHIDCallback(1, (uint32_t)CGEventGetIntegerValueField(event, kCGKeyboardEventKeycode), 1, 0);
            return ret;
        case kCGEventKeyUp:
            goMacHIDCallback(1, (uint32_t)CGEventGetIntegerValueField(event, kCGKeyboardEventKeycode), 0, 0);
            return ret;
        case kCGEventMouseMoved:
        case kCGEventLeftMouseDragged:
        case kCGEventRightMouseDragged:
        case kCGEventOtherMouseDragged: {
            int32_t dx = (int32_t)CGEventGetIntegerValueField(event, kCGMouseEventDeltaX);
            int32_t dy = (int32_t)CGEventGetIntegerValueField(event, kCGMouseEventDeltaY);
            if (dx != 0 || dy != 0) goMacHIDCallback(2, 0, dx, dy);
            return ret;
        }
        case kCGEventLeftMouseDown:  goMacHIDCallback(3, 1, 1, 0); return ret;
        case kCGEventLeftMouseUp:    goMacHIDCallback(3, 1, 0, 0); return ret;
        case kCGEventRightMouseDown: goMacHIDCallback(3, 2, 1, 0); return ret;
        case kCGEventRightMouseUp:   goMacHIDCallback(3, 2, 0, 0); return ret;
        case kCGEventOtherMouseDown: goMacHIDCallback(3, 3, 1, 0); return ret;
        case kCGEventOtherMouseUp:   goMacHIDCallback(3, 3, 0, 0); return ret;
        case kCGEventScrollWheel: {
            int32_t vy = (int32_t)CGEventGetIntegerValueField(event, kCGScrollWheelEventDeltaAxis1);
            int32_t vx = (int32_t)CGEventGetIntegerValueField(event, kCGScrollWheelEventDeltaAxis2);
            if (vy != 0) goMacHIDCallback(4, 0, vy, 0);
            if (vx != 0) goMacHIDCallback(5, 0, vx, 0);
            return ret;
        }
        default:
            return event;
    }
}

static int runMacEventTap(void) {
    CGEventMask mask = CGEventMaskBit(kCGEventKeyDown) | CGEventMaskBit(kCGEventKeyUp) |
                       CGEventMaskBit(kCGEventMouseMoved) | CGEventMaskBit(kCGEventLeftMouseDown) |
                       CGEventMaskBit(kCGEventLeftMouseUp) | CGEventMaskBit(kCGEventRightMouseDown) |
                       CGEventMaskBit(kCGEventRightMouseUp) | CGEventMaskBit(kCGEventOtherMouseDown) |
                       CGEventMaskBit(kCGEventOtherMouseUp) | CGEventMaskBit(kCGEventScrollWheel) |
                       CGEventMaskBit(kCGEventLeftMouseDragged) | CGEventMaskBit(kCGEventRightMouseDragged);
    gEventTap = CGEventTapCreate(kCGHIDEventTap, kCGHeadInsertEventTap, kCGEventTapOptionDefault, mask, eventTapCallback, NULL);
    if (!gEventTap) return -1;
    CFRunLoopSourceRef src = CFMachPortCreateRunLoopSource(kCFAllocatorDefault, gEventTap, 0);
    gRunLoop = CFRunLoopGetCurrent();
    CFRunLoopAddSource(gRunLoop, src, kCFRunLoopCommonModes);
    CGEventTapEnable(gEventTap, true);
    CFRunLoopRun();
    CFRelease(src);
    CFRelease(gEventTap);
    gEventTap = NULL;
    gRunLoop = NULL;
    return 0;
}

static void stopMacEventTap(void) {
    if (gRunLoop) CFRunLoopStop(gRunLoop);
    CGAssociateMouseAndMouseCursorPosition(true);
}
*/
import "C"

import (
	"context"
	"errors"
	"runtime"
	"sync"

	"antport/internal/agent/hid/keymap"
	"antport/pkg/protocol"
)

var (
	activeMacSourceMu sync.RWMutex
	activeMacSource   *macCGEventSource
)

type macCGEventSource struct {
	mapper *keymap.TableMapper
	desc   DeviceDescriptor
	out    chan<- protocol.HIDEvent
}

// NewPlatformSource creates the macOS CoreGraphics CGEventTap HIDSource.
func NewPlatformSource() (Source, error) {
	return &macCGEventSource{
		mapper: keymap.NewMacCGMapper(),
		desc: DeviceDescriptor{
			LocalID:   "hid0",
			DeviceID:  "macos-cgevent-hid0",
			Name:      "macOS Keyboard & Mouse (CGEventTap)",
			Transport: "MAC_CGEVENT",
		},
	}, nil
}

func (s *macCGEventSource) Descriptor() DeviceDescriptor { return s.desc }

func (s *macCGEventSource) Grab(exclusive bool) error {
	return s.SetCaptureMode(exclusive, exclusive)
}

func (s *macCGEventSource) SetCaptureMode(active bool, suppressLocal bool) error {
	a, sup := C.int(0), C.int(0)
	if active {
		a = 1
	}
	if active && suppressLocal {
		sup = 1
	}
	C.setMacCaptureMode(a, sup)
	return nil
}

func (s *macCGEventSource) Events(ctx context.Context, out chan<- protocol.HIDEvent) error {
	s.out = out
	activeMacSourceMu.Lock()
	activeMacSource = s
	activeMacSourceMu.Unlock()

	errCh := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if C.runMacEventTap() != 0 {
			errCh <- errors.New("hid(darwin): CGEventTapCreate failed (grant Accessibility & Input Monitoring permissions)")
			return
		}
		errCh <- nil
	}()

	select {
	case <-ctx.Done():
		C.stopMacEventTap()
		<-errCh
		return ctx.Err()
	case err := <-errCh:
		return err
	}
}

func (s *macCGEventSource) Close() error {
	C.stopMacEventTap()
	activeMacSourceMu.Lock()
	if activeMacSource == s {
		activeMacSource = nil
	}
	activeMacSourceMu.Unlock()
	return nil
}

//export goMacHIDCallback
func goMacHIDCallback(kind C.int, code C.uint32_t, vx C.int32_t, vy C.int32_t) {
	activeMacSourceMu.RLock()
	src := activeMacSource
	activeMacSourceMu.RUnlock()
	if src == nil || src.out == nil {
		return
	}
	var ev protocol.HIDEvent
	switch int(kind) {
	case 1:
		page, usage, ok := src.mapper.ToCanonical(uint32(code))
		if !ok {
			return
		}
		ev = protocol.HIDEvent{Kind: protocol.HIDKindKey, UsagePage: page, UsageID: usage, ValueX: int32(vx)}
	case 2:
		ev = protocol.HIDEvent{Kind: protocol.HIDKindMouseRel, UsagePage: protocol.UsagePageButton, ValueX: int32(vx), ValueY: int32(vy)}
	case 3:
		ev = protocol.HIDEvent{Kind: protocol.HIDKindMouseButton, UsagePage: protocol.UsagePageButton, UsageID: uint16(code), ValueX: int32(vx)}
	case 4:
		ev = protocol.HIDEvent{Kind: protocol.HIDKindWheelV, UsagePage: protocol.UsagePageButton, ValueX: int32(vx)}
	case 5:
		ev = protocol.HIDEvent{Kind: protocol.HIDKindWheelH, UsagePage: protocol.UsagePageButton, ValueX: int32(vx)}
	default:
		return
	}
	select {
	case src.out <- ev:
	default:
	}
}
