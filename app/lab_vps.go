package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/BlackF1re/proxy-lab/utils"
	"github.com/BlackF1re/proxy-lab/check"
	"github.com/gin-gonic/gin"
)

type vpsConfig struct {
	ID          string `json:"id"`
	Origin      string `json:"origin"`
	Host        string `json:"host,omitempty"`
	Port        int    `json:"port,omitempty"`
	User        string `json:"user,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	BindPort    int    `json:"bind_port,omitempty"`
	Domain      string `json:"domain,omitempty"`
	Mode        string `json:"mode,omitempty"`
	Admin       string `json:"admin"`
	Upload      string `json:"upload"`
	Auto        bool   `json:"auto"`
	Ready       bool   `json:"ready"`
	LastRun     string `json:"last_run,omitempty"`
}

type vpsCatalog struct {
	Revision  int   `json:"revision"`
	CatalogExpiry bool `json:"catalog_expiry"`
	CheckedAt int64 `json:"checked_at"`
	Profiles  []struct {
		ID    string `json:"id"`
		Nodes int    `json:"nodes"`
		Path  string `json:"path"`
	} `json:"profiles"`
}

// A successful delivery is an in-memory hint, not a durable source of truth.
// Replaying the same manifest after reboot is safe at the publisher.
type vpsDeliveryState struct {origin,upload,run,selectionDigest string; checked time.Time}

var vpsMu sync.Mutex
var vpsPublicationError atomic.Pointer[string]

func lastVPSPublicationError() string {
	if err := vpsPublicationError.Load(); err != nil {
		return *err
	}
	return ""
}

func (app *App) vpsPath() string {
	return filepath.Join(filepath.Dir(app.configPath), "lab-publisher.json")
}

func (app *App) readVPS() (vpsConfig, error) {
	var cfg vpsConfig
	b, err := os.ReadFile(app.vpsPath())
	if err != nil {
		return cfg, err
	}
	err = json.Unmarshal(b, &cfg)
	if check.CatalogEngineEnabled(){
		cfg.LastRun=""
		if cfg.Origin==app.vpsDelivery.origin&&cfg.Upload==app.vpsDelivery.upload{cfg.LastRun=app.vpsDelivery.run}
	}
	return cfg, err
}

func (app *App) saveVPS(cfg vpsConfig) error {
	if check.CatalogEngineEnabled(){cfg.LastRun=""}
	b, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	return utils.WritePreference(app.vpsPath(), b)
}

func randomVPSValue(n int) (string, error) {
	b := make([]byte, n)
	_, err := rand.Read(b)
	return hex.EncodeToString(b), err
}

func validatePublisherOrigin(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("provide the HTTPS origin of the publisher")
	}
	return u, nil
}

func vpsRequest(ctx context.Context, cfg vpsConfig, method, path, token string, body []byte, revision int) ([]byte, error) {
	origin, err := validatePublisherOrigin(cfg.Origin)
	if err != nil {
		return nil, err
	}
	origin.Path = path
	req, err := http.NewRequestWithContext(ctx, method, origin.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if revision >= 0 {
		req.Header.Set("If-Match", strconv.Itoa(revision))
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := &http.Client{
		Transport: &http.Transport{}, Timeout: 35 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()
	res, err := client.Do(req)
	if err != nil {
		return nil, errors.New("publisher HTTPS connection failed")
	}
	defer res.Body.Close()
	expected := http.StatusNoContent
	if method == http.MethodGet {
		expected = http.StatusOK
	}
	if res.StatusCode != expected {
		return nil, fmt.Errorf("publisher returned HTTP %d", res.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, (1<<20)+1))
	if err != nil || len(b) > 1<<20 {
		return nil, errors.New("invalid publisher response")
	}
	return b, nil
}

func readVPSCatalog(ctx context.Context, cfg vpsConfig) (vpsCatalog, error) {
	var catalog vpsCatalog
	if cfg.ID != "" {
		var health struct {
			Installation string `json:"installation"`
		}
		body, err := vpsRequest(ctx, cfg, http.MethodGet, "/health", "", nil, -1)
		if err != nil {
			return catalog, err
		}
		if json.Unmarshal(body, &health) != nil || health.Installation != cfg.ID {
			return catalog, errors.New("publisher HTTPS origin does not match the installed instance")
		}
	}
	b, err := vpsRequest(ctx, cfg, http.MethodGet, "/manage/catalog", cfg.Admin, nil, -1)
	if err != nil {
		return catalog, err
	}
	if err = json.Unmarshal(b, &catalog); err != nil || catalog.Profiles == nil || catalog.Revision < 0 {
		return catalog, errors.New("incompatible publisher catalog")
	}
	u, _ := validatePublisherOrigin(cfg.Origin)
	for i := range catalog.Profiles {
		p := &catalog.Profiles[i]
		parts := strings.Split(p.Path, "/")
		if !profilePattern.MatchString(p.ID) || p.Nodes < 0 || len(parts) != 4 || parts[0] != "" ||
			parts[1] != "subscriptions" || !secretPattern.MatchString(parts[2]) || parts[3] != p.ID+".yaml" {
			return vpsCatalog{}, errors.New("invalid publisher profile")
		}
		p.Path = strings.TrimRight(u.String(), "/") + p.Path
	}
	return catalog, nil
}

func vpsJSON(c *gin.Context, dst any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 128<<10)
	if c.ShouldBindJSON(dst) != nil {
		c.JSON(400, gin.H{"error": "invalid VPS request"})
		return false
	}
	return true
}

func vpsError(c *gin.Context, status int, err error) {
	c.JSON(status, gin.H{"error": err.Error()})
}

func (app *App) installVPSRoutes(api *gin.RouterGroup) {
	r := api.Group("/lab/vps", func(c *gin.Context) { c.Header("Cache-Control", "no-store") })
	r.GET("/settings", app.getVPS)
	r.POST("/ssh", app.changeVPS)
	r.POST("/attach", app.attachVPS)
	r.POST("/auto", app.setVPSAuto)
	r.GET("/catalog", app.getVPSCatalog)
	r.POST("/profile", app.changeVPSProfile)
	r.POST("/publish", app.publishVPS)
}

func (app *App) getVPS(c *gin.Context) {
	vpsMu.Lock()
	defer vpsMu.Unlock()
	cfg, err := app.readVPS()
	if err != nil && !os.IsNotExist(err) {
		vpsError(c, 500, errors.New("cannot read local VPS settings"))
		return
	}
	c.JSON(200, gin.H{"id": cfg.ID, "origin": cfg.Origin, "host": cfg.Host, "port": cfg.Port, "user": cfg.User,
		"fingerprint": cfg.Fingerprint, "mode": cfg.Mode, "bind_port": cfg.BindPort, "ready": cfg.Ready,
		"auto": cfg.Auto, "last_run": cfg.LastRun, "delivery_error": lastVPSPublicationError()})
}

func (app *App) changeVPS(c *gin.Context) {
	var in struct {
		vpsSSH
		Action    string `json:"action"`
		Origin    string `json:"origin"`
		Mode      string `json:"mode"`
		BindPort  int    `json:"bind_port"`
		ConfirmID string `json:"confirm_id"`
	}
	if !vpsJSON(c, &in) {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 4*time.Minute)
	defer cancel()
	if in.Action == "fingerprint" {
		_, fingerprint, err := dialVPS(ctx, in.vpsSSH, true)
		if err != nil {
			vpsError(c, 502, err)
			return
		}
		c.JSON(200, gin.H{"fingerprint": fingerprint})
		return
	}
	switch in.Action {
	case "preflight", "install", "update", "remove":
	default:
		vpsError(c, 400, errors.New("invalid SSH action"))
		return
	}
	vpsMu.Lock()
	defer vpsMu.Unlock()
	cfg, err := app.readVPS()
	if err != nil && !os.IsNotExist(err) {
		vpsError(c, 500, errors.New("cannot read local VPS settings"))
		return
	}
	if cfg.Mode == "" && cfg.Origin != "" {
		vpsError(c, 409, errors.New("detach the current publisher before installing a managed instance"))
		return
	}
	if cfg.ID == "" {
		u, validation := validatePublisherOrigin(in.Origin)
		if validation != nil || in.BindPort < 1024 || in.BindPort > 65535 || (in.Mode != "proxy" && in.Mode != "automatic") {
			vpsError(c, 400, errors.New("HTTPS origin, valid local port and TLS mode are required"))
			return
		}
		if in.Mode == "automatic" && (u.Port() != "" || !hostPattern.MatchString(u.Hostname()) || !strings.Contains(u.Hostname(), ".") || net.ParseIP(u.Hostname()) != nil) {
			vpsError(c, 400, errors.New("automatic TLS requires a public DNS name and standard HTTPS port"))
			return
		}
		if in.Action == "update" || in.Action == "remove" {
			vpsError(c, 409, errors.New("managed installation required"))
			return
		}
		cfg = vpsConfig{Origin: strings.TrimRight(u.String(), "/"), Host: in.Host, Port: in.Port, User: in.User,
			Fingerprint: in.Fingerprint, BindPort: in.BindPort, Mode: in.Mode, Domain: u.Hostname()}
		cfg.ID, err = randomVPSValue(12)
		if err == nil {
			cfg.Admin, err = randomVPSValue(32)
		}
		if err == nil {
			cfg.Upload, err = randomVPSValue(32)
		}
		if err != nil {
			vpsError(c, 500, errors.New("could not generate VPS credentials"))
			return
		}
	} else if in.Host != cfg.Host || in.Port != cfg.Port || in.User != cfg.User || in.Fingerprint != cfg.Fingerprint {
		vpsError(c, 409, errors.New("SSH endpoint must match the saved installation"))
		return
	}
	if (in.Action == "remove" && in.ConfirmID != cfg.ID) || (in.Action == "install" && cfg.Ready) || (in.Action == "update" && !cfg.Ready) {
		vpsError(c, 409, errors.New("operation conflicts with current installation state or confirmation"))
		return
	}
	client, _, err := dialVPS(ctx, in.vpsSSH, false)
	if err != nil {
		vpsError(c, 502, err)
		return
	}
	defer client.Close()
	if in.Action == "install" {
		if err = app.saveVPS(cfg); err != nil {
			vpsError(c, 500, errors.New("could not save the installation record"))
			return
		}
	}
	if err = runVPSCommand(ctx, client, in.Action, cfg); err != nil {
		vpsError(c, 502, err)
		return
	}
	switch in.Action {
	case "remove":
		err = os.Remove(app.vpsPath())
	case "install":
		cfg.Ready = true
		cfg.Auto = true
		err = app.saveVPS(cfg)
	}
	if err != nil {
		vpsError(c, 500, errors.New("remote operation completed, but local settings could not be updated"))
		return
	}
	c.JSON(200, gin.H{"id": cfg.ID, "ready": cfg.Ready && in.Action != "remove"})
}

func (app *App) attachVPS(c *gin.Context) {
	var req struct {
		Origin string `json:"origin"`
		Admin  string `json:"admin"`
		Upload string `json:"upload"`
		Detach bool   `json:"detach"`
	}
	if !vpsJSON(c, &req) {
		return
	}
	vpsMu.Lock()
	defer vpsMu.Unlock()
	cfg, err := app.readVPS()
	if req.Detach && err == nil && cfg.Mode == "" {
		if err = os.Remove(app.vpsPath()); err != nil {
			vpsError(c, 500, errors.New("cannot detach publisher"))
			return
		}
		c.JSON(200, gin.H{"ready": false})
		return
	}
	if !os.IsNotExist(err) {
		vpsError(c, 409, errors.New("a publisher is already configured"))
		return
	}
	if _, err := validatePublisherOrigin(req.Origin); err != nil || !secretPattern.MatchString(req.Admin) || !secretPattern.MatchString(req.Upload) || req.Admin == req.Upload {
		vpsError(c, 400, errors.New("HTTPS origin and separate administration and upload tokens are required"))
		return
	}
	cfg = vpsConfig{Origin: strings.TrimRight(req.Origin, "/"), Admin: req.Admin, Upload: req.Upload, Ready: true, Auto:true}
	if _, err = readVPSCatalog(c.Request.Context(), cfg); err != nil {
		vpsError(c, 502, err)
		return
	}
	if err = app.saveVPS(cfg); err != nil {
		vpsError(c, 500, errors.New("cannot save publisher configuration"))
		return
	}
	c.JSON(200, gin.H{"ready": true})
}

func (app *App) setVPSAuto(c *gin.Context) {
	var req struct {
		Auto bool `json:"auto"`
	}
	if !vpsJSON(c, &req) {
		return
	}
	vpsMu.Lock()
	defer vpsMu.Unlock()
	cfg, err := app.readVPS()
	if err != nil || !cfg.Ready {
		vpsError(c, 409, errors.New("configure a publisher first"))
		return
	}
	cfg.Auto = req.Auto
	if req.Auto {app.vpsDelivery=vpsDeliveryState{}}
	if err = app.saveVPS(cfg); err != nil {
		vpsError(c, 500, errors.New("cannot save auto-publishing setting"))
		return
	}
	c.JSON(200, gin.H{"auto": cfg.Auto})
}

func (app *App) getVPSCatalog(c *gin.Context) {
	vpsMu.Lock()
	cfg, err := app.readVPS()
	vpsMu.Unlock()
	if err != nil || !cfg.Ready {
		vpsError(c, 409, errors.New("configure a publisher first"))
		return
	}
	catalog, err := readVPSCatalog(c.Request.Context(), cfg)
	if err != nil {
		vpsError(c, 502, err)
		return
	}
	c.JSON(200, catalog)
}

func (app *App) changeVPSProfile(c *gin.Context) {
	var req struct {
		ID       string `json:"id"`
		Revision int    `json:"revision"`
		Delete   bool   `json:"delete"`
	}
	if !vpsJSON(c, &req) {
		return
	}
	if !profilePattern.MatchString(req.ID) || req.Revision < 0 || (req.Delete && (req.ID == "global" || req.ID == "preferred")) {
		vpsError(c, 400, errors.New("invalid profile action"))
		return
	}
	vpsMu.Lock()
	defer vpsMu.Unlock()
	cfg, err := app.readVPS()
	if err != nil || !cfg.Ready {
		vpsError(c, 409, errors.New("configure a publisher first"))
		return
	}
	method := http.MethodPost
	if req.Delete {
		method = http.MethodDelete
	}
	if _, err = vpsRequest(c.Request.Context(), cfg, method, "/manage/profile/"+req.ID, cfg.Admin, nil, req.Revision); err != nil {
		vpsError(c, 502, err)
		return
	}
	c.JSON(200, gin.H{"updated": true})
}

// managedManifest preserves the legacy run-validation helper used by
// non-catalog publication tests and callers. Catalog generations require the
// App-aware path below so selected profile indexes and expiry are preserved.
func managedManifest(run string) ([]byte, error) {
	if !safeLabRun(run) {
		return nil, errors.New("invalid run ID")
	}
	dir := filepath.Join(check.CatalogPublicationBase(os.Getenv("SUB_CHECK_AUDIT_DIR")), run)
	var status struct {
		State string `json:"state"`
		Engine string `json:"engine"`
		Finished time.Time `json:"finished"`
		Sources int `json:"sources"`
		SourceStatus map[string]int `json:"source_status"`
	}
	b, ok := readLabJSON(filepath.Join(dir, "status.json"))
	if !ok || json.Unmarshal(b, &status) != nil || status.State != "complete" ||
		time.Since(status.Finished) > 24*time.Hour || time.Until(status.Finished) > time.Minute {
		return nil, errors.New("run is outdated or incomplete")
	}
	okSources := status.SourceStatus["ok"] + status.SourceStatus["cached"] + status.SourceStatus["empty"]
	if status.Engine != "catalog" && status.Sources > 0 && okSources*100 < 80*status.Sources {
		return nil, errors.New("less than 80% of sources were available; previous publication preserved")
	}
	var quality struct {
		Complete bool `json:"complete"`
		Exported int `json:"exported"`
	}
	b, ok = readLabJSON(filepath.Join(dir, "quality-status.json"))
	if !ok || json.Unmarshal(b, &quality) != nil || !quality.Complete || (quality.Exported < 1 && status.Engine != "catalog") {
		return nil, errors.New("quality pool is incomplete or empty")
	}
	f, err := os.Open(filepath.Join(dir, "quality-managed.json"))
	if err != nil {
		return nil, errors.New("run has no managed publication manifest")
	}
	defer f.Close()
	b, err = io.ReadAll(io.LimitReader(f, (32<<20)+1))
	if err != nil || len(b) == 0 || len(b) > 32<<20 {
		return nil, errors.New("managed publication manifest has an invalid size")
	}
	return b, nil
}

func (app *App) managedManifest(run string, cfg vpsConfig, publisherCheckedAt int64) ([]byte, string, error) {
	if !safeLabRun(run) {
		return nil, "", errors.New("invalid run ID")
	}
	dir := filepath.Join(check.CatalogPublicationBase(os.Getenv("SUB_CHECK_AUDIT_DIR")), run)
	var status struct {
		State        string         `json:"state"`
		Engine       string         `json:"engine"`
		Finished     time.Time      `json:"finished"`
		Sources      int            `json:"sources"`
		SourceStatus map[string]int `json:"source_status"`
	}
	b, ok := readLabJSON(filepath.Join(dir, "status.json"))
	if !ok || json.Unmarshal(b, &status) != nil || status.State != "complete" ||
		time.Since(status.Finished) > 24*time.Hour || time.Until(status.Finished) > time.Minute {
		return nil, "", errors.New("run is outdated or incomplete")
	}
	okSources := status.SourceStatus["ok"] + status.SourceStatus["cached"] + status.SourceStatus["empty"]
	if status.Engine != "catalog" && status.Sources > 0 && okSources*100 < 80*status.Sources {
		return nil, "", errors.New("less than 80% of sources were available; previous publication preserved")
	}
	var quality struct {
		Complete bool `json:"complete"`
		Exported int  `json:"exported"`
	}
	b, ok = readLabJSON(filepath.Join(dir, "quality-status.json"))
	if !ok || json.Unmarshal(b, &quality) != nil || !quality.Complete || (quality.Exported < 1 && status.Engine != "catalog") {
		return nil, "", errors.New("quality pool is incomplete or empty")
	}
	f, err := os.Open(filepath.Join(dir, "quality-managed.json"))
	if err != nil {
		return nil, "", errors.New("run has no managed publication manifest")
	}
	defer f.Close()
	b, err = io.ReadAll(io.LimitReader(f, (32<<20)+1))
	if err != nil || len(b) == 0 || len(b) > 32<<20 {
		return nil, "", errors.New("managed publication manifest has an invalid size")
	}
	if status.Engine != "catalog" {
		return b, "", nil
	}

	selectedIDs, selectionErr := app.readSelectedNodeIDs()
	if selectionErr != nil {
		return nil, "", errors.New("cannot read selected node list")
	}
	selectionDigest := selectedIDsDigest(selectedIDs)
	previousDigest := ""
	if app.vpsDelivery.origin == cfg.Origin && app.vpsDelivery.upload == cfg.Upload && app.vpsDelivery.run == run {
		previousDigest = app.vpsDelivery.selectionDigest
	}
	if selectionDigest == previousDigest {
		return b, selectionDigest, nil
	}

	var manifest struct {
		Version   int              `json:"version"`
		CheckedAt int64            `json:"checked_at"`
		Engine    string           `json:"engine"`
		Proxies   []json.RawMessage `json:"proxies"`
		Profiles  map[string][]int `json:"profiles"`
		ExpiresAt []int64          `json:"expires_at"`
		ConfigIDs []string         `json:"config_ids"`
	}
	if json.Unmarshal(b, &manifest) != nil || manifest.Version != 2 || manifest.Engine != "catalog" ||
		manifest.Profiles == nil || len(manifest.ExpiresAt) != len(manifest.Proxies) {
		return nil, "", errors.New("catalog publication manifest is invalid")
	}
	oldCount := len(manifest.Proxies)
	hasConfigIDs := len(manifest.ConfigIDs) == oldCount
	if len(manifest.ConfigIDs) != 0 && !hasConfigIDs {
		return nil, "", errors.New("catalog configuration index is inconsistent")
	}

	stamp := max(time.Now().Unix(), manifest.CheckedAt+1, publisherCheckedAt+1)
	if stamp > time.Now().Unix()+60 {
		return nil, "", errors.New("publisher clock is too far ahead to safely update this generation")
	}
	oldToNew := make(map[int]int, oldCount)
	newProxies := make([]json.RawMessage, 0, oldCount)
	newExpiry := make([]int64, 0, oldCount)
	var newConfigIDs []string
	if hasConfigIDs {
		newConfigIDs = make([]string, 0, oldCount)
	}
	for oldIndex, expires := range manifest.ExpiresAt {
		if expires <= stamp {
			continue
		}
		oldToNew[oldIndex] = len(newProxies)
		newProxies = append(newProxies, manifest.Proxies[oldIndex])
		newExpiry = append(newExpiry, expires)
		if hasConfigIDs {
			newConfigIDs = append(newConfigIDs, manifest.ConfigIDs[oldIndex])
		}
	}

	for name, indexes := range manifest.Profiles {
		remapped := make([]int, 0, len(indexes))
		for _, oldIndex := range indexes {
			if oldIndex < 0 || oldIndex >= oldCount {
				return nil, "", errors.New("catalog profile contains an invalid node index")
			}
			if newIndex, ok := oldToNew[oldIndex]; ok {
				remapped = append(remapped, newIndex)
			}
		}
		manifest.Profiles[name] = remapped
	}
	selected := make([]int, 0, len(selectedIDs))
	if hasConfigIDs {
		wanted := make(map[string]struct{}, len(selectedIDs))
		for _, id := range selectedIDs {
			wanted[strings.ToLower(id)] = struct{}{}
		}
		for i, id := range newConfigIDs {
			if _, ok := wanted[strings.ToLower(id)]; ok {
				selected = append(selected, i)
			}
		}
	}
	manifest.Profiles["selected"] = selected
	manifest.Proxies = newProxies
	manifest.ExpiresAt = newExpiry
	if hasConfigIDs {
		manifest.ConfigIDs = newConfigIDs
	} else {
		manifest.ConfigIDs = nil
	}
	manifest.CheckedAt = stamp
	b, err = json.Marshal(manifest)
	if err != nil || len(b) > 32<<20 {
		return nil, "", errors.New("catalog publication manifest has an invalid size")
	}
	return b, selectionDigest, nil
}

func (app *App) deliverVPS(ctx context.Context, cfg vpsConfig, run string, body []byte, selectionDigest string, catalog vpsCatalog) error {
	if strings.Contains(run, "-catalog-") && !catalog.CatalogExpiry {
		return errors.New("upgrade the managed publisher before publishing catalog generations: expiry capability is missing")
	}
	if _, err := vpsRequest(ctx, cfg, http.MethodPut, "/manage/publication", cfg.Upload, body, catalog.Revision); err != nil {
		return err
	}
	if check.CatalogEngineEnabled() {
		app.vpsDelivery = vpsDeliveryState{origin: cfg.Origin, upload: cfg.Upload, run: run, selectionDigest: selectionDigest, checked: time.Now()}
		return nil
	}
	cfg.LastRun = run
	return app.saveVPS(cfg)
}

func (app *App) publishVPS(c *gin.Context) {
	var req struct {
		Run     string `json:"run"`
		Confirm bool   `json:"confirm"`
	}
	if !vpsJSON(c, &req) {
		return
	}
	if !req.Confirm {
		vpsError(c, 400, errors.New("publication confirmation is required"))
		return
	}
	vpsMu.Lock()
	defer vpsMu.Unlock()
	cfg, err := app.readVPS()
	if err != nil || !cfg.Ready {
		vpsError(c, 409, errors.New("configure a publisher first"))
		return
	}
	catalog, err := readVPSCatalog(c.Request.Context(), cfg)
	if err != nil {
		vpsError(c, 502, err)
		return
	}
	body, selectionDigest, err := app.managedManifest(req.Run, cfg, catalog.CheckedAt)
	if err != nil {
		vpsError(c, 409, err)
		return
	}
	if err = app.deliverVPS(c.Request.Context(), cfg, req.Run, body, selectionDigest, catalog); err != nil {
		vpsError(c, 502, err)
		return
	}
	vpsPublicationError.Store(nil)
	c.JSON(200, gin.H{"published": true})
}

func (app *App) runVPSPublisher() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for range ticker.C {
		if !vpsMu.TryLock() {
			continue
		}
		app.publishNewestVPSRun()
		vpsMu.Unlock()
	}
}

func (app *App) publishNewestVPSRun() {
	cfg, err := app.readVPS()
	if err != nil || !cfg.Ready || !cfg.Auto {
		return
	}
	entries, err := os.ReadDir(check.CatalogPublicationBase(os.Getenv("SUB_CHECK_AUDIT_DIR")))
	if err != nil {
		return
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() > entries[j].Name() })
	var rejected string
	for _, entry := range entries {
		run := entry.Name()
		if !entry.IsDir() || !safeLabRun(run) {
			continue
		}
		if check.CatalogEngineEnabled() && !strings.Contains(run,"-catalog-"){continue}
		if !check.CatalogEngineEnabled() && strings.Contains(run,"-catalog-"){continue}
		selectionDigest:=app.selectedNodeDigest()
		if run < cfg.LastRun || (run==cfg.LastRun && (!check.CatalogEngineEnabled() || (selectionDigest==app.vpsDelivery.selectionDigest && time.Since(app.vpsDelivery.checked)<10*time.Minute))) {
			break
		}
		if _, err := os.Stat(filepath.Join(check.CatalogPublicationBase(os.Getenv("SUB_CHECK_AUDIT_DIR")), run, "status.json")); err != nil {
			if check.CatalogEngineEnabled(){rejected="latest catalog generation is incomplete";break}
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 75*time.Second)
		catalog, err := readVPSCatalog(ctx, cfg)
		if err != nil {
			cancel()
			message := err.Error()
			vpsPublicationError.Store(&message)
			return
		}
		body, selectionDigest, err := app.managedManifest(run, cfg, catalog.CheckedAt)
		if err != nil {
			cancel()
			if rejected == "" {
				rejected = err.Error()
			}
			if check.CatalogEngineEnabled(){break}
			continue
		}
		err = app.deliverVPS(ctx, cfg, run, body, selectionDigest, catalog)
		cancel()
		if err != nil {
			message := err.Error()
			vpsPublicationError.Store(&message)
		} else {
			vpsPublicationError.Store(nil)
		}
		return
	}
	if rejected != "" {
		vpsPublicationError.Store(&rejected)
	}
}
