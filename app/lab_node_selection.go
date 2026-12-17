package app

import (
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/skip2/go-qrcode"
	"github.com/BlackF1re/proxy-lab/check"
	proxyutils "github.com/BlackF1re/proxy-lab/proxy"
	"github.com/BlackF1re/proxy-lab/utils"
	"github.com/gin-gonic/gin"
)

const maxSelectedNodes = 5000

var selectedNodesMu sync.Mutex

type savedNodeSelection struct {
	IDs []string `json:"ids"`
}

func (app *App) selectedNodesPath() string {
	return filepath.Join(filepath.Dir(app.configPath), "lab-selected-nodes.json")
}

func normalizeSelectedIDs(ids []string) ([]string, error) {
	if len(ids) > maxSelectedNodes {
		return nil, fmt.Errorf("selection exceeds %d nodes", maxSelectedNodes)
	}
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.ToLower(strings.TrimSpace(id))
		raw, err := hex.DecodeString(id)
		if err != nil || len(raw) != 32 {
			return nil, fmt.Errorf("invalid node ID")
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	sort.Strings(out)
	return out, nil
}

func (app *App) readSelectedNodeIDsLocked() ([]string, error) {
	raw, err := os.ReadFile(app.selectedNodesPath())
	if os.IsNotExist(err) {
		return []string{}, nil
	}
	if err != nil {
		return nil, err
	}
	if len(raw) > 1<<20 {
		return nil, fmt.Errorf("saved node selection is too large")
	}
	var state savedNodeSelection
	if err = json.Unmarshal(raw, &state); err != nil {
		return nil, fmt.Errorf("saved node selection is invalid")
	}
	return normalizeSelectedIDs(state.IDs)
}

func (app *App) readSelectedNodeIDs() ([]string, error) {
	selectedNodesMu.Lock()
	defer selectedNodesMu.Unlock()
	return app.readSelectedNodeIDsLocked()
}

func (app *App) writeSelectedNodeIDsLocked(ids []string) error {
	normalized, err := normalizeSelectedIDs(ids)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(savedNodeSelection{IDs: normalized})
	if err != nil {
		return err
	}
	return utils.WritePreference(app.selectedNodesPath(), raw)
}

func selectedIDsDigest(ids []string) string {
	normalized, err := normalizeSelectedIDs(ids)
	if err != nil || len(normalized) == 0 {
		sum := sha256.Sum256(nil)
		return hex.EncodeToString(sum[:])
	}
	sum := sha256.Sum256([]byte(strings.Join(normalized, "\n")))
	return hex.EncodeToString(sum[:])
}

func (app *App) selectedNodeDigest() string {
	ids, err := app.readSelectedNodeIDs()
	if err != nil {
		return ""
	}
	return selectedIDsDigest(ids)
}

func (app *App) getNodeSelection(c *gin.Context) {
	if !check.CatalogEngineEnabled() {
		c.JSON(http.StatusConflict, gin.H{"error": "Node selection is available in continuous catalog mode"})
		return
	}
	ids, err := app.readSelectedNodeIDs()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Cannot read node selection"})
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"ids": ids, "count": len(ids)})
}

func (app *App) updateNodeSelection(c *gin.Context) {
	if !check.CatalogEngineEnabled() {
		c.JSON(http.StatusConflict, gin.H{"error": "Node selection is available in continuous catalog mode"})
		return
	}
	var req struct {
		Add    []string `json:"add"`
		Remove []string `json:"remove"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 512<<10)
	if c.ShouldBindJSON(&req) != nil || len(req.Add) > maxSelectedNodes || len(req.Remove) > maxSelectedNodes {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid node selection"})
		return
	}
	add, err := normalizeSelectedIDs(req.Add)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	remove, err := normalizeSelectedIDs(req.Remove)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	control, err := check.ReadLabControl()
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Catalog settings are unavailable"})
		return
	}
	if len(add) > 0 {
		eligible, err := readFreshCatalogConfigIDs(check.CatalogPublicationBase(os.Getenv("SUB_CHECK_AUDIT_DIR")), time.Now().Unix())
		if err != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "The current quality-approved catalog is unavailable"})
			return
		}
		for _, id := range add {
			if _, ok := eligible[id]; !ok {
				c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "Only fresh, quality-approved nodes can be added to a subscription"})
				return
			}
		}
		found, err := check.ReadCatalogNodeConfigs(os.Getenv("SUB_CHECK_AUDIT_DIR"), control, add)
		if err != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Node database is unavailable"})
			return
		}
		if len(found) != len(add) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "One or more selected nodes no longer exist"})
			return
		}
	}

	selectedNodesMu.Lock()
	current, err := app.readSelectedNodeIDsLocked()
	if err == nil {
		set := make(map[string]struct{}, len(current)+len(add))
		for _, id := range current {
			set[id] = struct{}{}
		}
		for _, id := range remove {
			delete(set, id)
		}
		for _, id := range add {
			set[id] = struct{}{}
		}
		next := make([]string, 0, len(set))
		for id := range set {
			next = append(next, id)
		}
		err = app.writeSelectedNodeIDsLocked(next)
		if err == nil {
			current, err = app.readSelectedNodeIDsLocked()
		}
	}
	selectedNodesMu.Unlock()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Cannot save node selection"})
		return
	}
	app.scheduleVPSSelectionPublication()
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"ids": current, "count": len(current)})
}

func (app *App) scheduleVPSSelectionPublication() {
	go func() {
		if !vpsMu.TryLock() {
			return
		}
		defer vpsMu.Unlock()
		app.publishNewestVPSRun()
	}()
}

func (app *App) getNodeShare(c *gin.Context) {
	if !check.CatalogEngineEnabled() {
		c.JSON(http.StatusConflict, gin.H{"error": "Individual node export is available in continuous catalog mode"})
		return
	}
	id := strings.ToLower(strings.TrimSpace(c.Query("id")))
	control, err := check.ReadLabControl()
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Catalog settings are unavailable"})
		return
	}
	proxy, err := check.ReadCatalogNodeConfig(os.Getenv("SUB_CHECK_AUDIT_DIR"), control, id)
	if errors.Is(err, sql.ErrNoRows) {
		c.JSON(http.StatusNotFound, gin.H{"error": "Node no longer exists"})
		return
	}
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "Cannot read node configuration"})
		return
	}
	uri, err := proxyutils.ShareURI(proxy)
	if err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error()})
		return
	}
	qrDataURL := ""
	qrError := ""
	png, qrErr := qrcode.Encode(uri, qrcode.Low, 384)
	if qrErr != nil {
		qrError = "This URI is too large for a QR code; copy the share link instead."
	} else {
		qrDataURL = "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
	}
	name, _ := proxy["name"].(string)
	protocol, _ := proxy["type"].(string)
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{
		"id": id, "name": name, "protocol": protocol, "uri": uri,
		"qr_data_url": qrDataURL, "qr_error": qrError,
	})
}
