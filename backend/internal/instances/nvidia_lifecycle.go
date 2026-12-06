package instances

import (
	"context"
	"errors"

	"101cloud/backend/internal/platform"
)

func nativeNeedsNVIDIARuntime(instance, native platform.Row) bool {
	if platform.Text(instance["image_type"]) != "container" {
		return false
	}
	config := object(native["expanded_config"])
	if len(config) == 0 {
		config = object(native["config"])
	}
	return platform.Bool(config["nvidia.runtime"])
}

func checkNativeNVIDIARuntime(ctx context.Context, a *platform.App, instance platform.Row) error {
	if platform.Text(instance["image_type"]) != "container" {
		return nil
	}
	native, _, err := workerObserve(ctx, a, instance)
	if err != nil {
		return err
	}
	if nativeNeedsNVIDIARuntime(instance, native) {
		return workerNVIDIAReady(ctx, a, platform.Uint(instance["node_id"]))
	}
	return nil
}

// No START/RESTART request has been sent. An initial creation may be retired;
// an already delivered stopped instance instead releases its startup holds.
func workerRejectNVIDIAStart(ctx context.Context, a *platform.App, j platform.Job, instance platform.Row, state string, cause error) error {
	_, kind, err := workerBillingIdentity(ctx, a.DB.WithContext(ctx), j)
	if err != nil {
		return platform.Unknown(errors.Join(cause, err))
	}
	if kind == "instance.create" {
		return confirmedCreationFailure(cause)
	}
	if state == "stopped" {
		if err := workerConfirm(ctx, a, j, instance, "stopped", "stopped", platform.Row{"desired_state": "stopped", "provisioning_state": "ready"}); err != nil {
			return platform.Unknown(errors.Join(cause, err))
		}
	}
	return cause
}
