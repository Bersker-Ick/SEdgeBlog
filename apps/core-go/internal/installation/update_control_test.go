package installation

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestManagedConsoleOnlyForwardsDeclaredSignedUpdateRequests(t *testing.T) {
	c := &Console{options: ConsoleOptions{Environment: []string{"SEDGE_UPDATE_INSTANCE_ID=instance", "SEDGE_UPDATE_SECRET_FILE=/channel/key"}}}
	request := httptest.NewRequest("POST", "http://localhost/api/internal/updates/probe", strings.NewReader("{}"))
	if c.updateControlRequest(request) {
		t.Fatal("unsigned update request accepted")
	}
	request.Header.Set("X-Sedge-Update-Signature", strings.Repeat("a", 64))
	if !c.updateControlRequest(request) {
		t.Fatal("registered update envelope blocked")
	}
	request.Method = "GET"
	if c.updateControlRequest(request) {
		t.Fatal("GET forwarded")
	}
	request.Method = "POST"
	request.URL.Path = "/api/internal/arbitrary"
	if c.updateControlRequest(request) {
		t.Fatal("unrelated internal route forwarded")
	}
	request.URL.Path = "/api/internal/updates/probe"
	c.options.Environment = nil
	if c.updateControlRequest(request) {
		t.Fatal("unmanaged console enabled update control")
	}
}
