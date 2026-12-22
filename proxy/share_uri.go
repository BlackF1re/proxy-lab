package proxies

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// ShareURI converts one Mihomo proxy map into a share URI accepted by
// Happ's clipboard and QR import. Unsupported outbound types fail explicitly
// instead of silently producing a lossy or unusable configuration.
func ShareURI(node map[string]any) (string, error) {
	protocol := CanonicalProtocol(shareString(node, "type"))
	server := shareString(node, "server")
	port, ok := sharePort(node["port"])
	if !ok || server == "" {
		return "", fmt.Errorf("proxy has no valid server or port")
	}
	address := net.JoinHostPort(server, strconv.Itoa(port))
	name := shareString(node, "name")
	if name == "" {
		name = server + " · " + protocol
	}
	tag := strings.ReplaceAll(url.QueryEscape(name), "+", "%20")

	switch protocol {
	case "vless":
		uuid := shareString(node, "uuid")
		if uuid == "" {
			return "", fmt.Errorf("VLESS UUID is missing")
		}
		q := url.Values{}
		encryption := shareString(node, "encryption")
		if encryption == "" {
			encryption = "none"
		}
		q.Set("encryption", encryption)
		shareTransport(q, node)
		if q.Get("type") == "tcp" {
			q.Set("headerType", "none")
		}
		shareTLS(q, node)
		if flow := shareString(node, "flow"); flow != "" {
			q.Set("flow", flow)
			q.Set("xtls", "2")
		}
		return "vless://" + url.User(uuid).String() + "@" + address + "?" + q.Encode() + "#" + tag, nil

	case "vmess":
		uuid := shareString(node, "uuid")
		if uuid == "" {
			return "", fmt.Errorf("VMess UUID is missing")
		}
		network := shareString(node, "network")
		if network == "" {
			network = "tcp"
		}
		tls := ""
		if shareEnabled(node["tls"]) {
			tls = "tls"
		}
		host, path := shareTransportHostPath(node)
		config := map[string]any{
			"v": "2", "ps": name, "add": server, "port": port, "id": uuid,
			"aid": shareInteger(shareDefault(node["alterId"], 0)),
			"scy": shareDefaultString(shareString(node, "cipher"), "auto"),
			"net": network, "type": "none", "host": host, "path": path, "tls": tls,
		}
		if sni := shareServerName(node); sni != "" {
			config["sni"] = sni
		}
		if alpn := shareALPN(node); alpn != "" {
			config["alpn"] = alpn
		}
		if fp := shareFingerprint(node); fp != "" {
			config["fp"] = fp
		}
		raw, err := json.Marshal(config)
		if err != nil {
			return "", err
		}
		return "vmess://" + base64.StdEncoding.EncodeToString(raw), nil

	case "ss":
		method, password := shareString(node, "cipher"), shareString(node, "password")
		if method == "" || password == "" {
			return "", fmt.Errorf("Shadowsocks method or password is missing")
		}
		auth := base64.StdEncoding.EncodeToString([]byte(method + ":" + password))
		return "ss://" + url.User(auth).String() + "@" + address + "#" + tag, nil

	case "trojan":
		password := shareString(node, "password")
		if password == "" {
			return "", fmt.Errorf("Trojan password is missing")
		}
		q := url.Values{}
		shareTransport(q, node)
		shareTLS(q, node)
		if q.Get("security") == "none" {
			q.Set("security", "tls")
		}
		if shareEnabled(node["skip-cert-verify"]) {
			q.Del("allowInsecure")
			q.Set("insecure", "1")
		}
		return "trojan://" + url.User(password).String() + "@" + address + "?" + q.Encode() + "#" + tag, nil

	case "http", "socks5":
		scheme := "socks"
		if protocol == "http" {
			scheme = "http"
			if shareEnabled(node["tls"]) || strings.EqualFold(shareString(node, "type"), "https") {
				scheme = "https"
			}
		}
		username, password := shareString(node, "username"), shareString(node, "password")
		if username != "" || password != "" {
			auth := url.UserPassword(username, password).String()
			return scheme + "://" + auth + "@" + address + "#" + tag, nil
		}
		return scheme + "://" + address + "#" + tag, nil

	case "wireguard":
		privateKey := shareString(node, "private-key")
		publicKey := shareString(node, "public-key")
		if privateKey == "" || publicKey == "" {
			return "", fmt.Errorf("WireGuard private or peer public key is missing")
		}
		q := url.Values{}
		addresses := make([]string, 0, 2)
		if ip := shareString(node, "ip"); ip != "" { addresses = append(addresses, ip) }
		if ip := shareString(node, "ipv6"); ip != "" { addresses = append(addresses, ip) }
		if len(addresses) == 0 {
			return "", fmt.Errorf("WireGuard interface address is missing")
		}
		q.Set("publickey", publicKey)
		q.Set("address", strings.Join(addresses, ","))
		q.Set("allowinsecure", "1")
		if psk := shareString(node, "pre-shared-key"); psk != "" { q.Set("presharedkey", psk) }
		if mtu := node["mtu"]; mtu != nil && fmt.Sprint(mtu) != "0" { q.Set("mtu", fmt.Sprint(mtu)) }
		if reserved := shareList(node["reserved"]); reserved != "" { q.Set("reserved", reserved) }
		return "wireguard://" + url.User(privateKey).String() + "@" + address + "?" + q.Encode() + "#" + tag, nil

	case "hysteria2":
		password := shareString(node, "password")
		if password == "" {
			return "", fmt.Errorf("Hysteria2 password is missing")
		}
		q := url.Values{}
		if sni := shareServerName(node); sni != "" {
			q.Set("sni", sni)
		}
		if shareEnabled(node["skip-cert-verify"]) {
			q.Set("insecure", "1")
		}
		if alpn := shareALPN(node); alpn != "" {
			q.Set("alpn", alpn)
		}
		if obfs := shareString(node, "obfs"); obfs != "" {
			q.Set("obfs", obfs)
		}
		if obfsPassword := shareString(node, "obfs-password"); obfsPassword != "" {
			q.Set("obfs-password", obfsPassword)
		}
		return "hysteria2://" + url.User(password).String() + "@" + address + "?" + q.Encode() + "#" + tag, nil
	default:
		return "", fmt.Errorf("Happ share-link export is not implemented for %q", protocol)
	}
}

func shareTLS(q url.Values, node map[string]any) {
	security := "none"
	if shareEnabled(node["tls"]) {
		security = "tls"
	}
	if opts, ok := node["reality-opts"].(map[string]any); ok && len(opts) > 0 {
		security = "reality"
	}
	q.Set("security", security)
	if sni := shareServerName(node); sni != "" {
		q.Set("sni", sni)
	}
	if fp := shareFingerprint(node); fp != "" {
		q.Set("fp", fp)
	}
	if alpn := shareALPN(node); alpn != "" {
		q.Set("alpn", alpn)
	}
	if shareEnabled(node["skip-cert-verify"]) {
		q.Set("allowInsecure", "1")
	}
	if opts, ok := node["reality-opts"].(map[string]any); ok {
		if v := shareString(opts, "public-key"); v != "" {
			q.Set("pbk", v)
		}
		if v := shareString(opts, "short-id"); v != "" {
			q.Set("sid", v)
		}
		if v := shareString(opts, "spider-x"); v != "" {
			q.Set("spx", v)
		}
	}
}

func shareTransport(q url.Values, node map[string]any) {
	network := shareString(node, "network")
	if network == "" {
		network = "tcp"
	}
	q.Set("type", network)
	host, path := shareTransportHostPath(node)
	if host != "" {
		q.Set("host", host)
	}
	if path != "" {
		q.Set("path", path)
	}
	if network == "grpc" {
		if opts, ok := node["grpc-opts"].(map[string]any); ok {
			if service := shareString(opts, "grpc-service-name"); service != "" {
				q.Set("serviceName", service)
			}
			if mode := shareString(opts, "mode"); mode != "" {
				q.Set("mode", mode)
			}
		}
	}
}

func shareTransportHostPath(node map[string]any) (string, string) {
	network := shareString(node, "network")
	var opts map[string]any
	switch network {
	case "ws":
		opts, _ = node["ws-opts"].(map[string]any)
	case "grpc":
		opts, _ = node["grpc-opts"].(map[string]any)
	case "http", "h2":
		opts, _ = node["http-opts"].(map[string]any)
	case "httpupgrade":
		opts, _ = node["http-upgrade-opts"].(map[string]any)
	case "xhttp":
		opts, _ = node["xhttp-opts"].(map[string]any)
	}
	if opts == nil {
		return "", ""
	}
	host := ""
	if headers, ok := opts["headers"].(map[string]any); ok {
		host = shareString(headers, "Host")
		if host == "" {
			host = shareString(headers, "host")
		}
	}
	if host == "" {
		host = shareString(opts, "host")
	}
	path := shareString(opts, "path")
	if path == "" {
		if list, ok := opts["path"].([]any); ok && len(list) > 0 {
			path = fmt.Sprint(list[0])
		}
	}
	return host, path
}

func shareServerName(node map[string]any) string {
	if s := shareString(node, "servername"); s != "" {
		return s
	}
	if s := shareString(node, "server-name"); s != "" {
		return s
	}
	if opts, ok := node["tls-opts"].(map[string]any); ok {
		if s := shareString(opts, "server-name"); s != "" {
			return s
		}
	}
	return shareString(node, "sni")
}

func shareFingerprint(node map[string]any) string {
	if s := shareString(node, "client-fingerprint"); s != "" {
		return s
	}
	return shareString(node, "fingerprint")
}

func shareALPN(node map[string]any) string {
	switch x := node["alpn"].(type) {
	case string:
		return x
	case []string:
		return strings.Join(x, ",")
	case []any:
		items := make([]string, 0, len(x))
		for _, v := range x {
			items = append(items, fmt.Sprint(v))
		}
		return strings.Join(items, ",")
	}
	return ""
}

func shareList(v any) string {
	switch x := v.(type) {
	case []string:
		return strings.Join(x, ",")
	case []any:
		items := make([]string, 0, len(x))
		for _, item := range x { items = append(items, fmt.Sprint(item)) }
		return strings.Join(items, ",")
	default:
		return ""
	}
}

func shareString(m map[string]any, key string) string {
	switch v := m[key].(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	default:
		return ""
	}
}

func shareEnabled(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return strings.EqualFold(x, "true")
	default:
		return false
	}
}

func sharePort(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, x > 0 && x <= 65535
	case int64:
		return int(x), x > 0 && x <= 65535
	case float64:
		n := int(x)
		return n, float64(n) == x && n > 0 && n <= 65535
	case json.Number:
		n, err := x.Int64()
		return int(n), err == nil && n > 0 && n <= 65535
	case string:
		n, err := strconv.Atoi(x)
		return n, err == nil && n > 0 && n <= 65535
	default:
		return 0, false
	}
}

func shareInteger(v any) int {
	switch x := v.(type) {
	case int: return x
	case int64: return int(x)
	case float64: return int(x)
	case json.Number:
		n, _ := x.Int64()
		return int(n)
	case string:
		n, _ := strconv.Atoi(x)
		return n
	default: return 0
	}
}

func shareDefault(v, fallback any) any {
	if v == nil || v == "" {
		return fallback
	}
	return v
}

func shareDefaultString(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}
