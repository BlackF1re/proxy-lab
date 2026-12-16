package check

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"time"

	"gopkg.in/yaml.v3"
	"github.com/BlackF1re/proxy-lab/config"
	proxyutils "github.com/BlackF1re/proxy-lab/proxy"
)

const (
	catalogNew = 0
	catalogAlive = 1
	catalogFailed = 2
	catalogLease = 15 * time.Minute
)

type catalogJob struct {
	id        int64
	token     string
	node      map[string]any
	class     int
	latency   time.Duration
	failures  int
	suspected bool
	preferred string
	timeout   time.Duration
}

type catalogSample struct {
	Passed bool    `json:"passed"`
	Mbps   float64 `json:"mbps"`
}

func (c *labCatalog) jobScope() string {
	window, passes := 0, 0
	if c.control.Quality != nil {
		window, passes = c.control.Quality.QualityWindow, c.control.Quality.QualityMinPasses
	}
	dns, _ := json.Marshal(config.GlobalConfig.DNS)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s|%d|%d|%s", c.scope, labScope(c.control), labQualityPolicy(c.control), window, passes, dns))))
}
