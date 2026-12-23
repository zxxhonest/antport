//go:build linux

package bluetooth

import (
	"fmt"
	"os"
	"path/filepath"

	"antport/internal/hub/domain"
)

const defaultBlueZDir = "/var/lib/bluetooth"

// SyncLocalBondingState writes synced BLE LTK/IRK/GATT Cache into BlueZ storage and refreshes
// kernel keys via MGMT_OP_LOAD_LONG_TERM_KEYS (0x0013) and MGMT_OP_LOAD_IRKS (0x0030).
func SyncLocalBondingState(stateDir string, st domain.BondingState) error {
	clusterMAC := domain.NormalizeMAC(st.ClusterMAC)
	devMAC := domain.NormalizeMAC(st.DeviceMAC)
	if clusterMAC == "" || devMAC == "" {
		return fmt.Errorf("bonding sync requires cluster_mac and device_mac")
	}

	devDir := filepath.Join(defaultBlueZDir, clusterMAC, devMAC)
	if err := os.MkdirAll(devDir, 0o700); err != nil {
		return err
	}
	infoText := FormatBlueZInfo(st)
	if err := os.WriteFile(filepath.Join(devDir, "info"), []byte(infoText), 0o600); err != nil {
		return err
	}
	if len(st.GATTCache) > 0 {
		cacheDir := filepath.Join(defaultBlueZDir, clusterMAC, "cache")
		if err := os.MkdirAll(cacheDir, 0o700); err == nil {
			_ = os.WriteFile(filepath.Join(cacheDir, devMAC), st.GATTCache, 0o600)
		}
	}

	cap := ProbeLocalAdapter(stateDir)
	if !cap.Available {
		return nil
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

// ReadLocalBondingState reads BlueZ info and GATT handle cache for a bonded peripheral.
func ReadLocalBondingState(clusterMAC, deviceMAC string) (domain.BondingState, error) {
	cMAC := domain.NormalizeMAC(clusterMAC)
	dMAC := domain.NormalizeMAC(deviceMAC)
	raw, err := os.ReadFile(filepath.Join(defaultBlueZDir, cMAC, dMAC, "info"))
	if err != nil {
		return domain.BondingState{}, err
	}
	st, err := ParseBlueZInfo(string(raw))
	if err != nil {
		return domain.BondingState{}, err
	}
	st.ClusterMAC = cMAC
	st.DeviceMAC = dMAC
	if cache, cerr := os.ReadFile(filepath.Join(defaultBlueZDir, cMAC, "cache", dMAC)); cerr == nil {
		st.GATTCache = cache
	}
	return st, nil
}
