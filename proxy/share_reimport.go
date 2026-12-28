package proxies

import (
	"github.com/metacubex/mihomo/common/convert"
	"strings"
)

// ReimportShare uses the actual exporter and the available Mihomo parser.
// A nil node with supported=true means that the URI cannot be safely used.
func ReimportShare(node map[string]any) (map[string]any, bool) {
	kind := CanonicalProtocol(shareString(node, "type"))
	switch kind {
	case "ss":
		if shareString(node, "plugin") != "" {
			return nil, true
		}
	case "vless", "vmess", "trojan", "hysteria2":
	case "socks5":
		if shareEnabled(node["tls"]) {
			return nil, true
		}
		return nil, false
	default:
		return nil, false
	}
	uri, err := ShareURI(node)
	if err != nil {
		return nil, true
	}
	decoded, err := convert.ConvertsV2Ray([]byte(uri))
	if err != nil || len(decoded) != 1 {
		return nil, true
	}
	m := decoded[0]
	if CanonicalProtocol(shareString(m, "type")) != kind || !strings.EqualFold(shareString(m, "server"), shareString(node, "server")) {
		return nil, true
	}
	before, ok := sharePort(node["port"])
	after, valid := sharePort(m["port"])
	if !ok || !valid || before != after {
		return nil, true
	}
	NormalizeProtocol(m)
	normalizeConvertedURI(m)
	enableEncryptedReality(m)
	return m, true
}
