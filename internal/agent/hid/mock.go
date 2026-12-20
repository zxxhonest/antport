package hid

import (
	"context"
	"sync"

	"antport/pkg/protocol"
)

// MockSource is a safe in-memory HIDSource used for E2E tests and --mock-hid runs.
type MockSource struct {
	mu            sync.Mutex
	grabbed       bool
	suppressLocal bool
	ch            chan protocol.HIDEvent
	desc          DeviceDescriptor
}

func NewMockSource(localID string) *MockSource {
	return &MockSource{
		ch: make(chan protocol.HIDEvent, 128),
		desc: DeviceDescriptor{
			LocalID:   localID,
			DeviceID:  "mock-kbd-mouse",
			Name:      "Mock Keyboard & Mouse",
			Transport: "MOCK_HID",
		},
	}
}

func (m *MockSource) Descriptor() DeviceDescriptor { return m.desc }

func (m *MockSource) Grab(exclusive bool) error {
	return m.SetCaptureMode(exclusive, exclusive)
}

func (m *MockSource) SetCaptureMode(active bool, suppressLocal bool) error {
	m.mu.Lock()
	m.grabbed = active
	m.suppressLocal = active && suppressLocal
	m.mu.Unlock()
	return nil
}

func (m *MockSource) IsSuppressingLocal() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.suppressLocal
}

func (m *MockSource) IsGrabbed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.grabbed
}

func (m *MockSource) Emit(ev protocol.HIDEvent) {
	select {
	case m.ch <- ev:
	default:
	}
}

func (m *MockSource) Events(ctx context.Context, out chan<- protocol.HIDEvent) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev := <-m.ch:
			m.mu.Lock()
			g := m.grabbed
			m.mu.Unlock()
			if !g {
				continue
			}
			select {
			case out <- ev:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
}

func (m *MockSource) Close() error { return nil }

// MockSink is a safe in-memory HIDSink used for E2E tests and --mock-hid runs.
type MockSink struct {
	mu       sync.Mutex
	Received []protocol.HIDEvent
	desc     DeviceDescriptor
}

func NewMockSink(localID string) *MockSink {
	return &MockSink{
		desc: DeviceDescriptor{
			LocalID:   localID,
			DeviceID:  "mock-virtual-hid",
			Name:      "Mock Virtual Keyboard & Mouse",
			Transport: "MOCK_VHIDSINK",
		},
	}
}

func (m *MockSink) Descriptor() DeviceDescriptor { return m.desc }

func (m *MockSink) Inject(ev protocol.HIDEvent) error {
	m.mu.Lock()
	m.Received = append(m.Received, ev)
	m.mu.Unlock()
	return nil
}

func (m *MockSink) ReleaseAll() error { return nil }
func (m *MockSink) Close() error      { return nil }

func (m *MockSink) Snapshot() []protocol.HIDEvent {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]protocol.HIDEvent, len(m.Received))
	copy(out, m.Received)
	return out
}
