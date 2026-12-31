package relay

import (
	"encoding/json"
	"strings"
	"testing"
)

// P41-13: ServerName rides the registration metadata as a display-only field
// beside the unchanged server_id identity.
func TestP41_13_ServerNameWireShape(t *testing.T) {
	b, err := json.Marshal(RelayMetadata{ServerID: "radxa", ServerName: "radxa-e54c"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(b), `"server_name":"radxa-e54c"`) {
		t.Fatalf("server_name missing from wire: %s", b)
	}
	if !strings.Contains(string(b), `"server_id":"radxa"`) {
		t.Fatalf("server_id changed from registration id: %s", b)
	}
	var got RelayMetadata
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.ServerName != "radxa-e54c" || got.ServerID != "radxa" {
		t.Fatalf("round trip lost fields: %+v", got)
	}
}
