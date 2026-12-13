package proxies

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// ConfigSet records exact connection configurations in subscription order.
type ConfigSet map[[sha256.Size]byte]struct{}

// Add returns whether a configuration should enter the check queue.
func (seen ConfigSet) Add(proxy map[string]any) bool {
	server, _ := proxy["server"].(string)
	if server == "" {
		return false
	}
	key, err := fingerprint(proxy)
	if err != nil {
		return true
	}
	if _, exists := seen[key]; exists {
		return false
	}
	seen[key] = struct{}{}
	return true
}

// DeduplicateProxies ignores display and source metadata and preserves input order.
func DeduplicateProxies(proxies []map[string]any) []map[string]any {
	seen := make(ConfigSet)
	result := make([]map[string]any, 0, len(proxies))
	for _, proxy := range proxies {
		if seen.Add(proxy) {
			result = append(result, proxy)
		}
	}
	return result
}

// ConfigID identifies a connection configuration independently of its name and source.
func ConfigID(proxy map[string]any) string {
	sum, err := fingerprint(proxy)
	if err != nil {
		return ""
	}
	return hex.EncodeToString(sum[:])
}

func fingerprint(proxy map[string]any) ([sha256.Size]byte, error) {
	config := make(map[string]any, len(proxy))
	for key, value := range proxy {
		switch key {
		case "name", "sub_url", "sub_tag":
			continue
		default:
			config[key] = value
		}
	}
	encoded, err := json.Marshal(config)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return sha256.Sum256(encoded), nil
}
