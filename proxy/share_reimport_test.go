package proxies

import "testing"

func TestReimportShare(t *testing.T) {
	for _, node := range []map[string]any{
		{"name": "demo", "server": "node.example.org", "port": 443, "type": "vless", "uuid": "7ea18a32-e5bb-4a2d-b9a2-da0fbbf20691", "network": "tcp"},
		{"name": "demo", "server": "node.example.org", "port": 443, "type": "ss", "cipher": "aes-128-gcm", "password": "demo"},
	} {
		if m, ok := ReimportShare(node); !ok || m == nil {
			t.Errorf("%v failed round trip", node["type"])
		}
	}
	if m, ok := ReimportShare(map[string]any{"type": "ss", "plugin": "obfs"}); !ok || m != nil {
		t.Error("lost plugin accepted")
	}
}
