package domain_test

import (
	"testing"

	"antport/internal/hub/domain"
)

func TestComputeStableDeviceID(t *testing.T) {
	// Tier 1: Real serial number survives MAC change AND matches Windows/Linux VID formats.
	id1, src1, mk1 := domain.ComputeStableDeviceID("F4:EE:25:4E:48:6D", "023151", "5027", "SN-V99-987654", "V99 5.0")
	id2, src2, mk2 := domain.ComputeStableDeviceID("F4:EE:25:4E:49:6D", "3151", "5027", "sn-v99-987654", "V99 5.0")
	if src1 != "serial" || src2 != "serial" || id1 != id2 || mk1 != mk2 {
		t.Fatalf("serial tier mismatch: (%s,%s,%s) vs (%s,%s,%s)", id1, src1, mk1, id2, src2, mk2)
	}

	// Tier 2: Placeholder serial ("00000000") falls back to VID:PID:name and STILL survives MAC increment.
	p1, ps1, _ := domain.ComputeStableDeviceID("F4:EE:25:4E:48:6D", "023151", "5027", "00000000", "V99 5.0")
	p2, ps2, _ := domain.ComputeStableDeviceID("F4:EE:25:4E:49:6D", "3151", "5027", "N/A", "v99 5.0")
	if ps1 != "pnp" || ps2 != "pnp" || p1 != p2 {
		t.Fatalf("pnp tier mismatch: (%s,%s) vs (%s,%s)", p1, ps1, p2, ps2)
	}

	// Tier 3: Missing VID/PID and serial falls back to legacy roam_<mac>.
	m1, ms1, _ := domain.ComputeStableDeviceID("AA:BB:CC:DD:EE:FF", "", "", "", "Generic BT")
	if ms1 != "mac" || m1 != "roam_aabbccddeeff" {
		t.Fatalf("mac fallback mismatch: (%s,%s)", m1, ms1)
	}
}
