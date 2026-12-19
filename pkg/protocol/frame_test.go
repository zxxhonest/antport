package protocol

import "testing"

func TestHeaderRoundTrip(t *testing.T) {
	in := Header{
		Version:       WireVersion,
		Type:          FrameTypeHID,
		Flags:         FlagDiscontinuity | FlagReleaseAll,
		Epoch:         7,
		RouteID:       101,
		Seq:           4294967,
		PayloadLength: HIDPayloadSize,
		SubType:       0,
		TimestampUS:   1734567890123456,
	}

	var buf [HeaderSize]byte
	if err := in.Encode(buf[:]); err != nil {
		t.Fatalf("Encode failed: %v", err)
	}

	out, err := DecodeHeader(buf[:])
	if err != nil {
		t.Fatalf("DecodeHeader failed: %v", err)
	}
	if out != in {
		t.Fatalf("header mismatch: got %+v, want %+v", out, in)
	}
}

func TestHIDEventRoundTrip(t *testing.T) {
	in := HIDEvent{
		Kind:      HIDKindMouseRel,
		UsagePage: UsagePageButton,
		UsageID:   0,
		ValueX:    -15,
		ValueY:    24,
	}

	var buf [HIDPayloadSize]byte
	if err := in.Encode(buf[:]); err != nil {
		t.Fatalf("Encode failed: %v", err)
	}

	out, err := DecodeHIDEvent(buf[:])
	if err != nil {
		t.Fatalf("DecodeHIDEvent failed: %v", err)
	}
	if out != in {
		t.Fatalf("event mismatch: got %+v, want %+v", out, in)
	}
	if out.RequiresReliableStream() {
		t.Fatalf("mouse relative motion should use unreliable datagram path")
	}
}
