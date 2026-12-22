package app

import (
	"encoding/base64"
	"net/http"
	"strings"

	proxyutils "github.com/BlackF1re/proxy-lab/proxy"
)

func writeShareSubscription(w http.ResponseWriter, nodes []map[string]any) {
	var links []string
	for _, node := range nodes {
		uri, err := proxyutils.ShareURI(node)
		if err == nil && uri != "" && !strings.ContainsAny(uri, "\r\n") {
			links = append(links, uri)
		}
	}
	if len(links) == 0 {
		http.Error(w, "No compatible nodes", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Profile-Title", "Proxy Lab")
	w.Write([]byte(base64.StdEncoding.EncodeToString([]byte(strings.Join(links, "\n")))))
}
