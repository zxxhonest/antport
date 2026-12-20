package bluetooth

import (
	"testing"

	"antport/internal/hub/domain"
)

func TestClassifyCoDAndBuildEndpoints(t *testing.T) {
	// Major=0x05 (Peripheral), Minor=0x10 (Keyboard) => 0x0540
	if got := ClassifyCoD(0x000540); got != "keyboard" {
		t.Fatalf("expected keyboard, got %q", got)
	}
	// Major=0x05, Minor=0x20 (Mouse) => 0x0580
	if got := ClassifyCoD(0x000580); got != "mouse" {
		t.Fatalf("expected mouse, got %q", got)
	}
	// Major=0x04 (Audio/Video) => 0x0400
	if got := ClassifyCoD(0x240404); got != "audio" {
		t.Fatalf("expected audio, got %q", got)
	}

	devs := []domain.BTDeviceInfo{
		{MAC: "AA:BB:CC:DD:EE:01", Name: "Keychron K3", Category: "keyboard", Connected: true, HIDPath: "/dev/input/event8"},
		{MAC: "AA:BB:CC:DD:EE:02", Name: "WH-1000XM5", Category: "audio", Connected: true},
		{MAC: "AA:BB:CC:DD:EE:03", Name: "Offline Mouse", Category: "mouse", Connected: false},
	}
	enriched, eps := BuildEndpointsForBT("node-win", devs)
	if len(eps) != 2 {
		t.Fatalf("expected 2 endpoints for connected devices, got %d", len(eps))
	}
	if enriched[0].EndpointID != "node-win/worker/bt-aabbccddee01" {
		t.Fatalf("unexpected kbd endpoint id: %s", enriched[0].EndpointID)
	}
	if eps[0].Transport != "BT_HID" || eps[0].Direction != domain.DirectionSource || eps[0].Metadata["hid_path"] != "/dev/input/event8" {
		t.Fatalf("unexpected kbd endpoint: %+v", eps[0])
	}
	if eps[1].Transport != "BT_A2DP" || eps[1].Direction != domain.DirectionSink {
		t.Fatalf("unexpected audio endpoint: %+v", eps[1])
	}
}
