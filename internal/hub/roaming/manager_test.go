package roaming_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"antport/internal/controlwire"
	"antport/internal/hub/api"
	"antport/internal/hub/domain"
	"antport/internal/hub/registry"
	"antport/internal/hub/roaming"
	"antport/internal/hub/router"
	"antport/internal/hub/store"
)

func setupRoamingTestEnv(t *testing.T) (context.Context, store.Repository, registry.Registry, router.Coordinator, roaming.Orchestrator, *httptest.Server) {
	t.Helper()
	ctx := context.Background()
	repo, err := store.NewFileRepository(filepath.Join(t.TempDir(), "hub"))
	if err != nil {
		t.Fatalf("NewFileRepository: %v", err)
	}
	t.Cleanup(func() { _ = repo.Close() })

	reg := registry.NewMemoryRegistry(repo)
	var roamMgr roaming.Orchestrator
	onRoute := func(evtType string, rt domain.Route) {
		if roamMgr != nil {
			roamMgr.HandleRouteEvent(ctx, evtType, rt)
		}
	}
	coord := router.NewCoordinator(reg, repo, nil, onRoute, nil)
	roamMgr = roaming.NewManager(roaming.Options{
		Registry:    reg,
		Repo:        repo,
		Coordinator: coord,
	})

	// Register 3 online hosts: PC-WIN (with V99 5.0 BT keyboard), freegate, MacBook.
	nodes := []domain.AgentNode{
		{
			NodeID:   "pc-win",
			Name:     "PC-WIN",
			OSType:   domain.OSWindows,
			Endpoints: []domain.Endpoint{
				{
					EndpointID:  "pc-win/worker/bt_f4ee254e466d",
					NodeID:      "pc-win",
					DeviceID:    "bt_f4ee254e466d",
					Name:        "V99 5.0",
					LogicalRole: domain.RoleWorker,
					MediaType:   domain.MediaHID,
					Direction:   domain.DirectionSource,
					Transport:   "BT_HID",
					State:       "IDLE",
					Metadata:    map[string]string{"mac": "F4:EE:25:4E:46:6D", "category": "keyboard"},
				},
				{
					EndpointID:  "pc-win/client/vhid0",
					NodeID:      "pc-win",
					DeviceID:    "vhid0",
					Name:        "Windows Virtual HID",
					LogicalRole: domain.RoleClient,
					MediaType:   domain.MediaHID,
					Direction:   domain.DirectionSink,
					Transport:   "WIN_SENDINPUT",
					State:       "IDLE",
				},
			},
			BluetoothDevices: []domain.BTDeviceInfo{
				{
					MAC:        "f4-ee-25-4e-46-6d",
					Name:       "V99 5.0",
					Category:   "keyboard",
					Connected:  true,
					Paired:     true,
					EndpointID: "pc-win/worker/bt_f4ee254e466d",
				},
				{
					MAC:       "11:22:33:44:55:66",
					Name:      "Non-Roaming BT Mouse",
					Category:  "mouse",
					Connected: true,
					Paired:    true,
				},
			},
		},
		{
			NodeID: "freegate",
			Name:   "freegate",
			OSType: domain.OSLinux,
			Endpoints: []domain.Endpoint{
				{
					EndpointID:  "freegate/client/vhid0",
					NodeID:      "freegate",
					DeviceID:    "vhid0",
					Name:        "Linux Virtual HID",
					LogicalRole: domain.RoleClient,
					MediaType:   domain.MediaHID,
					Direction:   domain.DirectionSink,
					Transport:   "UINPUT",
					State:       "IDLE",
				},
			},
		},
		{
			NodeID: "macbook",
			Name:   "MacBook",
			OSType: domain.OSDarwin,
			Endpoints: []domain.Endpoint{
				{
					EndpointID:  "macbook/client/vhid0",
					NodeID:      "macbook",
					DeviceID:    "vhid0",
					Name:        "macOS Virtual HID",
					LogicalRole: domain.RoleClient,
					MediaType:   domain.MediaHID,
					Direction:   domain.DirectionSink,
					Transport:   "MAC_CGPOST",
					State:       "IDLE",
				},
			},
		},
	}
	for _, n := range nodes {
		if err := reg.RegisterAgent(ctx, n); err != nil {
			t.Fatalf("RegisterAgent(%s): %v", n.NodeID, err)
		}
	}

	httpSrv := api.NewServer(api.Options{
		ListenAddr:  "127.0.0.1:0",
		Registry:    reg,
		Coordinator: coord,
		Roaming:     roamMgr,
		Repo:        repo,
	})
	_ = httpSrv
	return ctx, repo, reg, coord, roamMgr, nil
}

func TestRoamingStaticRandomMACFormat(t *testing.T) {
	for i := 0; i < 20; i++ {
		mac := domain.GenerateStaticRandomMAC()
		if len(mac) != 17 {
			t.Fatalf("unexpected MAC length: %s", mac)
		}
		first := mac[0]
		if !strings.ContainsRune("CDEF", rune(first)) {
			t.Fatalf("BLE Static Random Address high nibble must be C/D/E/F, got %s", mac)
		}
	}
}

func TestRoaming_Pool_Dedup_ConsumerSwitching_And_Handover(t *testing.T) {
	ctx, repo, reg, coord, mgr, _ := setupRoamingTestEnv(t)

	// 1. Onboard real V99 5.0 from PC-WIN into the standalone roaming pool.
	dev, err := mgr.OnboardDevice(ctx, roaming.OnboardRequest{
		DeviceMAC: "f4-ee-25-4e-46-6d",
		Name:      "V99 5.0 蓝牙键盘",
		Category:  "keyboard",
	})
	if err != nil {
		t.Fatalf("OnboardDevice: %v", err)
	}
	if dev.DeviceMAC != "F4:EE:25:4E:46:6D" {
		t.Fatalf("expected normalized MAC, got %s", dev.DeviceMAC)
	}
	if dev.ActiveAPNodeID != "pc-win" {
		t.Fatalf("expected pc-win as active AP, got %s", dev.ActiveAPNodeID)
	}
	if dev.RoamingTrack != domain.RoamingTrackBLE {
		t.Fatalf("expected BLE track for keyboard, got %s", dev.RoamingTrack)
	}
	if len(dev.SupportedAPs) != 3 {
		t.Fatalf("expected 3 supported APs, got %d", len(dev.SupportedAPs))
	}

	// 2. Verify deduplication strips ONLY V99 5.0 while keeping non-roaming BT mouse.
	pcWin, _ := reg.GetNode("pc-win")
	stripped := roaming.StripRoamingDevicesFromNode(pcWin, mgr.RoamingMACSet())
	if len(stripped.BluetoothDevices) != 1 || stripped.BluetoothDevices[0].MAC != "11:22:33:44:55:66" {
		t.Fatalf("expected only non-roaming BT mouse left after dedup, got %+v", stripped.BluetoothDevices)
	}

	// 3. Switch consumer arbitrarily: EXCLUSIVE freegate -> EXCLUSIVE macbook -> LOCAL pc-win -> MIRROR (freegate + macbook) -> release.
	dev, err = mgr.AssignConsumer(ctx, dev.DeviceID, roaming.AssignConsumerRequest{
		ConsumerNodeID: "freegate",
		ShareMode:      domain.ShareExclusive,
	})
	if err != nil {
		t.Fatalf("assign freegate: %v", err)
	}
	if len(dev.ConsumerBindings) != 1 || dev.ConsumerBindings[0].ConsumerNodeID != "freegate" || dev.ConsumerBindings[0].RouteID == 0 {
		t.Fatalf("expected remote route to freegate, got %+v", dev.ConsumerBindings)
	}
	firstRouteID := dev.ConsumerBindings[0].RouteID

	// Switch to MacBook (EXCLUSIVE): old route to freegate must be deleted!
	dev, err = mgr.AssignConsumer(ctx, dev.DeviceID, roaming.AssignConsumerRequest{
		ConsumerNodeID: "macbook",
		ShareMode:      domain.ShareExclusive,
	})
	if err != nil {
		t.Fatalf("switch to macbook: %v", err)
	}
	if len(dev.ConsumerBindings) != 1 || dev.ConsumerBindings[0].ConsumerNodeID != "macbook" {
		t.Fatalf("expected single binding to macbook, got %+v", dev.ConsumerBindings)
	}
	for _, rt := range coord.ListRoutes() {
		if rt.RouteID == firstRouteID {
			t.Fatalf("expected previous freegate route %d to be removed on EXCLUSIVE switch", firstRouteID)
		}
	}

	// Switch to self-consume on active AP (pc-win): no network route, Status=LOCAL.
	dev, err = mgr.AssignConsumer(ctx, dev.DeviceID, roaming.AssignConsumerRequest{
		ConsumerNodeID: "pc-win",
		ShareMode:      domain.ShareExclusive,
	})
	if err != nil {
		t.Fatalf("assign self-consume pc-win: %v", err)
	}
	if len(dev.ConsumerBindings) != 1 || dev.ConsumerBindings[0].Status != "LOCAL" || dev.ConsumerBindings[0].RouteID != 0 {
		t.Fatalf("expected LOCAL self-consume binding on pc-win, got %+v", dev.ConsumerBindings)
	}

	// MIRROR fan-out to freegate + macbook simultaneously.
	dev, err = mgr.AssignConsumer(ctx, dev.DeviceID, roaming.AssignConsumerRequest{
		ConsumerNodeID: "freegate",
		ShareMode:      domain.ShareMirror,
	})
	if err != nil {
		t.Fatalf("mirror freegate: %v", err)
	}
	dev, err = mgr.AssignConsumer(ctx, dev.DeviceID, roaming.AssignConsumerRequest{
		ConsumerNodeID: "macbook",
		ShareMode:      domain.ShareMirror,
	})
	if err != nil {
		t.Fatalf("mirror macbook: %v", err)
	}
	if len(dev.ConsumerBindings) != 2 {
		t.Fatalf("expected 2 MIRROR consumers, got %+v", dev.ConsumerBindings)
	}

	// Release all consumers.
	dev, err = mgr.AssignConsumer(ctx, dev.DeviceID, roaming.AssignConsumerRequest{
		Action:         "release",
		ConsumerNodeID: "NONE",
	})
	if err != nil {
		t.Fatalf("release all: %v", err)
	}
	if len(dev.ConsumerBindings) != 0 {
		t.Fatalf("expected empty consumer bindings after release, got %+v", dev.ConsumerBindings)
	}

	// Real device handover to an online AP without physical connection initiates M3.2 RF handover (HANDING_OVER).
	hoDev, err := mgr.HandoverDevice(ctx, dev.DeviceID, "freegate", "manual")
	if err != nil {
		t.Fatalf("HandoverDevice to online AP: %v", err)
	}
	if hoDev.State != domain.RoamingStateHandingOver || hoDev.PendingAPNodeID != "freegate" {
		t.Fatalf("expected HANDING_OVER pending freegate, got state=%s pending=%s", hoDev.State, hoDev.PendingAPNodeID)
	}

	// 4. Persistence check: reload manager from repo and confirm roaming device survived.
	reloaded := roaming.NewManager(roaming.Options{Registry: reg, Repo: repo, Coordinator: coord})
	list := reloaded.ListDevices()
	if len(list) != 1 || list[0].DeviceMAC != "F4:EE:25:4E:46:6D" {
		t.Fatalf("expected persisted roaming device after reload, got %+v", list)
	}

	// 5. Remove from roaming pool -> MAC leaves RoamingMACSet and reappears on node card.
	if err := mgr.RemoveDevice(ctx, dev.DeviceID); err != nil {
		t.Fatalf("RemoveDevice: %v", err)
	}
	if len(mgr.RoamingMACSet()) != 0 {
		t.Fatalf("expected empty roaming MAC set after removal")
	}
	afterRemove := roaming.StripRoamingDevicesFromNode(pcWin, mgr.RoamingMACSet())
	if len(afterRemove.BluetoothDevices) != 2 {
		t.Fatalf("expected both BT devices visible on node card after removal, got %d", len(afterRemove.BluetoothDevices))
	}
}

func TestRoaming_SimulatedDevice_Handover_And_RSSI(t *testing.T) {
	ctx, _, _, _, mgr, _ := setupRoamingTestEnv(t)

	dev, err := mgr.OnboardDevice(ctx, roaming.OnboardRequest{
		DeviceMAC:    "88:C9:E8:31:5B:9F",
		Name:         "WH-1000XM5",
		Category:     "headphone",
		Track:        domain.RoamingTrackClassic,
		Capabilities: domain.RoamingCapabilities{Multipoint: true, DualModeBLEAdv: true},
		Simulated:    true,
	})
	if err != nil {
		t.Fatalf("onboard simulated: %v", err)
	}
	if dev.MediaType != domain.MediaAudio || dev.RoamingTrack != domain.RoamingTrackClassic {
		t.Fatalf("unexpected simulated device type/track: %+v", dev)
	}

	// Bind consumer PC-WIN, then hand over active AP while keeping PC-WIN intact.
	dev, err = mgr.AssignConsumer(ctx, dev.DeviceID, roaming.AssignConsumerRequest{
		ConsumerNodeID: "pc-win",
		ShareMode:      domain.ShareExclusive,
	})
	if err != nil {
		t.Fatalf("assign simulated consumer: %v", err)
	}
	oldAP := dev.ActiveAPNodeID
	targetAP := "freegate"
	if oldAP == targetAP {
		targetAP = "macbook"
	}
	dev, err = mgr.HandoverDevice(ctx, dev.DeviceID, targetAP, "manual")
	if err != nil {
		t.Fatalf("simulated handover: %v", err)
	}
	if dev.ActiveAPNodeID != targetAP {
		t.Fatalf("expected active AP %s after handover, got %s", targetAP, dev.ActiveAPNodeID)
	}
	if len(dev.ConsumerBindings) != 1 || dev.ConsumerBindings[0].ConsumerNodeID != "pc-win" {
		t.Fatalf("expected consumer PC-WIN preserved across AP handover, got %+v", dev.ConsumerBindings)
	}

	// Ingest RSSI observations and check EMA smoothing.
	if _, err := mgr.IngestRSSI(ctx, []roaming.RssiObservation{
		{NodeID: targetAP, DeviceMAC: dev.DeviceMAC, RssiDBm: -50, Observed: time.Now()},
		{NodeID: targetAP, DeviceMAC: dev.DeviceMAC, RssiDBm: -80, Observed: time.Now()},
	}); err != nil {
		t.Fatalf("IngestRSSI: %v", err)
	}
	updated, _ := mgr.GetDevice(dev.DeviceID)
	for _, ap := range updated.SupportedAPs {
		if ap.NodeID == targetAP && ap.RssiDBm != -80 {
			t.Fatalf("expected latest raw RSSI -80, got %d", ap.RssiDBm)
		}
	}
}

func TestRoaming_HTTP_API_Dedup_And_Switch(t *testing.T) {
	ctx, repo, reg, coord, mgr, _ := setupRoamingTestEnv(t)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	baseURL := "http://" + addr
	srv := api.NewServer(api.Options{
		ListenAddr:  addr,
		Registry:    reg,
		Coordinator: coord,
		Roaming:     mgr,
		Repo:        repo,
	})
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("srv start: %v", err)
	}
	defer srv.Stop(ctx)

	// Wait briefly for server socket.
	var resp *http.Response
	for i := 0; i < 20; i++ {
		resp, err = http.Get(baseURL + "/api/v1/health")
		if err == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("health GET failed: %v", err)
	}
	resp.Body.Close()

	// 1. Before onboarding, PC-WIN has 2 Bluetooth devices.
	nodesBefore := getJSON[[]domain.AgentNode](t, baseURL+"/api/v1/nodes")
	pcWinBefore := findNode(t, nodesBefore, "pc-win")
	if len(pcWinBefore.BluetoothDevices) != 2 {
		t.Fatalf("expected 2 BT devices on pc-win before onboarding, got %d", len(pcWinBefore.BluetoothDevices))
	}

	// 2. Onboard V99 5.0 via REST.
	onboardBody, _ := json.Marshal(roaming.OnboardRequest{
		DeviceMAC: "f4-ee-25-4e-46-6d",
		Name:      "V99 5.0 蓝牙键盘",
		Category:  "keyboard",
	})
	r1, err := http.Post(baseURL+"/api/v1/roaming/devices/onboard", "application/json", bytes.NewReader(onboardBody))
	if err != nil || r1.StatusCode != http.StatusCreated {
		t.Fatalf("POST onboard failed: status=%v err=%v", r1, err)
	}
	var dev domain.RoamingDevice
	if err := json.NewDecoder(r1.Body).Decode(&dev); err != nil {
		t.Fatalf("decode onboard: %v", err)
	}
	r1.Body.Close()

	// 3. GET /api/v1/nodes and /api/v1/nodes/pc-win must deduplicate V99 5.0.
	nodesAfter := getJSON[[]domain.AgentNode](t, baseURL+"/api/v1/nodes")
	pcWinAfter := findNode(t, nodesAfter, "pc-win")
	if len(pcWinAfter.BluetoothDevices) != 1 || pcWinAfter.BluetoothDevices[0].MAC != "11:22:33:44:55:66" {
		t.Fatalf("expected V99 5.0 deduplicated from GET /api/v1/nodes, got %+v", pcWinAfter.BluetoothDevices)
	}
	pcWinSingle := getJSON[domain.AgentNode](t, baseURL+"/api/v1/nodes/pc-win")
	if len(pcWinSingle.BluetoothDevices) != 1 {
		t.Fatalf("expected V99 5.0 deduplicated from GET /api/v1/nodes/pc-win, got %d", len(pcWinSingle.BluetoothDevices))
	}

	// 4. GET /api/v1/roaming/devices shows V99 5.0 standalone.
	roamingList := getJSON[[]domain.RoamingDevice](t, baseURL+"/api/v1/roaming/devices")
	if len(roamingList) != 1 || roamingList[0].DeviceID != dev.DeviceID {
		t.Fatalf("expected V99 5.0 in GET /api/v1/roaming/devices, got %+v", roamingList)
	}

	// 5. Switch consumer to freegate via POST .../assign.
	assignBody, _ := json.Marshal(roaming.AssignConsumerRequest{
		ConsumerNodeID: "freegate",
		ShareMode:      domain.ShareExclusive,
	})
	r2, err := http.Post(baseURL+"/api/v1/roaming/devices/"+dev.DeviceID+"/assign", "application/json", bytes.NewReader(assignBody))
	if err != nil || r2.StatusCode != http.StatusOK {
		t.Fatalf("POST assign failed: status=%v err=%v", r2, err)
	}
	var assigned domain.RoamingDevice
	_ = json.NewDecoder(r2.Body).Decode(&assigned)
	r2.Body.Close()
	if len(assigned.ConsumerBindings) != 1 || assigned.ConsumerBindings[0].ConsumerNodeID != "freegate" {
		t.Fatalf("expected freegate assigned, got %+v", assigned.ConsumerBindings)
	}

	// 6. Real device handover to online unconnected AP returns 202 Accepted (HANDING_OVER + hint).
	hoBody, _ := json.Marshal(map[string]string{"target_ap_node_id": "freegate"})
	r3, err := http.Post(baseURL+"/api/v1/roaming/devices/"+dev.DeviceID+"/handover", "application/json", bytes.NewReader(hoBody))
	if err != nil || r3.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202 Accepted for M3.2 real AP handover initiation, got %v err=%v", r3, err)
	}
	var hoResp domain.RoamingDevice
	_ = json.NewDecoder(r3.Body).Decode(&hoResp)
	r3.Body.Close()
	if hoResp.State != domain.RoamingStateHandingOver || hoResp.PendingAPNodeID != "freegate" {
		t.Fatalf("expected HANDING_OVER pending freegate, got %+v", hoResp)
	}

	// 7. DELETE /api/v1/roaming/devices/{id} restores V99 5.0 under pc-win.
	delReq, _ := http.NewRequest(http.MethodDelete, baseURL+"/api/v1/roaming/devices/"+dev.DeviceID, nil)
	r4, err := http.DefaultClient.Do(delReq)
	if err != nil || r4.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE roaming device failed: %v err=%v", r4, err)
	}
	r4.Body.Close()

	nodesRestored := getJSON[[]domain.AgentNode](t, baseURL+"/api/v1/nodes")
	pcWinRestored := findNode(t, nodesRestored, "pc-win")
	if len(pcWinRestored.BluetoothDevices) != 2 {
		t.Fatalf("expected V99 5.0 restored on pc-win after delete, got %d", len(pcWinRestored.BluetoothDevices))
	}

	// 8. Verify GET/PUT /api/v1/roaming/config.
	cfg := getJSON[domain.RoamingClusterConfig](t, baseURL+"/api/v1/roaming/config")
	if cfg.BLEPolicy.ResolvedMode != domain.RoamingModeStaticRandom {
		t.Fatalf("expected static_random_optimal, got %s", cfg.BLEPolicy.ResolvedMode)
	}
	cfg.BLEPolicy.RSSIDropThresholdDBm = -82
	cfgBody, _ := json.Marshal(cfg)
	putReq, _ := http.NewRequest(http.MethodPut, baseURL+"/api/v1/roaming/config", bytes.NewReader(cfgBody))
	putReq.Header.Set("Content-Type", "application/json")
	r5, err := http.DefaultClient.Do(putReq)
	if err != nil || r5.StatusCode != http.StatusOK {
		t.Fatalf("PUT roaming/config failed: %v err=%v", r5, err)
	}
	r5.Body.Close()
}

func getJSON[T any](t *testing.T, url string) T {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s status=%d", url, resp.StatusCode)
	}
	var out T
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode %s: %v", url, err)
	}
	return out
}

func findNode(t *testing.T, nodes []domain.AgentNode, id string) domain.AgentNode {
	t.Helper()
	for _, n := range nodes {
		if n.NodeID == id {
			return n
		}
	}
	t.Fatalf("node %s not found in %+v", id, nodes)
	return domain.AgentNode{}
}

type fakeAPDispatcher struct {
	mu       sync.Mutex
	idCmds   map[string][]controlwire.ClusterIdentitySetPayload
	bonds    map[string][]controlwire.BondingStatePayload
	bondReqs map[string][]controlwire.BondingStateRequestPayload
	actions  map[string][]controlwire.RoamingAPActionPayload
}

func newFakeAPDispatcher() *fakeAPDispatcher {
	return &fakeAPDispatcher{
		idCmds:   make(map[string][]controlwire.ClusterIdentitySetPayload),
		bonds:    make(map[string][]controlwire.BondingStatePayload),
		bondReqs: make(map[string][]controlwire.BondingStateRequestPayload),
		actions:  make(map[string][]controlwire.RoamingAPActionPayload),
	}
}

func (f *fakeAPDispatcher) SendIdentityCommand(ctx context.Context, nodeID string, cmd controlwire.ClusterIdentitySetPayload) error {
	_ = ctx
	f.mu.Lock()
	defer f.mu.Unlock()
	f.idCmds[nodeID] = append(f.idCmds[nodeID], cmd)
	return nil
}

func (f *fakeAPDispatcher) SendBondingSync(ctx context.Context, nodeID string, payload controlwire.BondingStatePayload) error {
	_ = ctx
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bonds[nodeID] = append(f.bonds[nodeID], payload)
	return nil
}

func (f *fakeAPDispatcher) SendBondingRequest(ctx context.Context, nodeID string, req controlwire.BondingStateRequestPayload) error {
	_ = ctx
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bondReqs[nodeID] = append(f.bondReqs[nodeID], req)
	return nil
}

func (f *fakeAPDispatcher) SendAPAction(ctx context.Context, nodeID string, action controlwire.RoamingAPActionPayload) error {
	_ = ctx
	f.mu.Lock()
	defer f.mu.Unlock()
	f.actions[nodeID] = append(f.actions[nodeID], action)
	return nil
}

func TestM32_Vault_IdentityCommands_And_ClusterFormation(t *testing.T) {
	ctx := context.Background()
	vault, err := roaming.NewBondingVault(t.TempDir())
	if err != nil {
		t.Fatalf("NewBondingVault: %v", err)
	}
	orig := domain.BondingState{
		DeviceMAC:   "F4:EE:25:4E:46:6D",
		ClusterMAC:  "C2:4A:7E:91:3B:05",
		AddressType: "random",
		LTKHex:      "00112233445566778899AABBCCDDEEFF",
		IRKHex:      "FFEEDDCCBBAA99887766554433221100",
		EDIV:        19,
		ERand:       987654,
	}
	sealed, err := vault.Seal(orig)
	if err != nil {
		t.Fatalf("vault Seal: %v", err)
	}
	opened, err := vault.Open(sealed)
	if err != nil {
		t.Fatalf("vault Open: %v", err)
	}
	if opened.LTKHex != orig.LTKHex || opened.IRKHex != orig.IRKHex {
		t.Fatalf("vault round-trip mismatch: %+v", opened)
	}

	repo, err := store.NewFileRepository(filepath.Join(t.TempDir(), "hub"))
	if err != nil {
		t.Fatalf("NewFileRepository: %v", err)
	}
	defer repo.Close()
	reg := registry.NewMemoryRegistry(repo)
	disp := newFakeAPDispatcher()
	mgr := roaming.NewManager(roaming.Options{
		Registry:     reg,
		Repo:         repo,
		APDispatcher: disp,
		Vault:        vault,
	})

	_ = reg.RegisterAgent(ctx, domain.AgentNode{
		NodeID: "ap-study",
		Name:   "Study-AP",
		OSType: domain.OSLinux,
		BTAdapter: &domain.BTAdapterCapability{
			Available:        true,
			ControllerIndex:  0,
			NativeBDAddr:     "00:1A:7D:DA:71:11",
			ActiveBDAddr:     "00:1A:7D:DA:71:11",
			ActiveAddrType:   "public",
			CanSetStaticAddr: true,
			CanSetPublicAddr: true,
		},
	})
	_ = reg.RegisterAgent(ctx, domain.AgentNode{
		NodeID: "pc-win",
		Name:   "PC-WIN",
		OSType: domain.OSWindows,
		BTAdapter: &domain.BTAdapterCapability{
			Available:        true,
			NativeBDAddr:     "AA:BB:CC:11:22:33",
			ActiveBDAddr:     "AA:BB:CC:11:22:33",
			ActiveAddrType:   "public",
			CanSetStaticAddr: false,
			CanSetPublicAddr: false,
		},
	})

	if _, err := mgr.ApplyIdentityToNode(ctx, "ap-study", roaming.IdentityCommandRequest{
		Addr:     "12:34:56:78:9A:BC",
		AddrType: "random",
	}); err == nil {
		t.Fatalf("expected invalid Static Random MAC to be rejected")
	}

	clusterRes, err := mgr.ApplyClusterIdentity(ctx, nil, "C2:4A:7E:91:3B:05", "random")
	if err != nil {
		t.Fatalf("ApplyClusterIdentity: %v", err)
	}
	if len(clusterRes.Dispatched) != 1 || clusterRes.Dispatched[0] != "ap-study" {
		t.Fatalf("expected only ap-study dispatched, got %+v", clusterRes)
	}
	if _, skipped := clusterRes.Skipped["pc-win"]; !skipped {
		t.Fatalf("expected pc-win skipped, got %+v", clusterRes.Skipped)
	}

	mgr.HandleIdentityResult(ctx, "ap-study", controlwire.APIdentityResultPayload{
		OK:         true,
		TargetAddr: "C2:4A:7E:91:3B:05",
		AddrType:   "random",
		Adapter: domain.BTAdapterCapability{
			Available:        true,
			NativeBDAddr:     "00:1A:7D:DA:71:11",
			ActiveBDAddr:     "C2:4A:7E:91:3B:05",
			ActiveAddrType:   "random",
			CanSetStaticAddr: true,
			CanSetPublicAddr: true,
		},
	})
	apNode, _ := reg.GetNode("ap-study")
	if apNode.BTAdapter == nil || apNode.BTAdapter.ActiveBDAddr != "C2:4A:7E:91:3B:05" || apNode.BTAdapter.LastIdentityStatus != "OK" {
		t.Fatalf("expected ap-study adapter updated to OK C2:4A:7E:91:3B:05, got %+v", apNode.BTAdapter)
	}

	if _, err := mgr.ApplyIdentityToNode(ctx, "ap-study", roaming.IdentityCommandRequest{
		Addr:     "AA:BB:CC:11:22:33",
		AddrType: "public",
	}); err != nil {
		t.Fatalf("ApplyIdentityToNode public: %v", err)
	}
	if len(disp.idCmds["ap-study"]) != 2 || disp.idCmds["ap-study"][1].AddrType != "public" {
		t.Fatalf("expected second command to be public addr, got %+v", disp.idCmds["ap-study"])
	}

	// Regression check: ApplyClusterIdentity with public addr in auto mode MUST persist public + anchor_public_clone.
	if _, err := mgr.ApplyClusterIdentity(ctx, nil, "AA:BB:CC:11:22:33", "public"); err != nil {
		t.Fatalf("ApplyClusterIdentity public: %v", err)
	}
	persistedCfg := mgr.GetConfig()
	if persistedCfg.BLEPolicy.AddrType != "public" || persistedCfg.BLEPolicy.ResolvedMode != domain.RoamingModeAnchorPublic {
		t.Fatalf("expected public + anchor_public_clone preserved, got %+v", persistedCfg.BLEPolicy)
	}

	// Regression check: onboarding a BLE peripheral MUST NOT copy AP cluster's "public" addr_type into peripheral bonding state.
	onb, err := mgr.OnboardDevice(ctx, roaming.OnboardRequest{
		DeviceMAC: "F4:EE:25:4E:47:6D",
		Name:      "V99 5.0",
		Category:  "keyboard",
		Track:     domain.RoamingTrackBLE,
		Simulated: true,
	})
	if err != nil {
		t.Fatalf("OnboardDevice regression: %v", err)
	}
	if onb.BLEBondingState != nil && onb.BLEBondingState.AddrType == "public" {
		t.Fatalf("peripheral bonding addr_type must not inherit cluster AP public addr_type: %+v", onb.BLEBondingState)
	}
}

func TestM32_BLE_BiddingStateMachine_WinnerAndFallback(t *testing.T) {
	ctx := context.Background()
	repo, _ := store.NewFileRepository(filepath.Join(t.TempDir(), "hub"))
	defer repo.Close()
	reg := registry.NewMemoryRegistry(repo)
	disp := newFakeAPDispatcher()
	mgr := roaming.NewManager(roaming.Options{
		Registry:     reg,
		Repo:         repo,
		APDispatcher: disp,
	})

	cfg := mgr.GetConfig()
	cfg.BLEPolicy.RSSIDropThresholdDBm = -75
	cfg.BLEPolicy.DropHoldSeconds = 1
	cfg.BLEPolicy.BidWindowMS = 80
	cfg.BLEPolicy.RoamCooldownSeconds = 1
	_, _ = mgr.UpdateConfig(ctx, cfg)

	for _, id := range []string{"ap-1", "ap-2", "ap-3"} {
		_ = reg.RegisterAgent(ctx, domain.AgentNode{NodeID: id, Name: id, OSType: domain.OSLinux})
	}
	dev, err := mgr.OnboardDevice(ctx, roaming.OnboardRequest{
		DeviceMAC:      "F4:EE:25:4E:46:6D",
		Name:           "V99 5.0",
		Category:       "keyboard",
		Track:          domain.RoamingTrackBLE,
		ActiveAPNodeID: "ap-1",
		APNodeIDs:      []string{"ap-1", "ap-2", "ap-3"},
		Simulated:      true,
	})
	if err != nil {
		t.Fatalf("OnboardDevice: %v", err)
	}

	if err := mgr.SaveAndSyncBondingState(ctx, dev.DeviceID, domain.BondingState{
		LTKHex: "00112233445566778899AABBCCDDEEFF",
		IRKHex: "FFEEDDCCBBAA99887766554433221100",
	}); err != nil {
		t.Fatalf("SaveAndSyncBondingState: %v", err)
	}
	if len(disp.bonds["ap-2"]) != 1 || len(disp.bonds["ap-3"]) != 1 {
		t.Fatalf("expected bonding state fanned out to all APs, got %+v", disp.bonds)
	}

	t0 := time.Now().UTC()
	// Feed sustained weak readings so the EMA filter (alpha=0.35) genuinely drops below -75 dBm and holds > 1s.
	for i := 0; i < 6; i++ {
		_, _ = mgr.IngestRSSI(ctx, []roaming.RssiObservation{{NodeID: "ap-1", DeviceMAC: dev.DeviceMAC, RssiDBm: -90, Observed: t0.Add(time.Duration(i*500) * time.Millisecond)}})
	}

	mgr.HandleBidReport(ctx, "ap-2", controlwire.RoamingBidReportPayload{DeviceID: dev.DeviceID, DeviceMAC: dev.DeviceMAC, RssiDBm: -69})
	mgr.HandleBidReport(ctx, "ap-3", controlwire.RoamingBidReportPayload{DeviceID: dev.DeviceID, DeviceMAC: dev.DeviceMAC, RssiDBm: -51})

	time.Sleep(180 * time.Millisecond)
	after, _ := mgr.GetDevice(dev.DeviceID)
	if after.ActiveAPNodeID != "ap-3" {
		t.Fatalf("expected ap-3 to win BLE bid handover, got %s", after.ActiveAPNodeID)
	}
	disp.mu.Lock()
	if len(disp.actions["ap-1"]) == 0 || disp.actions["ap-1"][0].Action != "DISCONNECT_AND_BLOCK" {
		disp.mu.Unlock()
		t.Fatalf("expected DISCONNECT_AND_BLOCK sent to ap-1, got %+v", disp.actions["ap-1"])
	}
	if len(disp.actions["ap-3"]) < 2 || disp.actions["ap-3"][len(disp.actions["ap-3"])-1].Action != "CONNECT_DEVICE" {
		disp.mu.Unlock()
		t.Fatalf("expected PREHEAT_SCAN + CONNECT_DEVICE sent to winning ap-3, got %+v", disp.actions["ap-3"])
	}
	disp.mu.Unlock()

	// Fallback check: wait past cooldown, trigger drop with ZERO bids -> ap-3 stays active and receives UNBLOCK.
	time.Sleep(1050 * time.Millisecond)
	t1 := time.Now().UTC()
	for i := 0; i < 6; i++ {
		_, _ = mgr.IngestRSSI(ctx, []roaming.RssiObservation{{NodeID: "ap-3", DeviceMAC: dev.DeviceMAC, RssiDBm: -92, Observed: t1.Add(time.Duration(i*500) * time.Millisecond)}})
	}
	time.Sleep(180 * time.Millisecond)
	afterFB, _ := mgr.GetDevice(dev.DeviceID)
	if afterFB.ActiveAPNodeID != "ap-3" {
		t.Fatalf("expected ap-3 retained on empty bid fallback, got %s", afterFB.ActiveAPNodeID)
	}
	disp.mu.Lock()
	lastAction := disp.actions["ap-3"][len(disp.actions["ap-3"])-1].Action
	disp.mu.Unlock()
	if lastAction != "UNBLOCK" {
		t.Fatalf("expected UNBLOCK fallback action on ap-3, got %s", lastAction)
	}
}

func TestAutoBondingSync_RequestUploadAndFanOut(t *testing.T) {
	ctx := context.Background()
	vault, _ := roaming.NewBondingVault(t.TempDir())
	repo, _ := store.NewFileRepository(filepath.Join(t.TempDir(), "hub"))
	defer repo.Close()
	reg := registry.NewMemoryRegistry(repo)
	disp := newFakeAPDispatcher()
	mgr := roaming.NewManager(roaming.Options{
		Registry:     reg,
		Repo:         repo,
		APDispatcher: disp,
		Vault:        vault,
	})

	_ = reg.RegisterAgent(ctx, domain.AgentNode{
		NodeID: "ap-a",
		Name:   "AP-A",
		OSType: domain.OSLinux,
		BluetoothDevices: []domain.BTDeviceInfo{
			{MAC: "F4:EE:25:4E:46:6D", Name: "V99 5.0", Category: "keyboard", Connected: true, Paired: true, EndpointID: "ap-a/worker/bt1"},
		},
	})
	_ = reg.RegisterAgent(ctx, domain.AgentNode{NodeID: "ap-b", Name: "AP-B", OSType: domain.OSLinux})

	dev, err := mgr.OnboardDevice(ctx, roaming.OnboardRequest{
		DeviceMAC: "F4:EE:25:4E:46:6D",
		Name:      "V99 5.0",
		Category:  "keyboard",
		Track:     domain.RoamingTrackBLE,
	})
	if err != nil {
		t.Fatalf("OnboardDevice: %v", err)
	}

	// OnboardDevice automatically triggers RequestAutoSyncBonding on ap-a.
	time.Sleep(80 * time.Millisecond)
	disp.mu.Lock()
	reqCount := len(disp.bondReqs["ap-a"])
	disp.mu.Unlock()
	if reqCount != 1 {
		t.Fatalf("expected automatic BONDING_STATE_REQUEST sent to ap-a, got %d", reqCount)
	}

	// Simulate ap-a uploading extracted pairing info -> hub encrypts & fans out ONLY to ap-b.
	mgr.HandleBondingUpload(ctx, "ap-a", controlwire.BondingStatePayload{
		DeviceID: dev.DeviceID,
		State: domain.BondingState{
			DeviceMAC:   dev.DeviceMAC,
			AddressType: "random",
			LTKHex:      "00112233445566778899AABBCCDDEEFF",
			IRKHex:      "FFEEDDCCBBAA99887766554433221100",
		},
	})
	disp.mu.Lock()
	syncToB := len(disp.bonds["ap-b"])
	syncToA := len(disp.bonds["ap-a"])
	disp.mu.Unlock()
	if syncToB != 1 || syncToA != 0 {
		t.Fatalf("expected fan-out to ap-b only (ap-b=%d ap-a=%d)", syncToB, syncToA)
	}
	after, _ := mgr.GetDevice(dev.DeviceID)
	if after.BondingSyncStatus != "SYNCED" {
		t.Fatalf("expected SYNCED status, got %s (err=%s)", after.BondingSyncStatus, after.BondingSyncError)
	}

	// Error upload surfaces honest human-readable failure message.
	mgr.HandleBondingUpload(ctx, "ap-a", controlwire.BondingStatePayload{
		DeviceID: dev.DeviceID,
		Error:    "Windows 需要以 SYSTEM 系统服务运行 ant-agent",
	})
	afterErr, _ := mgr.GetDevice(dev.DeviceID)
	if afterErr.BondingSyncStatus != "FAILED" || afterErr.BondingSyncError == "" {
		t.Fatalf("expected FAILED status with error, got %+v", afterErr)
	}

	// PushCachedBonding re-pushes the vaulted key to all online APs without re-reading ap-a.
	if err := mgr.PushCachedBonding(ctx, dev.DeviceID); err != nil {
		t.Fatalf("PushCachedBonding: %v", err)
	}
	disp.mu.Lock()
	pushedA := len(disp.bonds["ap-a"])
	pushedB := len(disp.bonds["ap-b"])
	disp.mu.Unlock()
	if pushedA != 1 || pushedB != 2 {
		t.Fatalf("expected vaulted key pushed to both APs (ap-a=%d ap-b=%d)", pushedA, pushedB)
	}
	afterPush, _ := mgr.GetDevice(dev.DeviceID)
	if afterPush.BondingSyncStatus != "SYNCED" || afterPush.BondingSyncError != "" {
		t.Fatalf("expected SYNCED with cleared error after PushCachedBonding, got %+v", afterPush)
	}

	// Remove and re-add the same MAC: existing vaulted key must be preserved, marked SYNCED,
	// and MUST NOT trigger another automatic BONDING_STATE_REQUEST.
	disp.mu.Lock()
	reqsBefore := len(disp.bondReqs["ap-a"])
	disp.mu.Unlock()
	if err := mgr.RemoveDevice(ctx, dev.DeviceID); err != nil {
		t.Fatalf("RemoveDevice: %v", err)
	}
	readded, err := mgr.OnboardDevice(ctx, roaming.OnboardRequest{
		DeviceMAC: "F4:EE:25:4E:46:6D",
		Name:      "V99 5.0",
		Category:  "keyboard",
		Track:     domain.RoamingTrackBLE,
	})
	if err != nil {
		t.Fatalf("re-OnboardDevice: %v", err)
	}
	if readded.BondingSyncStatus != "SYNCED" {
		t.Fatalf("expected SYNCED immediately on re-add, got %s", readded.BondingSyncStatus)
	}
	for _, ap := range readded.SupportedAPs {
		if !ap.KeySynced {
			t.Fatalf("expected ap %s KeySynced=true on re-add, got %+v", ap.NodeID, readded.SupportedAPs)
		}
	}
	if readded.BLEBondingState == nil || readded.BLEBondingState.AddrType != "random" {
		t.Fatalf("expected cached addr_type=random restored on re-add, got %+v", readded.BLEBondingState)
	}
	time.Sleep(80 * time.Millisecond)
	disp.mu.Lock()
	reqsAfter := len(disp.bondReqs["ap-a"])
	disp.mu.Unlock()
	if reqsAfter != reqsBefore {
		t.Fatalf("expected no duplicate auto bonding request on re-add (before=%d after=%d)", reqsBefore, reqsAfter)
	}
}

func TestHandover_DispatchesDisconnectAndBlockToWindowsAP(t *testing.T) {
	ctx := context.Background()
	repo, _ := store.NewFileRepository(filepath.Join(t.TempDir(), "hub"))
	defer repo.Close()
	reg := registry.NewMemoryRegistry(repo)
	disp := newFakeAPDispatcher()
	mgr := roaming.NewManager(roaming.Options{
		Registry:     reg,
		Repo:         repo,
		APDispatcher: disp,
	})

	_ = reg.RegisterAgent(ctx, domain.AgentNode{
		NodeID: "pc-win",
		Name:   "PC-WIN",
		OSType: domain.OSWindows,
		BluetoothDevices: []domain.BTDeviceInfo{
			{MAC: "F4:EE:25:4E:48:6D", Name: "V99 5.0", Category: "keyboard", Connected: true, Paired: true, EndpointID: "pc-win/worker/bt1"},
		},
	})
	_ = reg.RegisterAgent(ctx, domain.AgentNode{
		NodeID: "freegate",
		Name:   "freegate",
		OSType: domain.OSLinux,
	})

	dev, err := mgr.OnboardDevice(ctx, roaming.OnboardRequest{
		DeviceMAC: "F4:EE:25:4E:48:6D",
		Name:      "V99 5.0",
		Category:  "keyboard",
		Track:     domain.RoamingTrackBLE,
	})
	if err != nil {
		t.Fatalf("OnboardDevice: %v", err)
	}
	ho, err := mgr.HandoverDevice(ctx, dev.DeviceID, "freegate", "manual")
	if err != nil {
		t.Fatalf("HandoverDevice: %v", err)
	}
	if ho.State != domain.RoamingStateHandingOver || ho.PendingAPNodeID != "freegate" {
		t.Fatalf("expected HANDING_OVER pending freegate, got %+v", ho)
	}
	disp.mu.Lock()
	winActs := append([]controlwire.RoamingAPActionPayload(nil), disp.actions["pc-win"]...)
	linuxActs := append([]controlwire.RoamingAPActionPayload(nil), disp.actions["freegate"]...)
	disp.mu.Unlock()
	if len(winActs) != 1 || winActs[0].Action != "DISCONNECT_AND_BLOCK" {
		t.Fatalf("expected DISCONNECT_AND_BLOCK dispatched to Windows pc-win, got %+v", winActs)
	}
	if len(linuxActs) != 1 || linuxActs[0].Action != "CONNECT_DEVICE" {
		t.Fatalf("expected direct CONNECT_DEVICE (no blocking PREHEAT_SCAN) on freegate, got %+v", linuxActs)
	}

	// Simulate two back-to-back node events reporting freegate connected; handover finalization
	// must be deduplicated so only one route is created (avoiding SetDeviceGrab EBUSY).
	_ = reg.RegisterAgent(ctx, domain.AgentNode{
		NodeID: "freegate",
		Name:   "freegate",
		OSType: domain.OSLinux,
		Endpoints: []domain.Endpoint{
			{
				EndpointID:  "freegate/worker/bt_f4ee254e486d",
				NodeID:      "freegate",
				DeviceID:    "bt_f4ee254e486d",
				Name:        "V99 5.0",
				LogicalRole: domain.RoleWorker,
				MediaType:   domain.MediaHID,
				Direction:   domain.DirectionSource,
				Transport:   "BT_HID",
				State:       "IDLE",
				Metadata:    map[string]string{"mac": "F4:EE:25:4E:48:6D", "category": "keyboard"},
			},
		},
		BluetoothDevices: []domain.BTDeviceInfo{
			{MAC: "F4:EE:25:4E:48:6D", Name: "V99 5.0", Category: "keyboard", Connected: true, Paired: true, EndpointID: "freegate/worker/bt_f4ee254e486d"},
		},
	})
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			mgr.HandleNodeEvent(ctx, registry.TopologyEvent{Type: "node.updated", NodeID: "freegate"})
		}()
	}
	wg.Wait()
	time.Sleep(80 * time.Millisecond)
	finalDev, _ := mgr.GetDevice(dev.DeviceID)
	if finalDev.ActiveAPNodeID != "freegate" || finalDev.PendingAPNodeID != "" || finalDev.State != domain.RoamingStateConnected {
		t.Fatalf("expected finalized handover to freegate, got %+v", finalDev)
	}

	// GATT quality observations from Windows must NOT fake HasRSSI / RssiDBm.
	if _, err := mgr.IngestRSSI(ctx, []roaming.RssiObservation{{
		NodeID:         "pc-win",
		DeviceMAC:      dev.DeviceMAC,
		HasRSSI:        false,
		HasGattQuality: true,
		GattRTTMS:      28.4,
		GattLossPct:    5.0,
		GattProbeCount: 20,
		Observed:       time.Now().UTC(),
	}}); err != nil {
		t.Fatalf("IngestRSSI gatt quality: %v", err)
	}
	afterGatt, _ := mgr.GetDevice(dev.DeviceID)
	for _, ap := range afterGatt.SupportedAPs {
		if ap.NodeID == "pc-win" {
			if ap.HasRSSI {
				t.Fatalf("Windows GATT probe must not set HasRSSI=true: %+v", ap)
			}
			if !ap.HasGattQuality || ap.GattRTTMS != 28.4 || ap.GattLossPct != 5.0 || ap.GattProbeCount != 20 {
				t.Fatalf("unexpected GATT quality fields on pc-win: %+v", ap)
			}
		}
	}

	// Regression: GattProbePaused=true with HasGattQuality=false and HasRSSI=false
	// MUST NOT be misinterpreted as RSSI 0 dBm!
	if _, err := mgr.IngestRSSI(ctx, []roaming.RssiObservation{{
		NodeID:          "pc-win",
		DeviceMAC:       dev.DeviceMAC,
		HasRSSI:         false,
		HasGattQuality:  false,
		GattProbePaused: true,
		Observed:        time.Now().UTC(),
	}}); err != nil {
		t.Fatalf("IngestRSSI paused: %v", err)
	}
	afterPaused, _ := mgr.GetDevice(dev.DeviceID)
	for _, ap := range afterPaused.SupportedAPs {
		if ap.NodeID == "pc-win" && (ap.HasRSSI || ap.HasGattQuality || !ap.GattProbePaused) {
			t.Fatalf("expected paused Windows AP with HasRSSI=false HasGattQuality=false GattProbePaused=true, got %+v", ap)
		}
	}
}

func TestStableDeviceID_AutoMigrateOnRepair_And_CollisionGuard(t *testing.T) {
	ctx := context.Background()
	repo, _ := store.NewFileRepository(filepath.Join(t.TempDir(), "hub"))
	defer repo.Close()
	reg := registry.NewMemoryRegistry(repo)
	disp := newFakeAPDispatcher()
	mgr := roaming.NewManager(roaming.Options{
		Registry:     reg,
		Repo:         repo,
		APDispatcher: disp,
	})

	_ = reg.RegisterAgent(ctx, domain.AgentNode{
		NodeID: "pc-win",
		Name:   "PC-WIN",
		OSType: domain.OSWindows,
		BluetoothDevices: []domain.BTDeviceInfo{
			{MAC: "F4:EE:25:4E:48:6D", Name: "V99 5.0", Category: "keyboard", Connected: true, Paired: true, VendorID: "3151", ProductID: "5027", EndpointID: "pc-win/worker/bt1"},
		},
	})
	_ = reg.RegisterAgent(ctx, domain.AgentNode{NodeID: "freegate", Name: "freegate", OSType: domain.OSLinux})

	dev, err := mgr.OnboardDevice(ctx, roaming.OnboardRequest{
		DeviceMAC: "F4:EE:25:4E:48:6D",
		Name:      "V99 5.0",
		Category:  "keyboard",
		Track:     domain.RoamingTrackBLE,
	})
	if err != nil {
		t.Fatalf("OnboardDevice: %v", err)
	}
	if dev.IDSource != "pnp" || dev.ModelKey != "3151:5027:v99 5.0" {
		t.Fatalf("expected pnp stable ID, got id=%s src=%s mk=%s", dev.DeviceID, dev.IDSource, dev.ModelKey)
	}

	// Simulate V99 5.0 re-pairing on Windows with incremented MAC 48:6D -> 49:6D (old MAC disconnected).
	_ = reg.RegisterAgent(ctx, domain.AgentNode{
		NodeID: "pc-win",
		Name:   "PC-WIN",
		OSType: domain.OSWindows,
		BluetoothDevices: []domain.BTDeviceInfo{
			{MAC: "F4:EE:25:4E:49:6D", Name: "V99 5.0", Category: "keyboard", Connected: true, Paired: true, VendorID: "023151", ProductID: "5027", EndpointID: "pc-win/worker/bt2"},
		},
	})
	mgr.HandleNodeEvent(ctx, registry.TopologyEvent{Type: "node.updated", NodeID: "pc-win"})
	time.Sleep(50 * time.Millisecond)

	migrated, ok := mgr.GetDevice(dev.DeviceID)
	if !ok {
		t.Fatalf("expected same stable DeviceID %s preserved after MAC change", dev.DeviceID)
	}
	if migrated.DeviceMAC != "F4:EE:25:4E:49:6D" || len(migrated.KnownMACs) != 1 || migrated.KnownMACs[0] != "F4:EE:25:4E:48:6D" {
		t.Fatalf("expected MAC migrated 48:6D->49:6D with KnownMACs history, got %+v", migrated)
	}

	// GATT telemetry for the new MAC (49:6D) must land on the SAME stable device card.
	_, _ = mgr.IngestRSSI(ctx, []roaming.RssiObservation{{
		NodeID:         "pc-win",
		DeviceMAC:      "F4:EE:25:4E:49:6D",
		HasGattQuality: true,
		GattRTTMS:      31.5,
		GattLossPct:    0,
		GattProbeCount: 5,
	}})
	afterGatt, _ := mgr.GetDevice(dev.DeviceID)
	if !afterGatt.SupportedAPs[0].HasGattQuality || afterGatt.SupportedAPs[0].GattRTTMS != 31.5 {
		t.Fatalf("expected GATT update mapped to migrated device, got %+v", afterGatt.SupportedAPs)
	}

	// Collision guard: a SECOND identical V99 5.0 online simultaneously must NOT steal the first ID.
	_ = reg.RegisterAgent(ctx, domain.AgentNode{
		NodeID: "freegate",
		Name:   "freegate",
		OSType: domain.OSLinux,
		BluetoothDevices: []domain.BTDeviceInfo{
			{MAC: "F4:EE:25:4E:99:AA", Name: "V99 5.0", Category: "keyboard", Connected: true, Paired: true, VendorID: "3151", ProductID: "5027", EndpointID: "freegate/worker/bt9"},
		},
	})
	second, err := mgr.OnboardDevice(ctx, roaming.OnboardRequest{
		DeviceMAC: "F4:EE:25:4E:99:AA",
		Name:      "V99 5.0",
		Category:  "keyboard",
		Track:     domain.RoamingTrackBLE,
	})
	if err != nil {
		t.Fatalf("OnboardDevice second unit: %v", err)
	}
	if second.DeviceID == dev.DeviceID || second.IDSource != "mac" {
		t.Fatalf("expected simultaneous duplicate VID:PID disambiguated by MAC, got first=%s second=%s src=%s", dev.DeviceID, second.DeviceID, second.IDSource)
	}
}
