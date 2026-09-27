package httpapi

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updateprotocol"
)

func TestUpdateControlRequiresDurableGateFreshOwnerAndSingleNonce(t *testing.T) {
	a, _, owner := managementFixture(t)
	root := t.TempDir()
	secret := bytes.Repeat([]byte{42}, 32)
	a.options.Updates = UpdateOptions{InstanceID: "instance", Epoch: "epoch", Generation: "g1", SecretFile: filepath.Join(root, "secret"), GateFile: filepath.Join(root, "gate.json")}
	a.options.DataDir = root
	if e := os.WriteFile(a.options.Updates.SecretFile, secret, 0600); e != nil {
		t.Fatal(e)
	}
	gate := func(maintenance, committed bool, generation string) {
		b, _ := json.Marshal(updateGateState{Maintenance: maintenance, Committed: committed, Generation: generation, OperationID: "original"})
		if e := os.WriteFile(a.options.Updates.GateFile, b, 0600); e != nil {
			t.Fatal(e)
		}
	}
	gate(false, false, "g1")
	a.mux = http.NewServeMux()
	a.registerUpdateControl()
	send := func(action, nonce string, actor updateprotocol.Actor) updateprotocol.Response {
		req := updateprotocol.Request{InstanceID: "instance", InstallationEpoch: "epoch", Action: action, Actor: actor, RequestID: database.MustID(), Nonce: nonce, IssuedAt: time.Now().UTC().Format(time.RFC3339), ExpiresAt: time.Now().Add(time.Minute).UTC().Format(time.RFC3339)}
		raw, _ := json.Marshal(req)
		mac := hmac.New(sha256.New, secret)
		mac.Write(raw)
		r := httptest.NewRequest("POST", "/api/internal/updates/"+action, bytes.NewReader(raw))
		r.Header.Set("X-Sedge-Update-Signature", hex.EncodeToString(mac.Sum(nil)))
		w := httptest.NewRecorder()
		a.mux.ServeHTTP(w, r)
		var out updateprotocol.Response
		if e := json.Unmarshal(w.Body.Bytes(), &out); e != nil {
			t.Fatal(e)
		}
		return out
	}
	actor := a.updateActor(owner)
	if v := send("drain", database.MustID(), actor); v.Error == nil {
		t.Fatal("drain without persistent intent")
	}
	gate(true, false, "g1")
	stale := actor
	stale.SecurityVersion++
	if v := send("drain", database.MustID(), stale); v.Error == nil {
		t.Fatal("stale owner accepted")
	}
	nonce := database.MustID()
	if v := send("drain", nonce, actor); v.Error != nil {
		t.Fatalf("drain: %+v", v.Error)
	}
	if v := send("drain", nonce, actor); v.Error == nil {
		t.Fatal("nonce replay accepted")
	}
	if !a.DB.Maintenance.Closed() {
		t.Fatal("gate open")
	}
	if _, e := a.DB.Exec(t.Context(), "INSERT INTO audit VALUES('late','test',NULL,?)", database.Now()); e == nil {
		t.Fatal("background write after drained")
	}
	if v := send("commit", database.MustID(), actor); v.Error == nil {
		t.Fatal("opened before durable commit")
	}
	gate(false, true, "another")
	if v := send("commit", database.MustID(), actor); v.Error == nil {
		t.Fatal("wrong generation opened")
	}
	gate(false, true, "g1")
	if v := send("commit", database.MustID(), actor); v.Error != nil {
		t.Fatalf("commit: %+v", v.Error)
	}
	if a.DB.Maintenance.Closed() {
		t.Fatal("committed generation not opened")
	}
}
func TestUpdateControlPrunesExpiredNonces(t *testing.T) {
	a, _, _ := managementFixture(t)
	directory := filepath.Join(t.TempDir(), "update-control-nonces")
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := os.WriteFile(filepath.Join(directory, "expired"), []byte(now.Add(-time.Minute).Format(time.RFC3339)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "active"), []byte(now.Add(time.Minute).Format(time.RFC3339)), 0600); err != nil {
		t.Fatal(err)
	}
	count, err := pruneUpdateNonces(directory, now)
	if err != nil || count != 1 {
		t.Fatalf("unexpected prune result: %d %v", count, err)
	}
	if _, err := os.Stat(filepath.Join(directory, "expired")); !os.IsNotExist(err) {
		t.Fatalf("expired nonce retained: %v", err)
	}
	if _, err := os.Stat(filepath.Join(directory, "active")); err != nil {
		t.Fatal(err)
	}
	a.options.DataDir = filepath.Dir(directory)
}

func TestOldAgentGrantDoesNotAcquireUpdateCapabilities(t *testing.T) {
	a, p, owner := managementFixture(t)
	if e := a.Security.AuthorizeAgentOperation(t.Context(), p, "updates.status"); e == nil {
		t.Fatal("old grant expanded")
	}
	if e := a.updateGuard(t.Context(), p, false); e == nil {
		t.Fatal("machine used owner endpoint")
	}
	if e := a.updateGuard(t.Context(), owner, false); e != nil {
		t.Fatal(e)
	}
}
