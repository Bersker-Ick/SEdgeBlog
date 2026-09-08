package updater

import (
	"context"
	"errors"
)

type enableRecoveryState struct {
	Phase       string `json:"phase"`
	Generation  string `json:"generation"`
	OperationID string `json:"operationId"`
}

func resumeCommittedEnable(ctx context.Context, store *Store, reg Registration, runtime Runtime, state enableRecoveryState) error {
	if state.Phase != "committed" {
		return errors.New("enable is not committed")
	}
	var active Generation
	if err := store.Read("active.json", &active); err != nil {
		return err
	}
	if active.Generation != state.Generation || active.InstanceID != reg.InstanceID || active.Epoch != reg.Epoch {
		return errors.New("committed enable identity mismatch")
	}
	var err error
	if live, ok := runtime.(interface {
		VerifyOnline(context.Context, Generation) error
	}); ok {
		err = live.VerifyOnline(ctx, active)
	} else {
		err = runtime.Verify(ctx, active)
	}
	if err != nil {
		if err = runtime.Start(ctx, active); err != nil {
			return err
		}
		if err = runtime.Verify(ctx, active); err != nil {
			return err
		}
	}
	if err = store.Put("maintenance.json", map[string]any{"generation": active.Generation, "maintenance": false, "committed": true}); err != nil {
		return err
	}
	if err = runtime.Open(ctx, active); err != nil {
		return err
	}
	state.Phase = "succeeded"
	return store.Put("enable-state.json", state)
}
