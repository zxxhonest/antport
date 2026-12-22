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
	"testing"
	"time"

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

	// Real device handover to an AP without physical connection must return ErrHandoverNotReady in M3.1.
	if _, err := mgr.HandoverDevice(ctx, dev.DeviceID, "freegate", "manual"); err == nil {
		t.Fatalf("expected ErrHandoverNotReady when handing over real device to unattached AP in M3.1")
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

	// 6. Real device handover to unconnected AP returns 409 Conflict cleanly.
	hoBody, _ := json.Marshal(map[string]string{"target_ap_node_id": "freegate"})
	r3, err := http.Post(baseURL+"/api/v1/roaming/devices/"+dev.DeviceID+"/handover", "application/json", bytes.NewReader(hoBody))
	if err != nil || r3.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 Conflict for unconnected real AP handover, got %v err=%v", r3, err)
	}
	r3.Body.Close()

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
