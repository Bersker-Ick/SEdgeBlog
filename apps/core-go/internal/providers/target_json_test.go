package providers

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
)

func TestTargetJSONPreservesHistoricalOrderUntilChanged(t *testing.T) {
	raw := `{"projectName":"site","id":"target","provider":"edgeone","environment":"preview","branch":"","projectId":"p"}`
	var target Target
	if e := json.Unmarshal([]byte(raw), &target); e != nil {
		t.Fatal(e)
	}
	actual, e := cryptox.EncodeLegacyJSON(target.OrderedSnapshot())
	if e != nil || string(actual) != raw {
		t.Fatalf("identity order lost %s %v", actual, e)
	}
	target.ProjectID = "other"
	changed, e := json.Marshal(target)
	if e != nil || !strings.Contains(string(changed), `"projectId":"other"`) {
		t.Fatalf("changed identity stale %s %v", changed, e)
	}
	if string(changed) == raw {
		t.Fatal("identity not invalidated")
	}
	if e = json.Unmarshal([]byte(`{"id":"target","password":"secret"}`), &target); e == nil {
		t.Fatal("unknown target field accepted")
	}
}
