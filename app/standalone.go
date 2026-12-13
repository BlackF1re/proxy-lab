package app

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"github.com/BlackF1re/proxy-lab/config"
	"net"
	"os"
	"path/filepath"
	"strings"
)

func (app *App) initStandalone() error {
	abs, e := filepath.Abs(app.configPath)
	if e != nil {
		return e
	}
	app.configPath = abs
	dir := filepath.Dir(abs)
	if e = os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	if _, e = os.Stat(abs); os.IsNotExist(e) {
		var k [32]byte
		if _, e = rand.Read(k[:]); e != nil {
			return e
		}
		data := strings.ReplaceAll(string(config.DefaultConfigTemplate), "__API_KEY__", hex.EncodeToString(k[:]))
		if e = os.WriteFile(abs, []byte(data), 0600); e != nil {
			return e
		}
	} else if e != nil {
		return e
	}
	defaults := map[string]string{"SUB_CHECK_AUDIT_DIR": filepath.Join(dir, "reports"), "SUB_CHECK_CONTROL_FILE": filepath.Join(dir, "lab-control.json"), "SUB_CHECK_QUALITY_FILE": filepath.Join(dir, "quality.json")}
	for k, v := range defaults {
		if os.Getenv(k) == "" {
			if e = os.Setenv(k, v); e != nil {
				return e
			}
		}
	}
	quality := os.Getenv("SUB_CHECK_QUALITY_FILE")
	if _, e = os.Stat(quality); os.IsNotExist(e) {
		if e = os.WriteFile(quality, []byte(defaultQuality), 0600); e != nil {
			return e
		}
	} else if e != nil {
		return e
	}
	return nil
}
func validateStandaloneListen(s string) error {
	if s == "" {
		return nil
	}
	host, _, e := net.SplitHostPort(s)
	if e != nil {
		return e
	}
	if host == "localhost" {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("console must listen on loopback; use an SSH tunnel for remote access")
	}
	return nil
}

const defaultQuality = `{"min_content_passes":2,"targets":[{"url":"https://example.com/","marker":"Example Domain","min_bytes":200},{"url":"https://www.wikipedia.org/","marker":"Wikipedia","min_bytes":10000},{"url":"https://www.rfc-editor.org/rfc/rfc9110.txt","marker":"RFC 9110","min_bytes":100000}],"small_url":"https://speed.cloudflare.com/__down?bytes=1048576","large_url":"https://speed.cloudflare.com/__down?bytes=5242880","min_mbps":20,"timeout_seconds":15,"repeat_count":2}`
