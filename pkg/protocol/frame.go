package protocol

import (
	"encoding/binary"
	"errors"
)

const (
	// WireVersion is the current binary data-plane framing protocol version (4-bit).
	WireVersion uint8 = 1

	// HeaderSize is the fixed 24-byte 8-byte-aligned A2A data-plane frame header.
	HeaderSize = 24

	// HIDPayloadSize is the fixed 12-byte HID event payload.
	HIDPayloadSize = 12
)

// FrameType occupies the lower 4 bits of byte 0.
type FrameType uint8

const (
	FrameTypeHID   FrameType = 0x1
	FrameTypeAudio FrameType = 0x2
	FrameTypeVideo FrameType = 0x3
	FrameTypeGATT  FrameType = 0x4
	FrameTypeCtrl  FrameType = 0xF
)

// FrameFlags bitmask in byte 1.
type FrameFlags uint8

const (
	FlagDiscontinuity FrameFlags = 1 << 0 // First frame after route start or handover
	FlagReleaseAll    FrameFlags = 1 << 1 // Force HID sink to release all pressed keys/buttons
	FlagEndOfStream   FrameFlags = 1 << 2 // Graceful route end
	FlagSilence       FrameFlags = 1 << 3 // Silent audio frame
)

// CtrlSubType identifies control frames on the A2A data plane when FrameType == FrameTypeCtrl.
const (
	CtrlSubTypeHelloAuth  uint8 = 0x01
	CtrlSubTypePing       uint8 = 0x02
	CtrlSubTypePong       uint8 = 0x03
	CtrlSubTypeReleaseAll uint8 = 0x04
)

var (
	ErrShortBuffer    = errors.New("protocol: buffer shorter than required size")
	ErrInvalidVersion = errors.New("protocol: unsupported wire protocol version")
)

// Header is the canonical 24-byte header carried over A2A QUIC streams and datagrams.
type Header struct {
	Version       uint8
	Type          FrameType
	Flags         FrameFlags
	Epoch         uint16
	RouteID       uint32
	Seq           uint32
	PayloadLength uint16
	SubType       uint8
	Reserved      uint8
	TimestampUS   uint64
}

// Encode writes the 24-byte big-endian header into dst.
func (h Header) Encode(dst []byte) error {
	if len(dst) < HeaderSize {
		return ErrShortBuffer
	}
	ver := h.Version
	if ver == 0 {
		ver = WireVersion
	}
	dst[0] = (ver << 4) | (uint8(h.Type) & 0x0F)
	dst[1] = uint8(h.Flags)
	binary.BigEndian.PutUint16(dst[2:4], h.Epoch)
	binary.BigEndian.PutUint32(dst[4:8], h.RouteID)
	binary.BigEndian.PutUint32(dst[8:12], h.Seq)
	binary.BigEndian.PutUint16(dst[12:14], h.PayloadLength)
	dst[14] = h.SubType
	dst[15] = h.Reserved
	binary.BigEndian.PutUint64(dst[16:24], h.TimestampUS)
	return nil
}

// DecodeHeader parses a 24-byte big-endian header from src without heap allocations.
func DecodeHeader(src []byte) (Header, error) {
	if len(src) < HeaderSize {
		return Header{}, ErrShortBuffer
	}
	ver := src[0] >> 4
	if ver != WireVersion {
		return Header{}, ErrInvalidVersion
	}
	return Header{
		Version:       ver,
		Type:          FrameType(src[0] & 0x0F),
		Flags:         FrameFlags(src[1]),
		Epoch:         binary.BigEndian.Uint16(src[2:4]),
		RouteID:       binary.BigEndian.Uint32(src[4:8]),
		Seq:           binary.BigEndian.Uint32(src[8:12]),
		PayloadLength: binary.BigEndian.Uint16(src[12:14]),
		SubType:       src[14],
		Reserved:      src[15],
		TimestampUS:   binary.BigEndian.Uint64(src[16:24]),
	}, nil
}

// HIDEventKind identifies the type of normalized HID event.
type HIDEventKind uint8

const (
	HIDKindKey         HIDEventKind = 1
	HIDKindMouseRel    HIDEventKind = 2
	HIDKindMouseButton HIDEventKind = 3
	HIDKindWheelV      HIDEventKind = 4
	HIDKindWheelH      HIDEventKind = 5
	HIDKindConsumer    HIDEventKind = 6
)

// HIDEvent is the canonical 12-byte platform-independent HID payload.
type HIDEvent struct {
	Kind      HIDEventKind
	UsagePage uint8  // 0x07 Keyboard, 0x09 Button, 0x0C Consumer
	UsageID   uint16 // Canonical USB HID Usage ID
	ValueX    int32  // Key state (0=Up, 1=Down, 2=Repeat) or Mouse dX / Wheel delta
	ValueY    int32  // Mouse dY (0 for keyboard/wheel)
}

// Encode writes the 12-byte HIDEvent into dst.
func (e HIDEvent) Encode(dst []byte) error {
	if len(dst) < HIDPayloadSize {
		return ErrShortBuffer
	}
	dst[0] = uint8(e.Kind)
	dst[1] = e.UsagePage
	binary.BigEndian.PutUint16(dst[2:4], e.UsageID)
	binary.BigEndian.PutUint32(dst[4:8], uint32(e.ValueX))
	binary.BigEndian.PutUint32(dst[8:12], uint32(e.ValueY))
	return nil
}

// DecodeHIDEvent decodes a 12-byte HIDEvent from src.
func DecodeHIDEvent(src []byte) (HIDEvent, error) {
	if len(src) < HIDPayloadSize {
		return HIDEvent{}, ErrShortBuffer
	}
	return HIDEvent{
		Kind:      HIDEventKind(src[0]),
		UsagePage: src[1],
		UsageID:   binary.BigEndian.Uint16(src[2:4]),
		ValueX:    int32(binary.BigEndian.Uint32(src[4:8])),
		ValueY:    int32(binary.BigEndian.Uint32(src[8:12])),
	}, nil
}

// RequiresReliableStream returns true when the event must be transmitted on the
// ordered QUIC stream (keys, buttons, wheel) rather than unreliable datagrams (mouse motion).
func (e HIDEvent) RequiresReliableStream() bool {
	return e.Kind != HIDKindMouseRel
}
