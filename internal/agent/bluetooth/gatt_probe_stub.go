//go:build !windows || no_bt_roam

package bluetooth

import "context"

// StartGATTQualityLoop is a no-op outside Windows builds with roaming enabled.
func StartGATTQualityLoop(ctx context.Context, getTargets func() []string, onSample func(GattQualitySample)) {
	_ = ctx
	_ = getTargets
	_ = onSample
}
