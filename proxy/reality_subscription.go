package proxies

import (
	"fmt"
	"strings"

	"github.com/metacubex/mihomo/common/convert"
)

const realitySubscriptionUserAgent = "v2rayNG/1.9.46"

type realityTCPIdentity struct {
	server, port, uuid, publicKey, flow string
}

type realityShareLink struct {
	encryption, serverName, shortID string
}

func tcpRealityIdentity(node map[string]any) (realityTCPIdentity, bool) {
	opts, _ := node["reality-opts"].(map[string]any)
	publicKey, _ := opts["public-key"].(string)
	network, _ := node["network"].(string)
	if node["type"] != "vless" || publicKey == "" || (network != "" && network != "tcp" && network != "raw") {
		return realityTCPIdentity{}, false
	}
	server, _ := node["server"].(string)
	uuid, _ := node["uuid"].(string)
	flow, _ := node["flow"].(string)
	return realityTCPIdentity{
		server: strings.ToLower(server), port: fmt.Sprint(node["port"]),
		uuid: strings.ToLower(uuid), publicKey: publicKey, flow: flow,
	}, server != "" && uuid != "" && node["port"] != nil
}

func needsRealitySubscriptionVariant(nodes []any) bool {
	for _, entry := range nodes {
		node, _ := entry.(map[string]any)
		if _, ok := tcpRealityIdentity(node); ok && node["encryption"] == nil {
			return true
		}
	}
	return false
}

// Some publishers omit VLESS encryption from Clash YAML while retaining it in share links.
// Match the destination, UUID and public key, then keep the share link's handshake parameters together.
func enrichRealitySubscription(nodes []any, variant []byte) bool {
	links, err := convert.ConvertsV2Ray(variant)
	if err != nil {
		return false
	}
	encrypted := make(map[realityTCPIdentity]realityShareLink)
	for _, node := range links {
		id, ok := tcpRealityIdentity(node)
		if !ok {
			continue
		}
		encryption, _ := node["encryption"].(string)
		serverName, _ := node["servername"].(string)
		opts := node["reality-opts"].(map[string]any)
		shortID, _ := opts["short-id"].(string)
		fields := realityShareLink{encryption: encryption, serverName: strings.ToLower(serverName), shortID: strings.ToLower(shortID)}
		if previous, exists := encrypted[id]; exists && previous != fields {
			encrypted[id] = realityShareLink{}
			continue
		}
		encrypted[id] = fields
	}
	counts := make(map[realityTCPIdentity]int)
	for _, entry := range nodes {
		node, _ := entry.(map[string]any)
		if id, ok := tcpRealityIdentity(node); ok {
			counts[id]++
		}
	}
	changed := false
	for _, entry := range nodes {
		node, _ := entry.(map[string]any)
		id, ok := tcpRealityIdentity(node)
		if fields := encrypted[id]; ok && counts[id] == 1 && node["encryption"] == nil && hybridVLESSEncryption(fields.encryption) {
			node["encryption"] = fields.encryption
			node["servername"] = fields.serverName
			node["reality-opts"].(map[string]any)["short-id"] = fields.shortID
			enableEncryptedReality(node)
			changed = true
		}
	}
	return changed
}

func hybridVLESSEncryption(encryption string) bool {
	return strings.HasPrefix(encryption, "mlkem768x25519plus.")
}

func enableEncryptedReality(node map[string]any) {
	opts, _ := node["reality-opts"].(map[string]any)
	encryption, _ := node["encryption"].(string)
	if node["type"] == "vless" && opts["public-key"] != nil && hybridVLESSEncryption(encryption) {
		if _, explicit := opts["support-x25519mlkem768"]; !explicit {
			opts["support-x25519mlkem768"] = true
		}
	}
}
