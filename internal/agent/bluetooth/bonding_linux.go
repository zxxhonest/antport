//go:build linux && !no_bt_roam

package bluetooth

import (
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"antport/internal/hub/domain"
)

const defaultBlueZDir = "/var/lib/bluetooth"

// SyncLocalBondingState writes synced BLE pairing state into BlueZ storage under both the
// cluster MAC and active adapter MAC, then refreshes kernel keys via mgmt socket.
func SyncLocalBondingState(stateDir string, st domain.BondingState) error {
	devMAC := domain.NormalizeMAC(st.DeviceMAC)
	if devMAC == "" {
		return fmt.Errorf("bonding sync requires device_mac")
	}

	cap := ProbeLocalAdapter(stateDir)
	targets := make([]string, 0, 2)
	addTarget := func(m string) {
		n := domain.NormalizeMAC(m)
		if n == "" {
			return
		}
		for _, ex := range targets {
			if ex == n {
				return
			}
		}
		targets = append(targets, n)
	}
	addTarget(st.ClusterMAC)
	if cap.Available {
		addTarget(cap.ActiveBDAddr)
	}
	if len(targets) == 0 {
		return fmt.Errorf("no target adapter MAC available for bonding sync")
	}

	infoText := FormatBlueZInfo(st)
	for _, cMAC := range targets {
		devDir := filepath.Join(defaultBlueZDir, cMAC, devMAC)
		if err := os.MkdirAll(devDir, 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(devDir, "info"), []byte(infoText), 0o600); err != nil {
			return err
		}
		slog.Info("wrote BlueZ bonding info",
			"adapter_mac", cMAC,
			"device_mac", devMAC,
			"info_addr_type", BlueZInfoAddrType(st.AddressType),
			"has_ltk", st.LTKHex != "",
			"has_irk", st.IRKHex != "",
			"ediv", st.EDIV,
			"erand", st.ERand,
			"authenticated", st.Authenticated,
		)
		if len(st.GATTCache) > 0 {
			cacheDir := filepath.Join(defaultBlueZDir, cMAC, "cache")
			if err := os.MkdirAll(cacheDir, 0o700); err == nil {
				_ = os.WriteFile(filepath.Join(cacheDir, devMAC), st.GATTCache, 0o600)
			}
		}
	}

	if !cap.Available {
		return nil
	}
	// BlueZ bluetoothd only loads /var/lib/bluetooth/<adapter>/<device>/info at startup,
	// so restart bluetooth.service (if present) after writing synced bonding files so
	// bluetoothd creates the Device1 object and activates HID-over-GATT (HoG).
	// When restart succeeds, let bluetoothd load all bonded devices atomically instead of
	// overwriting the entire kernel key table with a single-device MGMT_OP_LOAD_LONG_TERM_KEYS call.
	// If our VHCI proxy is running, it automatically re-injects 0xFC1A on the ensuing HCI_Reset.
	if sysctl, err := exec.LookPath("systemctl"); err == nil {
		if out, rerr := exec.Command(sysctl, "restart", "bluetooth.service").CombinedOutput(); rerr != nil {
			slog.Warn("failed to restart bluetooth.service after bonding sync; falling back to direct mgmt load", "err", rerr, "out", string(out))
		} else {
			slog.Info("restarted bluetooth.service to load synced pairing info", "device_mac", devMAC)
			return nil
		}
	}
	mc, err := openMgmtSocket(0)
	if err != nil {
		return err
	}
	defer mc.Close()
	if st.LTKHex != "" {
		if err := mc.LoadLongTermKeys(cap.ControllerIndex, []domain.BondingState{st}); err != nil {
			return err
		}
	}
	if st.IRKHex != "" {
		if err := mc.LoadIRKs(cap.ControllerIndex, []domain.BondingState{st}); err != nil {
			return err
		}
	}
	return nil
}

// ReadLocalBondingState reads BlueZ pairing info and GATT handle cache for deviceMAC.
// If clusterMAC is empty or does not contain the device directory (e.g., device paired
// under factory MAC before cluster address change), it automatically searches all
// adapter directories under /var/lib/bluetooth/.
func ReadLocalBondingState(clusterMAC, deviceMAC string) (domain.BondingState, error) {
	dMAC := domain.NormalizeMAC(deviceMAC)
	if dMAC == "" {
		return domain.BondingState{}, fmt.Errorf("device_mac is required")
	}

	candidates := make([]string, 0, 4)
	if cMAC := domain.NormalizeMAC(clusterMAC); cMAC != "" {
		candidates = append(candidates, cMAC)
	}
	if entries, err := os.ReadDir(defaultBlueZDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			name := domain.NormalizeMAC(e.Name())
			if strings.Count(name, ":") == 5 {
				candidates = append(candidates, name)
			}
		}
	}

	var foundCMAC string
	var raw []byte
	for _, cMAC := range candidates {
		infoPath := filepath.Join(defaultBlueZDir, cMAC, dMAC, "info")
		if b, err := os.ReadFile(infoPath); err == nil {
			raw = b
			foundCMAC = cMAC
			break
		}
	}
	if len(raw) == 0 {
		return domain.BondingState{}, fmt.Errorf("未在本机 BlueZ 配对目录中找到设备 %s 的配对信息（请先完成配对）", dMAC)
	}

	st, err := ParseBlueZInfo(string(raw))
	if err != nil {
		return domain.BondingState{}, err
	}
	st.ClusterMAC = foundCMAC
	st.DeviceMAC = dMAC
	if cache, cerr := os.ReadFile(filepath.Join(defaultBlueZDir, foundCMAC, "cache", dMAC)); cerr == nil {
		st.GATTCache = cache
	}
	return st, nil
}
