package store

import (
	"context"

	"antport/internal/hub/domain"
)

// Repository persists durable antportd state (implemented with Pure Go SQLite).
type Repository interface {
	UpsertNode(ctx context.Context, node domain.AgentNode) error
	GetNode(ctx context.Context, nodeID string) (domain.AgentNode, error)
	ListNodes(ctx context.Context) ([]domain.AgentNode, error)
	DeleteNode(ctx context.Context, nodeID string) error

	SaveRoute(ctx context.Context, route domain.Route) error
	ListRoutes(ctx context.Context) ([]domain.Route, error)
	DeleteRoute(ctx context.Context, routeID uint32) error

	ListHotkeySlots(ctx context.Context) ([]domain.HotkeySlot, error)
	ReplaceHotkeySlots(ctx context.Context, slots []domain.HotkeySlot) error

	// Phase 3 Bluetooth roaming Link Key vault.
	SaveBluetoothLinkKey(ctx context.Context, deviceMAC string, key []byte) error
	ListBluetoothLinkKeys(ctx context.Context) (map[string][]byte, error)

	Close() error
}
