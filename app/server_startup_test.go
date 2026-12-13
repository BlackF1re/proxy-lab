package app

import (
	"bytes"
	"net"
	"strings"
	"testing"

	"github.com/BlackF1re/proxy-lab/config"
)

func TestPrintConsoleAccess(t *testing.T) {
	const key = "test-private-key"
	for _, address := range []string{"http://127.0.0.1:18299", "http://[::1]:18300"} {
		var out bytes.Buffer
		if err := printConsoleAccess(&out, address, key, true); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), address+"/admin") || !strings.Contains(out.String(), "API token: "+key) {
			t.Fatal("missing interactive console access details")
		}
		out.Reset()
		if err := printConsoleAccess(&out, address, key, false); err != nil || out.Len() != 0 {
			t.Fatal("noninteractive output must not disclose credentials")
		}
	}
}

func TestHTTPStartupOccupiedPort(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	old := config.GlobalConfig.ListenPort
	t.Cleanup(func() { config.GlobalConfig.ListenPort = old })
	config.GlobalConfig.ListenPort = listener.Addr().String()
	err = (&App{}).initHttpServer()
	if err == nil || !strings.Contains(err.Error(), "change listen-port") {
		t.Fatalf("expected actionable startup error, got %v", err)
	}
}
