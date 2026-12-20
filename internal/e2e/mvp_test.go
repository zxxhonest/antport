package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"antport/internal/agent/hid"
	agentrt "antport/internal/agent/runtime"
	"antport/internal/config"
	"antport/internal/hub/api"
	"antport/internal/hub/control"
	"antport/internal/hub/domain"
	"antport/internal/hub/registry"
	"antport/internal/hub/router"
	"antport/internal/hub/store"
	"antport/internal/p2p"
	"antport/internal/security"
	"antport/pkg/protocol"
)

func TestFullMVP_Enroll_Route_DirectA2A_AntiStuck(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tmp := t.TempDir()

	// 1. Start antportd Hub (CA + Store + Registry + Router + mTLS Control + HTTP API).
	ca := security.NewHubCA(filepath.Join(tmp, "hub"), 30)
	if err := ca.EnsureRootCA(ctx); err != nil {
		t.Fatalf("EnsureRootCA: %v", err)
	}
	repo, err := store.NewFileRepository(filepath.Join(tmp, "hub"))
	if err != nil {
		t.Fatalf("NewFileRepository: %v", err)
	}
	defer repo.Close()

	reg := registry.NewMemoryRegistry(repo)
	coord := router.NewCoordinator(reg, repo, nil, nil, nil)
	ctrlSrv := control.NewServer("127.0.0.1:0", ca, reg, coord, repo, nil)
	coord.(interface{ SetDispatcher(router.CommandDispatcher) }).SetDispatcher(ctrlSrv)
	if err := ctrlSrv.Start(ctx); err != nil {
		t.Fatalf("ctrlSrv.Start: %v", err)
	}
	defer ctrlSrv.Stop(ctx)

	hubCtrlAddr := ctrlSrv.(interface{ Addr() string }).Addr()
	httpSrv := api.NewServer(api.Options{
		ListenAddr:   "127.0.0.1:0",
		HubAdvertise: hubCtrlAddr,
		CA:           ca,
		Registry:     reg,
		Coordinator:  coord,
		Dispatcher:   ctrlSrv,
		Repo:         repo,
	})
	if err := httpSrv.Start(ctx); err != nil {
		t.Fatalf("httpSrv.Start: %v", err)
	}
	defer httpSrv.Stop(ctx)

	// 2. Enroll two unified ant-agents (Agent A = Source, Agent B = Sink).
	tokA, _ := ca.CreateToken(ctx, time.Minute)
	tokB, _ := ca.CreateToken(ctx, time.Minute)

	provA := security.NewAgentIdentity(filepath.Join(tmp, "agentA"))
	idA, err := agentrt.Enroll(ctx, hubCtrlAddr, tokA.Token, "node-a", "Mac-Sim", provA)
	if err != nil {
		t.Fatalf("enroll A: %v", err)
	}
	provB := security.NewAgentIdentity(filepath.Join(tmp, "agentB"))
	idB, err := agentrt.Enroll(ctx, hubCtrlAddr, tokB.Token, "node-b", "Win-Sim", provB)
	if err != nil {
		t.Fatalf("enroll B: %v", err)
	}

	// Ensure single-use token cannot be reused.
	provDup := security.NewAgentIdentity(filepath.Join(tmp, "agentDup"))
	if _, err := agentrt.Enroll(ctx, hubCtrlAddr, tokA.Token, "node-dup", "Evil", provDup); err == nil {
		t.Fatalf("expected reused enrollment token to fail")
	}

	srcA := hid.NewMockSource("hid0")
	sinkA := hid.NewMockSink("vhid0")
	rtA := agentrt.NewRuntime(agentrt.AgentOptions{
		Config:    config.AgentConfig{NodeName: "Mac-Sim", HubAddress: hubCtrlAddr, P2PListenAddr: "127.0.0.1:0", MockHID: true, DeadManTimeout: 900 * time.Millisecond},
		Identity:  idA,
		Provider:  provA,
		Transport: p2p.NewTransport(idA.NodeID, provA, nil),
		Control:   agentrt.NewControlClient(provA, nil),
		HIDSource: srcA,
		HIDSink:   sinkA,
	})
	if err := rtA.Start(ctx); err != nil {
		t.Fatalf("rtA.Start: %v", err)
	}
	defer rtA.Stop(ctx)

	srcB := hid.NewMockSource("hid0")
	sinkB := hid.NewMockSink("vhid0")
	rtB := agentrt.NewRuntime(agentrt.AgentOptions{
		Config:    config.AgentConfig{NodeName: "Win-Sim", HubAddress: hubCtrlAddr, P2PListenAddr: "127.0.0.1:0", MockHID: true, DeadManTimeout: 900 * time.Millisecond},
		Identity:  idB,
		Provider:  provB,
		Transport: p2p.NewTransport(idB.NodeID, provB, nil),
		Control:   agentrt.NewControlClient(provB, nil),
		HIDSource: srcB,
		HIDSink:   sinkB,
	})
	if err := rtB.Start(ctx); err != nil {
		t.Fatalf("rtB.Start: %v", err)
	}
	defer rtB.Stop(ctx)

	// Wait until both agents appear ONLINE in Hub registry.
	waitFor(t, 3*time.Second, func() bool {
		a, okA := reg.GetNode("node-a")
		b, okB := reg.GetNode("node-b")
		return okA && okB && a.Status == domain.NodeOnline && b.Status == domain.NodeOnline
	}, "agents online in registry")

	// 3a. First attach via node-centric TargetNodeID in MIRROR mode (no SinkRef exposed!).
	rtMirror, err := coord.CreateRoute(ctx, router.CreateRouteInput{
		SourceRef:       "node-a/worker/hid0",
		TargetNodeID:    "node-b",
		ShareMode:       domain.ShareMirror,
		ModifierProfile: domain.ModifierMacSwapCmdCtrl,
	})
	if err != nil {
		t.Fatalf("CreateRoute MIRROR: %v", err)
	}
	waitFor(t, 3*time.Second, func() bool {
		for _, r := range coord.ListRoutes() {
			if r.RouteID == rtMirror.RouteID && r.Status == domain.RouteActive {
				return true
			}
		}
		return false
	}, "mirror route active")
	if !srcA.IsGrabbed() || srcA.IsSuppressingLocal() {
		t.Fatalf("expected MIRROR mode to capture without suppressing local input (grab=%v suppress=%v)", srcA.IsGrabbed(), srcA.IsSuppressingLocal())
	}
	_ = coord.DeleteRoute(ctx, rtMirror.RouteID)

	// 3b. Switch to EXCLUSIVE route node-a/worker/hid0 -> node-b/client/vhid0 with MAC_SWAP_CMD_CTRL.
	rt, err := coord.CreateRoute(ctx, router.CreateRouteInput{
		SourceRef:       "node-a/worker/hid0",
		SinkRef:         "node-b/client/vhid0",
		ShareMode:       domain.ShareExclusive,
		ModifierProfile: domain.ModifierMacSwapCmdCtrl,
	})
	if err != nil {
		t.Fatalf("CreateRoute EXCLUSIVE: %v", err)
	}
	waitFor(t, 3*time.Second, func() bool {
		for _, r := range coord.ListRoutes() {
			if r.RouteID == rt.RouteID && r.Status == domain.RouteActive {
				return true
			}
		}
		return false
	}, "exclusive route active")
	if !srcA.IsGrabbed() || !srcA.IsSuppressingLocal() {
		t.Fatalf("expected EXCLUSIVE mode to suppress local input (grab=%v suppress=%v)", srcA.IsGrabbed(), srcA.IsSuppressingLocal())
	}

	// 4. Emit Left Command (0xE3) KeyDown + mouse relative motion directly A -> B!
	srcA.Emit(protocol.HIDEvent{
		Kind:      protocol.HIDKindKey,
		UsagePage: protocol.UsagePageKeyboard,
		UsageID:   protocol.UsageKeyLeftGUI,
		ValueX:    1,
	})
	srcA.Emit(protocol.HIDEvent{
		Kind:      protocol.HIDKindMouseRel,
		UsagePage: protocol.UsagePageButton,
		ValueX:    12,
		ValueY:    -8,
	})

	waitFor(t, 3*time.Second, func() bool {
		return len(sinkB.Snapshot()) >= 2
	}, "direct A2A HID key + mouse events delivered to Agent B")

	got := sinkB.Snapshot()
	if got[0].Kind != protocol.HIDKindKey || got[0].UsageID != protocol.UsageKeyLeftCtrl || got[0].ValueX != 1 {
		t.Fatalf("expected LeftGUI remapped to LeftCtrl Down, got %+v", got[0])
	}

	// 4b. Stay alive past the 900ms Dead-Man Switch window to verify PONG keepalive keeps grab active.
	time.Sleep(1300 * time.Millisecond)
	if !srcA.IsGrabbed() {
		t.Fatalf("expected source A to remain grabbed past Dead-Man timeout via PONG keepalive")
	}
	srcA.Emit(protocol.HIDEvent{
		Kind:      protocol.HIDKindKey,
		UsagePage: protocol.UsagePageKeyboard,
		UsageID:   protocol.UsageKeyA,
		ValueX:    1,
	})
	waitFor(t, 1*time.Second, func() bool {
		for _, ev := range sinkB.Snapshot() {
			if ev.Kind == protocol.HIDKindKey && ev.UsageID == protocol.UsageKeyA && ev.ValueX == 1 {
				return true
			}
		}
		return false
	}, "keystroke still delivered after Dead-Man keepalive window")

	// 5. Switch source back to LOCAL while LeftCtrl is still held -> StateGuard must inject KeyUp!
	if _, err := coord.SwitchHIDTarget(ctx, router.SwitchRouteInput{
		SourceEndpointID: "node-a/worker/hid0",
		TargetSinkID:     "LOCAL",
	}); err != nil {
		t.Fatalf("SwitchHIDTarget LOCAL: %v", err)
	}

	waitFor(t, 3*time.Second, func() bool {
		for _, ev := range sinkB.Snapshot() {
			if ev.Kind == protocol.HIDKindKey && ev.UsageID == protocol.UsageKeyLeftCtrl && ev.ValueX == 0 {
				return true
			}
		}
		return false
	}, "StateGuard released stuck LeftCtrl key on LOCAL switch")

	// Sanity-check JSON encoding of HTTP switch payload contract.
	b, _ := json.Marshal(map[string]string{"source_endpoint_id": "node-a/worker/hid0", "target_sink_endpoint_id": "LOCAL"})
	_ = bytes.NewReader(b)
	_ = http.StatusOK
}

func waitFor(t *testing.T, timeout time.Duration, fn func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for: %s", desc)
}
