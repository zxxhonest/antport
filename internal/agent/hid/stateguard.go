package hid

import (
	"sync"

	"antport/pkg/protocol"
)

type stateGuard struct {
	mu             sync.Mutex
	sink           Sink
	pressedKeys    [4]uint64 // 256-bit bitmap covering USB HID Keyboard Usage IDs 0x00..0xFF
	pressedButtons uint8     // 8-bit bitmap covering mouse buttons 1..8
}

// NewStateGuard wraps a Sink with a pressed-key/button bitmap guaranteeing zero stuck keys.
func NewStateGuard(sink Sink) StateGuard {
	return &stateGuard{sink: sink}
}

func (g *stateGuard) Apply(ev protocol.HIDEvent) error {
	g.mu.Lock()
	switch ev.Kind {
	case protocol.HIDKindKey:
		if ev.UsagePage == protocol.UsagePageKeyboard && ev.UsageID < 256 {
			idx := ev.UsageID / 64
			bit := uint64(1) << (ev.UsageID % 64)
			if ev.ValueX > 0 {
				g.pressedKeys[idx] |= bit
			} else {
				g.pressedKeys[idx] &^= bit
			}
		}
	case protocol.HIDKindMouseButton:
		if ev.UsageID >= 1 && ev.UsageID <= 8 {
			bit := uint8(1) << (ev.UsageID - 1)
			if ev.ValueX > 0 {
				g.pressedButtons |= bit
			} else {
				g.pressedButtons &^= bit
			}
		}
	}
	sink := g.sink
	g.mu.Unlock()

	if sink == nil {
		return nil
	}
	return sink.Inject(ev)
}

func (g *stateGuard) ForceReleaseAll() error {
	g.mu.Lock()
	keys := g.pressedKeys
	btns := g.pressedButtons
	g.pressedKeys = [4]uint64{}
	g.pressedButtons = 0
	sink := g.sink
	g.mu.Unlock()

	if sink == nil {
		return nil
	}
	var firstErr error
	for word := 0; word < 4; word++ {
		if keys[word] == 0 {
			continue
		}
		for bit := 0; bit < 64; bit++ {
			if keys[word]&(uint64(1)<<bit) == 0 {
				continue
			}
			ev := protocol.HIDEvent{
				Kind:      protocol.HIDKindKey,
				UsagePage: protocol.UsagePageKeyboard,
				UsageID:   uint16(word*64 + bit),
				ValueX:    0,
			}
			if err := sink.Inject(ev); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	for b := uint8(0); b < 8; b++ {
		if btns&(1<<b) == 0 {
			continue
		}
		ev := protocol.HIDEvent{
			Kind:      protocol.HIDKindMouseButton,
			UsagePage: protocol.UsagePageButton,
			UsageID:   uint16(b + 1),
			ValueX:    0,
		}
		if err := sink.Inject(ev); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (g *stateGuard) PressedCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	count := 0
	for _, w := range g.pressedKeys {
		for w != 0 {
			w &= w - 1
			count++
		}
	}
	b := g.pressedButtons
	for b != 0 {
		b &= b - 1
		count++
	}
	return count
}
