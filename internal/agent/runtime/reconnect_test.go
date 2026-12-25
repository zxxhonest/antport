package runtime

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"antport/internal/agent/hid"
	"antport/internal/config"
	"antport/internal/hub/domain"
	"antport/internal/p2p"
	"antport/internal/security"
)

type fakeRetryControl struct {
	failConnects atomic.Int32
	connects     atomic.Int32
	registers    atomic.Int32
	discCh       chan struct{}
	dirCh        chan RouteDirective
	regDone      chan struct{}
}

func newFakeRetryControl(initialFails int32) *fakeRetryControl {
	f := &fakeRetryControl{
		discCh:  make(chan struct{}, 2),
		dirCh:   make(chan RouteDirective),
		regDone: make(chan struct{}, 4),
	}
	f.failConnects.Store(initialFails)
	return f
}

func (f *fakeRetryControl) Connect(ctx context.Context, hubAddr string) error {
	_ = ctx
	_ = hubAddr
	f.connects.Add(1)
	if f.failConnects.Load() > 0 {
		f.failConnects.Add(-1)
		return errors.New("connection refused")
	}
	return nil
}

func (f *fakeRetryControl) Register(ctx context.Context, node domain.AgentNode) error {
	_ = ctx
	_ = node
	f.registers.Add(1)
	select {
	case f.regDone <- struct{}{}:
	default:
	}
	return nil
}

func (f *fakeRetryControl) SyncEndpoints(ctx context.Context, fullReplace bool, upsert []domain.Endpoint, removeIDs []string) error {
	_ = ctx
	_ = fullReplace
	_ = upsert
	_ = removeIDs
	return nil
}

func (f *fakeRetryControl) SendHotkeySwitch(ctx context.Context, sourceEndpointID, slot string) error {
	return nil
}

func (f *fakeRetryControl) SendRouteAck(ctx context.Context, routeID uint32, epoch uint16, ok bool, activeAddr string, peerRTTUS int32, errMsg string) error {
	return nil
}

func (f *fakeRetryControl) Directives() <-chan RouteDirective { return f.dirCh }
func (f *fakeRetryControl) DisconnectEvents() <-chan struct{} { return f.discCh }
func (f *fakeRetryControl) Close() error                      { return nil }

type noopTransport struct{}

func (n *noopTransport) Start(ctx context.Context, listenAddr string, onFrame p2p.FrameHandler) error {
	_ = ctx
	_ = listenAddr
	_ = onFrame
	return nil
}
func (n *noopTransport) AdvertisedAddrs() []string { return []string{"127.0.0.1:29471"} }
func (n *noopTransport) AuthorizeIncoming(auth p2p.RouteAuth) error {
	return nil
}
func (n *noopTransport) RegisterOutboundKey(routeID uint32, epoch uint16, sessionToken []byte) error {
	return nil
}
func (n *noopTransport) RevokeIncoming(routeID uint32) {}
func (n *noopTransport) DialOrReuse(ctx context.Context, peer p2p.PeerEndpoint) (p2p.PeerSession, error) {
	return nil, errors.New("not implemented")
}
func (n *noopTransport) Close() error { return nil }

func TestAgent_RetriesHubConnectOnStartupAndReconnects(t *testing.T) {
	ctrl := newFakeRetryControl(1) // first startup connect fails, second attempt succeeds
	rt := NewRuntime(AgentOptions{
		Config: config.AgentConfig{
			HubAddress:    "127.0.0.1:29470",
			NodeID:        "node-retry",
			NodeName:      "RetryTest",
			P2PListenAddr: "127.0.0.1:0",
			MockHID:       true,
		},
		Identity:  &security.NodeIdentity{NodeID: "node-retry"},
		Transport: &noopTransport{},
		Control:   ctrl,
		HIDSource: hid.NewMockSource("hid0"),
		HIDSink:   hid.NewMockSink("vhid0"),
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer rt.Stop(ctx)

	if err := rt.Start(ctx); err != nil {
		t.Fatalf("Start must not exit when Hub is initially unreachable, got: %v", err)
	}

	// Wait for background retry to connect & register.
	select {
	case <-ctrl.regDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for retry registration (connects=%d registers=%d)", ctrl.connects.Load(), ctrl.registers.Load())
	}
	if ctrl.connects.Load() < 2 || ctrl.registers.Load() != 1 {
		t.Fatalf("expected retry connect>=2 registers=1, got connects=%d registers=%d", ctrl.connects.Load(), ctrl.registers.Load())
	}

	// Simulate Hub restart/disconnect and verify automatic re-registration.
	ctrl.discCh <- struct{}{}
	select {
	case <-ctrl.regDone:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for automatic reconnect registration (registers=%d)", ctrl.registers.Load())
	}
	if ctrl.registers.Load() != 2 {
		t.Fatalf("expected registers=2 after reconnect, got %d", ctrl.registers.Load())
	}
}
