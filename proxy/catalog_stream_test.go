package proxies

import (
	"context"
	"encoding/base64"
	"github.com/BlackF1re/proxy-lab/config"
	"strings"
	"testing"
)

func TestLargeCatalogWindows(t *testing.T) {
	old := config.GlobalConfig.NodeType
	config.GlobalConfig.NodeType = nil
	defer func() { config.GlobalConfig.NodeType = old }()
	uri := "ss://" + base64.RawURLEncoding.EncodeToString([]byte("aes-128-gcm:password")) + "@example.org:443#test\n"
	raw := strings.Repeat(uri, 22000)
	yaml := "mixed-port: 7890\nproxies:\n" + strings.Repeat("  - {name: node, server: example.org, type: ss, port: 443}\n", 22000) + "rules:\n  - MATCH,DIRECT\n"
	for i, body := range []string{raw, base64.RawURLEncoding.EncodeToString([]byte(raw)), yaml} {
		s := streamInput{dir: t.TempDir(), window: LabSourceWindow{MaxRows: 4, MaxBytes: 4096, Offset: 5}}
		var v LabSourceVersion
		data, err := s.read(context.Background(), strings.NewReader(body), &v)
		if err != nil || len(data) != 0 || v.Count != 4 || v.NextOffset != 9 || !v.Windowed || v.Hash != "" {
			t.Fatal(i, len(data), v.Count, v.NextOffset, err)
		}
	}
}
