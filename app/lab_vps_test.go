package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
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
	base := "http://" + net.JoinHostPort(req.Host, strconv.Itoa(bindPort))
	httpClient := &http.Client{Timeout: 3 * time.Second}
	request := func(method, path, token, body string, expected int, result any) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if method == http.MethodPut {
			req.Header.Set("If-Match", "0")
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := httpClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != expected {
			t.Fatalf("%s %s: HTTP %d, expected %d", method, strings.Split(path, "/")[1], res.StatusCode, expected)
		}
		if result != nil {
			if err := json.NewDecoder(res.Body).Decode(result); err != nil {
				t.Fatal(err)
			}
		}
	}
	var subscription string
	for _, action := range []string{"preflight", "install", "update"} {
		if err := runVPSCommand(ctx, client, action, cfg); err != nil {
			project := "proxy-lab-" + cfg.ID
			composeFile := filepath.Join(os.Getenv("HOME"), "."+project, "compose.yaml")
			output, _ := exec.Command("docker", "compose", "-p", project, "-f", composeFile, "logs", "--no-color", "--tail", "25").CombinedOutput()
			t.Log(string(output))
			t.Fatalf("%s: %v", action, err)
		}
		if action == "preflight" {
			continue
		}
		var health struct{ Installation string }
		request(http.MethodGet, "/health", "", "", 200, &health)
		if health.Installation != id {
			t.Fatal("container returned the wrong installation ID")
		}
		if action == "install" {
			body := fmt.Sprintf(`{"version":2,"checked_at":%d,"proxies":[{"name":"fixture","type":"ss","server":"example.net","port":"443"}],"profiles":{"global":[0],"preferred":[0]}}`, time.Now().Unix())
			request(http.MethodPut, "/manage/publication", upload, body, 204, nil)
		}
		var catalog vpsCatalog
		request(http.MethodGet, "/manage/catalog", admin, "", 200, &catalog)
		for _, profile := range catalog.Profiles {
			if profile.ID == "global" && profile.Nodes == 1 {
				if subscription != "" && subscription != profile.Path {
					t.Fatal("update changed the subscription link")
				}
				subscription = profile.Path
			}
		}
		if subscription == "" || len(catalog.Profiles) != 2 || catalog.Revision != 1 {
			t.Fatal("published catalog is missing or changed during the update")
		}
		request(http.MethodGet, subscription, "", "", 200, nil)
	}
	if err := runVPSCommand(ctx, client, "remove", cfg); err != nil {
		t.Fatal(err)
	}
	if conn, err := net.DialTimeout("tcp", net.JoinHostPort(req.Host, strconv.Itoa(bindPort)), time.Second); err == nil {
		conn.Close()
		t.Fatal("publisher port is still open after removal")
	}
}
