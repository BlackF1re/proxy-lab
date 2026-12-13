package check

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestQualityRejectsFalsePositive(t *testing.T) {
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/204":
			w.WriteHeader(204)
		case "/bad":
			w.Write([]byte("fake HTTP 200"))
		case "/good":
			w.Write([]byte("expected content"))
		case "/redirect":
			http.Redirect(w, r, "/good", 302)
		case "/short":
			w.Write([]byte("short"))
		}
	}))
	defer s.Close()
	c := s.Client()
	c.Timeout = time.Second
	if quality204(c, s.URL+"/204") != nil || quality204(c, s.URL+"/bad") == nil {
		t.Fatal("strict 204 failed")
	}
	h := sha256.Sum256([]byte("expected content"))
	g := qualityTarget{URL: s.URL + "/good", Marker: "expected", SHA256: hex.EncodeToString(h[:]), MinBytes: 10}
	if e := qualityContent(c, g, time.Second); e != nil {
		t.Fatal(e)
	}
	g.URL = s.URL + "/bad"
	if qualityContent(c, g, time.Second) == nil {
		t.Fatal("accepted wrong body")
	}
	g.URL = s.URL + "/redirect"
	if qualityContent(c, g, time.Second) == nil {
		t.Fatal("accepted redirect")
	}
	g.URL = s.URL + "/good"
	g.SHA256 = hex.EncodeToString(make([]byte, 32))
	if qualityContent(c, g, time.Second) == nil {
		t.Fatal("accepted wrong hash")
	}
	if _, e := qualitySpeed(c, s.URL+"/short", 1<<20, time.Second); e == nil {
		t.Fatal("accepted partial speed payload")
	}
	if v, e := qualitySpeed(c, s.URL+"/short", 5, time.Second); e != nil || v <= 0 {
		t.Fatalf("valid speed: %v %v", v, e)
	}
}
func TestQualityLocalInput(t *testing.T) {
	f := filepath.Join(t.TempDir(), "all.yaml")
	if e := os.WriteFile(f, []byte("proxies:\n- name: x\n  server: example.com\n  port: 443\n  type: vless\n"), 0600); e != nil {
		t.Fatal(e)
	}
	p, e := loadQualityInput(f)
	if e != nil || len(p) != 1 || p[0]["sub_url"] != "local:quality-input" {
		t.Fatalf("%v %v", p, e)
	}
}

func TestSummarizeThroughput(t *testing.T) {
	if got := summarizeThroughput(nil)["count"]; got != 0 { t.Fatalf("empty count: %v", got) }
	got := summarizeThroughput([]float64{30, 10, 20})
	if got["count"] != 3 || got["median"] != float64(20) || got["min"] != float64(10) || got["max"] != float64(30) || got["p90"] != float64(28) { t.Fatalf("summary: %v", got) }
}
