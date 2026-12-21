package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"antport/internal/hub/domain"
)

var ErrNotFound = errors.New("store: entity not found")

type fileSnapshot struct {
	Nodes             map[string]domain.AgentNode `json:"nodes"`
	Routes            map[uint32]domain.Route     `json:"routes"`
	HotkeySlots       []domain.HotkeySlot         `json:"hotkey_slots"`
	BluetoothLinkKeys map[string][]byte           `json:"bluetooth_link_keys"`
}

type fileRepository struct {
	mu   sync.RWMutex
	path string
	data fileSnapshot
}

// NewFileRepository returns a zero-CGO durable JSON-backed Repository.
func NewFileRepository(dataDir string) (Repository, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	r := &fileRepository{
		path: filepath.Join(dataDir, "hub_state.json"),
		data: fileSnapshot{
			Nodes:             make(map[string]domain.AgentNode),
			Routes:            make(map[uint32]domain.Route),
			HotkeySlots:       make([]domain.HotkeySlot, 0),
			BluetoothLinkKeys: make(map[string][]byte),
		},
	}
	if raw, err := os.ReadFile(r.path); err == nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, &r.data); err != nil {
			return nil, err
		}
		if r.data.Nodes == nil {
			r.data.Nodes = make(map[string]domain.AgentNode)
		}
		if r.data.Routes == nil {
			r.data.Routes = make(map[uint32]domain.Route)
		}
		if r.data.BluetoothLinkKeys == nil {
			r.data.BluetoothLinkKeys = make(map[string][]byte)
		}
	}
	return r, nil
}

func (r *fileRepository) persistLocked() error {
	raw, err := json.MarshalIndent(r.data, "", "  ")
	if err != nil {
		return err
	}
	tmp := r.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, r.path)
}

func (r *fileRepository) UpsertNode(ctx context.Context, node domain.AgentNode) error {
	_ = ctx
	r.mu.Lock()
	defer r.mu.Unlock()
	r.data.Nodes[node.NodeID] = cloneNode(node)
	return r.persistLocked()
}

func (r *fileRepository) GetNode(ctx context.Context, nodeID string) (domain.AgentNode, error) {
	_ = ctx
	r.mu.RLock()
	defer r.mu.RUnlock()
	n, ok := r.data.Nodes[nodeID]
	if !ok {
		return domain.AgentNode{}, ErrNotFound
	}
	return cloneNode(n), nil
}

func (r *fileRepository) ListNodes(ctx context.Context) ([]domain.AgentNode, error) {
	_ = ctx
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]domain.AgentNode, 0, len(r.data.Nodes))
	for _, n := range r.data.Nodes {
		out = append(out, cloneNode(n))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (r *fileRepository) DeleteNode(ctx context.Context, nodeID string) error {
	_ = ctx
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.data.Nodes, nodeID)
	return r.persistLocked()
}

func (r *fileRepository) SaveRoute(ctx context.Context, route domain.Route) error {
	_ = ctx
	r.mu.Lock()
	defer r.mu.Unlock()
	r.data.Routes[route.RouteID] = route
	return r.persistLocked()
}

func (r *fileRepository) ListRoutes(ctx context.Context) ([]domain.Route, error) {
	_ = ctx
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]domain.Route, 0, len(r.data.Routes))
	for _, rt := range r.data.Routes {
		out = append(out, rt)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RouteID < out[j].RouteID })
	return out, nil
}

func (r *fileRepository) DeleteRoute(ctx context.Context, routeID uint32) error {
	_ = ctx
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.data.Routes, routeID)
	return r.persistLocked()
}

func (r *fileRepository) ListHotkeySlots(ctx context.Context) ([]domain.HotkeySlot, error) {
	_ = ctx
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]domain.HotkeySlot, len(r.data.HotkeySlots))
	copy(out, r.data.HotkeySlots)
	return out, nil
}

func (r *fileRepository) ReplaceHotkeySlots(ctx context.Context, slots []domain.HotkeySlot) error {
	_ = ctx
	r.mu.Lock()
	defer r.mu.Unlock()
	r.data.HotkeySlots = make([]domain.HotkeySlot, len(slots))
	copy(r.data.HotkeySlots, slots)
	return r.persistLocked()
}

func (r *fileRepository) SaveBluetoothLinkKey(ctx context.Context, deviceMAC string, key []byte) error {
	_ = ctx
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := make([]byte, len(key))
	copy(cp, key)
	r.data.BluetoothLinkKeys[deviceMAC] = cp
	return r.persistLocked()
}

func (r *fileRepository) ListBluetoothLinkKeys(ctx context.Context) (map[string][]byte, error) {
	_ = ctx
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[string][]byte, len(r.data.BluetoothLinkKeys))
	for k, v := range r.data.BluetoothLinkKeys {
		cp := make([]byte, len(v))
		copy(cp, v)
		out[k] = cp
	}
	return out, nil
}

func (r *fileRepository) Close() error {
	return nil
}

func cloneNode(n domain.AgentNode) domain.AgentNode {
	if n.DataPlaneAddrs != nil {
		n.DataPlaneAddrs = append([]string(nil), n.DataPlaneAddrs...)
	}
	if n.Endpoints != nil {
		eps := make([]domain.Endpoint, len(n.Endpoints))
		copy(eps, n.Endpoints)
		n.Endpoints = eps
	}
	if n.BluetoothDevices != nil {
		bts := make([]domain.BTDeviceInfo, len(n.BluetoothDevices))
		copy(bts, n.BluetoothDevices)
		n.BluetoothDevices = bts
	}
	if n.AudioDevices != nil {
		aud := make([]domain.AudioDeviceInfo, len(n.AudioDevices))
		copy(aud, n.AudioDevices)
		n.AudioDevices = aud
	}
	return n
}
