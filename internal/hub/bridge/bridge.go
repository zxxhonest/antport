package bridge

import (
	"context"

	"antport/internal/hub/domain"
)

// NorthboundBridge represents a Phase 2 pure-Go audio receiver built into antportd
// (e.g. AirPlay RAOP/ALAC or DLNA MediaRenderer) with zero external helper processes.
type NorthboundBridge interface {
	Kind() string // "airplay_raop" | "dlna"
	ExposeSink(ctx context.Context, sink domain.Endpoint) (virtualSource domain.Endpoint, err error)
	RemoveSink(ctx context.Context, sinkEndpointID string) error
	Close() error
}
