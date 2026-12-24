package bluetooth

import (
	"testing"
	"time"
)

func TestGattProbeWindowAndPriorities(t *testing.T) {
	w := NewGattProbeWindow(4)
	avg, loss, n := w.Record(true, 20.0)
	if avg != 20.0 || loss != 0 || n != 1 {
		t.Fatalf("unexpected first sample: avg=%.1f loss=%.1f n=%d", avg, loss, n)
	}
	w.Record(true, 30.0)
	w.Record(false, 0)
	avg, loss, n = w.Record(true, 40.0)
	if avg != 30.0 || loss != 25.0 || n != 4 {
		t.Fatalf("expected avg=30.0 loss=25.0 n=4, got avg=%.1f loss=%.1f n=%d", avg, loss, n)
	}
	// Rolling out oldest success (20.0) with a failure should raise loss to 50%.
	avg, loss, n = w.Record(false, 0)
	if avg != 35.0 || loss != 50.0 || n != 4 {
		t.Fatalf("expected avg=35.0 loss=50.0 n=4, got avg=%.1f loss=%.1f n=%d", avg, loss, n)
	}

	if p := gattServicePriority(`\\?\bthledevice#{00001812-0000-1000-8000-00805f9b34fb}_f4ee254e486d`); p != 0 {
		t.Fatalf("HID-over-GATT must be skipped (prio=0), got %d", p)
	}
	if gattServicePriority(`{0000180f-0000-1000-8000-00805f9b34fb}`) <= gattServicePriority(`{0000180a-0000-1000-8000-00805f9b34fb}`) {
		t.Fatalf("expected Battery Service prioritized over Device Info")
	}
	if gattCharPriority(0x2A19) <= gattCharPriority(0x2A00) {
		t.Fatalf("expected Battery Level 0x2A19 prioritized over Device Name 0x2A00")
	}
}

func TestGattProbeIdleWindowGating(t *testing.T) {
	mac := "F4:EE:25:4E:48:6D"
	now := time.Now()
	cfg := GattProbeConfig{Enabled: true, IntervalMS: 2500, IdleWindowS: 180}

	// Never pressed -> must stay paused so sleeping device stays asleep.
	if isGattProbeAllowed("AA:BB:CC:DD:EE:FF", cfg, now) {
		t.Fatalf("expected unseen device gated off under 180s idle window")
	}
	// Pressed just now -> allowed within 180s, gated off at +181s.
	RecordInputActivity(mac)
	if !isGattProbeAllowed(mac, cfg, now.Add(30*time.Second)) {
		t.Fatalf("expected probe allowed within 180s of input")
	}
	if isGattProbeAllowed(mac, cfg, now.Add(181*time.Second)) {
		t.Fatalf("expected probe paused after 180s of inactivity")
	}
	// IdleWindowS == 0 -> always probe when enabled.
	if !isGattProbeAllowed("AA:BB:CC:DD:EE:FF", GattProbeConfig{Enabled: true, IntervalMS: 2500, IdleWindowS: 0}, now) {
		t.Fatalf("expected IdleWindowS=0 to allow continuous probing")
	}
	// Enabled == false -> always paused.
	if isGattProbeAllowed(mac, GattProbeConfig{Enabled: false, IntervalMS: 2500, IdleWindowS: 0}, now) {
		t.Fatalf("expected Enabled=false to block probing")
	}
}
