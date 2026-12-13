package proxies

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/BlackF1re/proxy-lab/config"
)

func TestGetProxiesRecoversEncryptedRealityFromShareLinks(t *testing.T) {
	t.Setenv("SUB_CHECK_TRUST_PRIVATE_NETWORK", "1")
	const enc = "mlkem768x25519plus.native.0rtt.test-key"
	const userID = "38ac7573-3d83-451a-8bbe-1910d7175f33"
	const link = "vless://" + userID + "@relay.example:443?encryption=" + enc +
		"&security=reality&type=tcp&pbk=test-public-key&sid=ab09&sni=origin.example&flow=xtls-rprx-vision"
	const source = `proxies:
- name: uses-share-link
  type: vless
  server: relay.example
  port: 443
  uuid: ` + userID + `
  servername: other-origin.example
  tls: true
  flow: xtls-rprx-vision
  reality-opts: {public-key: test-public-key, short-id: ab01}
- name: different-user
  type: vless
  server: relay.example
  port: 443
  uuid: 98540b6c-5fc0-4f47-98b9-aab90fc8da9f
  servername: origin.example
  tls: true
  flow: xtls-rprx-vision
  reality-opts: {public-key: test-public-key, short-id: ab02}
- name: explicit-encryption
  type: vless
  server: relay.example
  port: 8443
  uuid: ` + userID + `
  servername: origin.example
  tls: true
  flow: xtls-rprx-vision
  encryption: none
  reality-opts: {public-key: test-public-key, short-id: ab01}
`
	var requests, variants atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.UserAgent() == realitySubscriptionUserAgent {
			variants.Add(1)
			_, _ = w.Write([]byte(base64.StdEncoding.EncodeToString([]byte(link))))
			return
		}
		_, _ = w.Write([]byte(source))
	}))
	defer server.Close()
	original := *config.GlobalConfig
	t.Cleanup(func() { *config.GlobalConfig = original })
	config.GlobalConfig.SubUrlsGetUA = config.DefaultSubscriptionUserAgent
	config.GlobalConfig.DNS.Enable = false
	config.GlobalConfig.NodeType = nil
	ctx := WithLabSourceTransport(context.Background(), true)
	ctx = WithLabSources(ctx, []string{server.URL}, 1)
	var nodes []map[string]any
	err := GetProxies(ctx, func(batch []map[string]any) error {
		nodes = append(nodes, batch...)
		return nil
	})
	if err != nil || len(nodes) != 3 || requests.Load() != 2 || variants.Load() != 1 {
		t.Fatalf("got %d nodes, %d requests, %d variants and error %v", len(nodes), requests.Load(), variants.Load(), err)
	}
	opts := nodes[0]["reality-opts"].(map[string]any)
	if nodes[0]["encryption"] != enc || nodes[0]["servername"] != "origin.example" ||
		opts["support-x25519mlkem768"] != true || opts["short-id"] != "ab09" {
		t.Fatal("matching encrypted node did not retain the parameters required for the handshake")
	}
	if nodes[1]["encryption"] != nil || nodes[2]["encryption"] != "none" {
		t.Fatal("share link overwrote a different or explicit configuration")
	}
}
