package app

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/BlackF1re/proxy-lab/publisher"
	"golang.org/x/crypto/ssh"
)

var hostPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.-]{0,252}$`)
var userPattern = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_.-]{0,63}$`)
var secretPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
var installPattern = regexp.MustCompile(`^[0-9a-f]{24}$`)
var profilePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)

type vpsSSH struct {
	Host        string `json:"host"`
	Port        int    `json:"port"`
	User        string `json:"user"`
	Fingerprint string `json:"fingerprint"`
	Password    string `json:"password"`
	PrivateKey  string `json:"private_key"`
	Passphrase  string `json:"passphrase"`
}

func dialVPS(ctx context.Context, req vpsSSH, inspect bool) (*ssh.Client, string, error) {
	if (!hostPattern.MatchString(req.Host) && net.ParseIP(req.Host) == nil) || req.Port < 1 || req.Port > 65535 {
		return nil, "", errors.New("invalid SSH address")
	}
	cfg := &ssh.ClientConfig{User: req.User}
	if !inspect {
		if !userPattern.MatchString(req.User) || !strings.HasPrefix(req.Fingerprint, "SHA256:") {
			return nil, "", errors.New("SSH username and verified SHA256 host fingerprint are required")
		}
		switch {
		case req.PrivateKey != "":
			var signer ssh.Signer
			var err error
			if req.Passphrase != "" {
				signer, err = ssh.ParsePrivateKeyWithPassphrase([]byte(req.PrivateKey), []byte(req.Passphrase))
			} else {
				signer, err = ssh.ParsePrivateKey([]byte(req.PrivateKey))
			}
			if err != nil {
				return nil, "", errors.New("could not read the SSH private key")
			}
			cfg.Auth = []ssh.AuthMethod{ssh.PublicKeys(signer)}
		case req.Password != "":
			cfg.Auth = []ssh.AuthMethod{ssh.Password(req.Password)}
		default:
			return nil, "", errors.New("SSH password or key is required")
		}
	}
	var fingerprint string
	cfg.HostKeyCallback = func(_ string, _ net.Addr, key ssh.PublicKey) error {
		fingerprint = ssh.FingerprintSHA256(key)
		if inspect || fingerprint != req.Fingerprint {
			return errors.New("SSH host key was not accepted")
		}
		return nil
	}
	addr := net.JoinHostPort(req.Host, strconv.Itoa(req.Port))
	dialer := net.Dialer{Timeout: 10 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, "", errors.New("could not connect to SSH")
	}
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	channel, chans, requests, err := ssh.NewClientConn(conn, addr, cfg)
	if err != nil {
		conn.Close()
		if inspect && fingerprint != "" {
			return nil, fingerprint, nil
		}
		if fingerprint != "" && fingerprint != req.Fingerprint {
			return nil, "", errors.New("SSH host fingerprint differs; verify the host key with your provider")
		}
		return nil, "", errors.New("SSH handshake or authentication failed")
	}
	_ = conn.SetDeadline(time.Time{})
	return ssh.NewClient(channel, chans, requests), fingerprint, nil
}

func vpsBundle(cfg vpsConfig) (*bytes.Buffer, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	files := map[string][]byte{
		"admin": []byte(cfg.Admin), "upload": []byte(cfg.Upload),
		".env":      []byte("PUBLISH_BIND_PORT=" + strconv.Itoa(cfg.BindPort) + "\nPUBLISH_INSTALLATION_ID=" + cfg.ID + "\n"),
		"Caddyfile": []byte(cfg.Domain + " {\n reverse_proxy publisher:8080\n}\n"),
	}
	for _, name := range []string{"compose.yaml", "compose.tls.yaml", "managed.py"} {
		b, err := publisher.Bundle.ReadFile(name)
		if err != nil {
			return nil, err
		}
		files[name] = b
	}
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(body))}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(body); err != nil {
			return nil, err
		}
	}
	return &buf, tw.Close()
}

func runVPSCommand(ctx context.Context, client *ssh.Client, action string, cfg vpsConfig) error {
	if !installPattern.MatchString(cfg.ID) || (cfg.Mode != "automatic" && cfg.Mode != "proxy") {
		return errors.New("invalid managed installation")
	}
	switch action {
	case "preflight", "install", "update", "remove":
	default:
		return errors.New("invalid VPS action")
	}
	script, err := publisher.Bundle.ReadFile("deploy.sh")
	if err != nil {
		return err
	}
	var bundle io.Reader
	if action == "install" || action == "update" {
		bundle, err = vpsBundle(cfg)
		if err != nil {
			return err
		}
	}
	defer context.AfterFunc(ctx, func() { _ = client.Close() })()
	session, err := client.NewSession()
	if err != nil {
		return errors.New("could not open an SSH session")
	}
	defer session.Close()
	session.Stdin = bundle
	session.Stdout, session.Stderr = io.Discard, io.Discard
	quoted := "'" + strings.ReplaceAll(strings.ReplaceAll(string(script), "\r\n", "\n"), "'", "'\"'\"'") + "'"
	err = session.Run("sh -c " + quoted + " proxy-lab " + action + " " + cfg.ID + " " + cfg.Mode)
	var status *ssh.ExitError
	if errors.As(err, &status) {
		switch status.ExitStatus() {
		case 11:
			return errors.New("the publisher requires Linux amd64 or arm64")
		case 12, 14:
			return errors.New("Docker resources conflict with this installation; inspect the project by its installation ID")
		case 13:
			return errors.New("Compose services failed their health check; check ports and Docker service status")
		default:
			return fmt.Errorf("VPS operation failed with exit status %d; check Docker/Compose access and the installation directory", status.ExitStatus())
		}
	}
	if err != nil {
		return errors.New("SSH connection ended before the operation completed")
	}
	return nil
}
