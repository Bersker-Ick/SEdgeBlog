package updateprotocol

import (
	"encoding/json"
	"testing"
)

func TestErrorAndEnvelopeRoundTrip(t *testing.T) {
	err := &Error{Code: "PLAN_STALE", Message: "stale"}
	if err.Error() != "PLAN_STALE: stale" {
		t.Fatalf("Error() = %q", err.Error())
	}

	req := Request{
		InstanceID:        "inst-1",
		InstallationEpoch: "epoch-1",
		RequestID:         "req-1",
		Action:            "status",
		Actor: Actor{
			ID:                 "owner",
			SecurityVersion:    2,
			PermissionsVersion: 3,
			UpdateScope: &UpdateScope{
				SourceIDs:        []string{"official"},
				Channels:         []string{"stable"},
				MaxDownloadBytes: 1024,
			},
		},
		Payload: json.RawMessage(`{"ok":true}`),
		Nonce:   "nonce-1",
	}
	raw, mErr := json.Marshal(req)
	if mErr != nil {
		t.Fatal(mErr)
	}
	var decoded Request
	if uErr := json.Unmarshal(raw, &decoded); uErr != nil {
		t.Fatal(uErr)
	}
	if decoded.InstanceID != "inst-1" || decoded.Actor.UpdateScope == nil || decoded.Actor.UpdateScope.MaxDownloadBytes != 1024 {
		t.Fatalf("unexpected decoded request: %+v", decoded)
	}
}
