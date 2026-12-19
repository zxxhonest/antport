package roaming

import (
	"context"
	"time"
)

// RssiObservation captures a signal reading from a Bluetooth AP ant-agent.
type RssiObservation struct {
	NodeID    string
	DeviceMAC string
	RssiDBm   int32
	Observed  time.Time
}

// HandoverDecision represents a filtered, hysteresis-checked AP switch decision.
type HandoverDecision struct {
	DeviceMAC  string
	FromNodeID string
	ToNodeID   string
	Reason     string
}

// Orchestrator evaluates multi-AP Bluetooth RSSI streams and triggers seamless A2A handovers (Phase 3).
type Orchestrator interface {
	IngestRSSI(ctx context.Context, batch []RssiObservation) ([]HandoverDecision, error)
	SyncLinkKey(ctx context.Context, deviceMAC string, linkKey []byte) error
}
