//go:build windows

package hid

import "testing"

func TestWindowsMACExtractionAndIsolation(t *testing.T) {
	v99Path := `\\?\HID#{00001812-0000-1000-8000-00805F9B34FB}_DEV_VID&023151_PID&5027_REV&0300_F4EE254E466D&COL01#9&34071E6B&0&0000#{884b96c3-56ef-11d1-bc8c-00a0c91405dd}`
	mxPath := `\\?\HID#{00001812-0000-1000-8000-00805F9B34FB}_DEV_VID&02046D_PID&B023_REV&0015_E8865A05FD99&COL02#9&2C970CD4&0&0001#{378de44c-56ef-11d1-bc8c-00a0c91405dd}`

	if got := extractMACFromPath(v99Path); got != "F4EE254E466D" {
		t.Fatalf("expected F4EE254E466D, got %q", got)
	}
	if got := extractMACFromPath(mxPath); got != "E8865A05FD99" {
		t.Fatalf("expected E8865A05FD99, got %q", got)
	}
	if got := normalizeMAC("F4:EE:25:4E:46:6D"); got != "F4EE254E466D" {
		t.Fatalf("expected normalized MAC, got %q", got)
	}
	if got := normalizeMAC("node-a-windows-llhook-hid0"); got != "" {
		t.Fatalf("expected generic device id to normalize to empty wildcard, got %q", got)
	}

	s, _ := NewPlatformSource()
	ws := s.(*winHookSource)
	_ = ws.SetCaptureTargets([]CaptureTarget{{
		RouteID:       101,
		DeviceID:      "F4:EE:25:4E:46:6D", // Exclusively mount V99 5.0
		SuppressLocal: true,
	}})

	// V99 keyboard must be captured & suppressed.
	if cap, sup := ws.matchDevice(false, "F4EE254E466D"); !cap || !sup {
		t.Fatalf("expected V99 keyboard captured & suppressed, got cap=%v sup=%v", cap, sup)
	}
	// MX Master 3 mouse must NOT be captured or suppressed!
	if cap, sup := ws.matchDevice(true, "E8865A05FD99"); cap || sup {
		t.Fatalf("expected MX Master 3 mouse untouched, got cap=%v sup=%v", cap, sup)
	}
	// Unknown mouse (before first RawInput event) must NOT be swallowed either!
	if cap, sup := ws.matchDevice(true, ""); cap || sup {
		t.Fatalf("expected unknown mouse untouched, got cap=%v sup=%v", cap, sup)
	}
}
