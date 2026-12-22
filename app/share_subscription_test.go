package app

import (
	"encoding/base64"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestShareSubscription(t *testing.T) {
	w := httptest.NewRecorder()
	writeShareSubscription(w, nil)
	if w.Code != 503 {
		t.Fatal(w.Code)
	}
	w = httptest.NewRecorder()
	writeShareSubscription(w, []map[string]any{
		{"type": "unsupported"},
		{"type": "http", "server": "example.org", "port": 80},
		{"type": "trojan", "server": "example.org", "port": 443, "password": "test"},
	})
	data, err := base64.StdEncoding.DecodeString(w.Body.String())
	if err != nil || !strings.HasPrefix(string(data), "http://example.org:80#") || !strings.Contains(string(data), "\ntrojan://") {
		t.Fatal("unexpected subscription")
	}
}
