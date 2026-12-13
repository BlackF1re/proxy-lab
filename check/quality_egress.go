package check

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// A second geo provider is a corroborating measurement, not proof of
// physical independence. A mismatch may mean destination-dependent routing.
func qualityEgress(c *http.Client) (string, string, error) {
	resp, e := qualityRequest(c, "https://api.ip.sb/geoip", 5*time.Second)
	if e != nil {
		return "", "", e
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", "", fmt.Errorf("egress lookup status")
	}
	b, e := io.ReadAll(io.LimitReader(resp.Body, 65537))
	if e != nil || len(b) > 65536 {
		return "", "", fmt.Errorf("invalid geo response")
	}
	var v struct {
		IP  string          `json:"ip"`
		ASN json.RawMessage `json:"asn"`
	}
	if e = json.Unmarshal(b, &v); e != nil || !publicEgress(v.IP) {
		return "", "", fmt.Errorf("invalid egress IP")
	}
	asn := strings.Trim(string(v.ASN), "\" ")
	if asn == "null" {
		asn = ""
	}
	if asn != "" && !strings.HasPrefix(asn, "AS") {
		asn = "AS" + asn
	}
	return v.IP, asn, nil
}
