package store

import (
	"context"

	"antport/internal/hub/domain"
)

// Repository persists durable antportd state.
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

	// Phase 3 Bluetooth roaming independent device pool, cluster policy, and bonding state vault.
	GetRoamingConfig(ctx context.Context) (domain.RoamingClusterConfig, error)
	SaveRoamingConfig(ctx context.Context, cfg domain.RoamingClusterConfig) error
	UpsertRoamingDevice(ctx context.Context, dev domain.RoamingDevice) error
	ListRoamingDevices(ctx context.Context) ([]domain.RoamingDevice, error)
	DeleteRoamingDevice(ctx context.Context, deviceID string) error
	SaveRoamingBondingState(ctx context.Context, deviceID string, encBlob []byte) error
	GetRoamingBondingState(ctx context.Context, deviceID string) ([]byte, error)

	Close() error
}
