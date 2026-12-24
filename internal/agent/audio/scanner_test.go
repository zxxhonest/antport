//go:build !no_audio

package audio

import (
	"testing"

	"antport/internal/hub/domain"
)

func TestClassifyTransportAndCategory(t *testing.T) {
	if got := ClassifyTransport("Realtek Digital Output (S/PDIF)", "HDAUDIO", true, false); got != "SPDIF" {
		t.Fatalf("expected SPDIF, got %q", got)
	}
	if got := ClassifyTransport("USB Audio DAC", "USB", false, false); got != "USB" {
		t.Fatalf("expected USB, got %q", got)
	}
	if got := ClassifyTransport("WH-1000XM3 Stereo", "BTHENUM", false, false); got != "BLUETOOTH" {
		t.Fatalf("expected BLUETOOTH, got %q", got)
	}
	if got := ClassifyTransport("NVIDIA High Definition Audio", "HDAUDIO", false, true); got != "HDMI" {
		t.Fatalf("expected HDMI, got %q", got)
	}
	if got := ClassifyTransport("扬声器 (Steam Streaming Speakers)", "ROOT", false, false, `{1}.ROOT\STEAMSTREAMINGSPEAKERS\0000`); got != "VIRTUAL" {
		t.Fatalf("expected VIRTUAL for Steam Streaming Speakers, got %q", got)
	}
	if got := ClassifyTransport("CABLE Input (VB-Audio Virtual Cable)", "ROOT", false, false); got != "VIRTUAL" {
		t.Fatalf("expected VIRTUAL for VB-Cable, got %q", got)
	}
	if got := ClassifyTransport("Loopback PCM", "Loopback", false, false, "/devices/platform/snd_aloop.0"); got != "VIRTUAL" {
		t.Fatalf("expected VIRTUAL for snd_aloop, got %q", got)
	}
	if got := ClassifyCategory("render", "WH-1000XM3", 3); got != "headphone" {
		t.Fatalf("expected headphone, got %q", got)
	}
	if got := ClassifyCategory("capture", "Blue Yeti", 4); got != "microphone" {
		t.Fatalf("expected microphone, got %q", got)
	}
}

func TestFilterHardwareOnly(t *testing.T) {
	devs := []domain.AudioDeviceInfo{
		{Name: "扬声器 (JBL PS3500)", Transport: "USB"},
		{Name: "扬声器 (Steam Streaming Speakers)", Transport: "VIRTUAL"},
		{Name: "Stereo Mix", Transport: "ANALOG"},
		{Name: "SPDIF Interface (Realtek USB2.0 Audio)", Transport: "SPDIF"},
	}
	kept := FilterHardwareOnly(devs)
	if len(kept) != 2 {
		t.Fatalf("expected 2 real hardware devices, got %d: %+v", len(kept), kept)
	}
	if kept[0].Name != "扬声器 (JBL PS3500)" || kept[1].Name != "SPDIF Interface (Realtek USB2.0 Audio)" {
		t.Fatalf("unexpected kept devices: %+v", kept)
	}
}

func TestBuildEndpointsForAudio(t *testing.T) {
	devs := []domain.AudioDeviceInfo{
		{DeviceID: "spdif-1", Name: "S/PDIF Coax", Role: "render", Category: "speaker", Transport: "SPDIF", Connected: true, SystemPath: "{id-1}"},
		{DeviceID: "mic-1", Name: "USB Mic", Role: "capture", Category: "microphone", Transport: "USB", Connected: true, SystemPath: "{id-2}"},
	}
	_, eps := BuildEndpointsForAudio("node-win", devs)
	if len(eps) != 2 {
		t.Fatalf("expected 2 endpoints, got %d", len(eps))
	}
	if eps[0].MediaType != domain.MediaAudio || eps[0].Direction != domain.DirectionSink || eps[0].Transport != "AUDIO_SPDIF" {
		t.Fatalf("unexpected render endpoint: %+v", eps[0])
	}
	if eps[1].MediaType != domain.MediaAudio || eps[1].Direction != domain.DirectionSource || eps[1].Transport != "AUDIO_USB" {
		t.Fatalf("unexpected capture endpoint: %+v", eps[1])
	}
}

func TestJitterBufferRoundTrip(t *testing.T) {
	jb := NewJitterBuffer(1024, 8)
	if n := jb.Read(make([]byte, 4)); n != 0 {
		t.Fatalf("expected 0 bytes while priming, got %d", n)
	}
	jb.Write([]byte{1, 2, 3, 4, 5, 6, 7, 8})
	out := make([]byte, 8)
	n := jb.Read(out)
	if n != 8 || out[0] != 1 || out[7] != 8 {
		t.Fatalf("unexpected jitter read: n=%d out=%v", n, out)
	}
}
