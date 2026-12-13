package app

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestManagedManifestRequiresSourceCoverage(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SUB_CHECK_AUDIT_DIR", root)
	const run = "run-test"
	dir := filepath.Join(root, run)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("quality-managed.json", "{}")
	write("quality-status.json", `{"complete":true,"exported":1}`)
	for _, samples := range []struct {
		ok   int
		want bool
	}{{6, false}, {7, true}} {
		write("status.json", fmt.Sprintf(`{"state":"complete","finished":%q,"sources":10,"source_status":{"ok":%d,"cached":1}}`, time.Now().UTC().Format(time.RFC3339), samples.ok))
		if _, err := managedManifest(run); (err == nil) != samples.want {
			t.Errorf("coverage %d: %v", samples.ok+1, err)
		}
	}
}

func TestVPSDockerLifecycle(t *testing.T) {
	keyFile := os.Getenv("PROXY_LAB_VPS_TEST_SSH_KEY")
	if keyFile == "" {
		t.Skip("Docker SSH fixture is not configured")
	}
	key, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	const bindPort = 18342
	req := vpsSSH{Host: "127.0.0.1", Port: 2222, User: os.Getenv("USER"), PrivateKey: string(key)}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	_, req.Fingerprint, err = dialVPS(ctx, req, true)
	if err != nil || req.Fingerprint != os.Getenv("PROXY_LAB_VPS_TEST_FINGERPRINT") {
		t.Fatalf("fingerprint: %v", err)
	}
	client, _, err := dialVPS(ctx, req, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	id, _ := randomVPSValue(12)
	admin, _ := randomVPSValue(32)
	upload, _ := randomVPSValue(32)
	cfg := vpsConfig{ID: id, BindPort: bindPort, Mode: "proxy", Admin: admin, Upload: upload}
	t.Cleanup(func() {
		if err := runVPSCommand(context.Background(), client, "remove", cfg); err != nil {
			t.Errorf("fixture cleanup: %v", err)
		}
	})
	for _, action := range []string{"preflight", "install", "update"} {
		if err := runVPSCommand(ctx, client, action, cfg); err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		if action != "preflight" {
			h := &http.Client{Timeout: 3 * time.Second}
			res, err := h.Get("http://" + net.JoinHostPort(req.Host, strconv.Itoa(bindPort)) + "/health")
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != 200 {
				t.Fatalf("%s health HTTP %d", action, res.StatusCode)
			}
		}
	}
	if err := runVPSCommand(ctx, client, "remove", cfg); err != nil {
		t.Fatal(err)
	}
	if conn, err := net.DialTimeout("tcp", net.JoinHostPort(req.Host, strconv.Itoa(bindPort)), time.Second); err == nil {
		conn.Close()
		t.Fatal("publisher port is still open after removal")
	}
}
