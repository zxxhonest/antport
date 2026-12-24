//go:build darwin && !no_bt_roam

package bluetooth

import (
	"errors"
	"fmt"
	"time"

	"antport/internal/controlwire"
	"antport/internal/hub/domain"
)

func ProbeLocalAdapter(stateDir string) domain.BTAdapterCapability {
	_ = stateDir
	return domain.BTAdapterCapability{
		Available:        false,
		CanSetStaticAddr: false,
		CanSetPublicAddr: false,
		Reason:           "macOS CoreBluetooth 不支持修改适配器 Static Random 或 Public 地址（建议作为消费终端）",
		UpdatedAt:        time.Now().UTC(),
	}
}

func ApplyLocalIdentity(stateDir string, controllerIdx uint16, addr, addrType string) (domain.BTAdapterCapability, error) {
	_ = controllerIdx
	_ = addr
	_ = addrType
	cap := ProbeLocalAdapter(stateDir)
	err := errors.New("macOS does not support modifying Bluetooth Static Random or Public BD_ADDR")
	cap.LastIdentityStatus = "FAILED"
	cap.LastIdentityError = err.Error()
	return cap, err
}

func RestorePersistedIdentity(stateDir string) (domain.BTAdapterCapability, bool, error) {
	_ = stateDir
	return domain.BTAdapterCapability{}, false, nil
}

func ExecuteAPAction(stateDir string, act controlwire.RoamingAPActionPayload, onBid func(deviceID, mac, addrType string, rssi int32)) error {
	_ = stateDir
	_ = onBid
	return fmt.Errorf("macOS does not support roaming AP action %q", act.Action)
}

func SyncLocalBondingState(stateDir string, st domain.BondingState) error {
	_ = stateDir
	_ = st
	return errors.New("macOS bonding sync not supported")
}

func ReadLocalBondingState(clusterMAC, deviceMAC string) (domain.BondingState, error) {
	_ = clusterMAC
	_ = deviceMAC
	return domain.BondingState{}, errors.New("macOS bonding read not supported")
}
