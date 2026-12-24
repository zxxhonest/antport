//go:build no_bt_roam

package bluetooth

import (
	"errors"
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
		Reason:           "当前编译已通过 -tags no_bt_roam 裁剪蓝牙漫游与管理栈",
		UpdatedAt:        time.Now().UTC(),
	}
}

func ApplyLocalIdentity(stateDir string, controllerIdx uint16, addr, addrType string) (domain.BTAdapterCapability, error) {
	_ = controllerIdx
	_ = addr
	_ = addrType
	cap := ProbeLocalAdapter(stateDir)
	err := errors.New("bluetooth roaming disabled in this build (-tags no_bt_roam)")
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
	_ = act
	_ = onBid
	return errors.New("bluetooth roaming disabled in this build (-tags no_bt_roam)")
}

func SyncLocalBondingState(stateDir string, st domain.BondingState) error {
	_ = stateDir
	_ = st
	return errors.New("bluetooth roaming disabled in this build (-tags no_bt_roam)")
}

func ReadLocalBondingState(clusterMAC, deviceMAC string) (domain.BondingState, error) {
	_ = clusterMAC
	_ = deviceMAC
	return domain.BondingState{}, errors.New("bluetooth roaming disabled in this build (-tags no_bt_roam)")
}
