package proxies

import (
	"testing"

	"github.com/metacubex/mihomo/common/convert"
)

func TestConvertedWebSocketFingerprintIsStable(t *testing.T) {
	uri := []byte("vless://00000000-0000-4000-8000-000000000001@proxy.example:443?encryption=none&type=ws&host=ws.example&path=%2Fws&security=tls#test")
	var first string
	for range 16 {
		proxies, err := convert.ConvertsV2Ray(uri)
		if err != nil || len(proxies) != 1 {
			t.Fatalf("expected one proxy from URI, got %d: %v", len(proxies), err)
		}
		normalizeConvertedURI(proxies[0])
		id := ConfigID(proxies[0])
		if first == "" {
			first = id
		}
		if id == "" || id != first {
			t.Fatalf("unstable fingerprint: %q", id)
		}
	}
}

func TestExactConfigDedup(t *testing.T) {
	base := map[string]any{"name": "a", "type": "vless", "server": "example.com", "port": 443, "uuid": "id", "tls": true, "network": "ws", "ws-opts": map[string]any{"path": "/a"}}
	copyNode := func() map[string]any {
		n := make(map[string]any, len(base))
		for k, v := range base {
			n[k] = v
		}
		return n
	}
	duplicate := copyNode()
	duplicate["name"], duplicate["sub_url"], duplicate["sub_tag"] = "b", "other", "tag"
	otherPath := copyNode()
	otherPath["ws-opts"] = map[string]any{"path": "/b"}
	otherProtocol := copyNode()
	otherProtocol["type"] = "vmess"
	otherTLS := copyNode()
	otherTLS["tls"] = false
	got := DeduplicateProxies([]map[string]any{base, duplicate, otherPath, otherProtocol, otherTLS})
	if len(got) != 4 || got[0]["name"] != "a" {
		t.Fatalf("expected four distinct configs in input order; got %v", got)
	}
}

func TestPortTypeNormalization(t *testing.T) {
	intPort := map[string]any{"type": "vless", "server": "example.com", "port": 443, "uuid": "id"}
	strPort := map[string]any{"type": "vless", "server": "example.com", "port": "443", "uuid": "id"}
	if ConfigID(intPort) == "" || ConfigID(intPort) != ConfigID(strPort) {
		t.Fatalf("port 443 and \"443\" must share a fingerprint; got %q vs %q", ConfigID(intPort), ConfigID(strPort))
	}
	got := DeduplicateProxies([]map[string]any{intPort, strPort})
	if len(got) != 1 {
		t.Fatalf("expected one node after dedup of int/string port, got %d", len(got))
	}
}
