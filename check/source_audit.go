package check

import (
	"context"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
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

	"github.com/BlackF1re/proxy-lab/config"
	proxyutils "github.com/BlackF1re/proxy-lab/proxy"
	"github.com/BlackF1re/proxy-lab/utils"
)

type auditSource struct {
	url, status string
	parsed      int
}
type auditNode struct {
	protocol, network, server, port string
	sources                         map[string]struct{}
	checked, alive, measured        bool
	reason                          string
	latency                         int64
	speed                           int
	priority                        uint8
	queueIndex                      int
}
type sourceAudit struct {
 catalogWeb bool
	dir              string
	start            time.Time
	mu               sync.Mutex
	sources          map[string]*auditSource
	nodes            map[string]*auditNode
	unidentified     int
	previousFailures map[string]struct{}
	control          *LabControl
	quality          *qualitySettings
	qualityResults   map[string]qualityOutcome
	store            *labStore
	storeErr         error
	ctx context.Context
	baseline map[string]any
	qualityComplete bool
	timing [9]stageTiming
	sourceBodyBytes atomic.Uint64
	checkpoint      bool
	resumeKey       string
	emptyNodeHistory bool
}

func newSourceAudit(base string) (*sourceAudit, error) {
	if base == "" {
		return nil, nil
	}
	previous, err := loadPreviousFailures(os.Getenv("SUB_CHECK_HISTORY_DIR"), time.Now())
	if err != nil {
		return nil, err
	}
	control, err := ReadLabControl()
	if err != nil {
		return nil, err
	}
	quality := control.Quality
	if err := os.MkdirAll(base, 0700); err != nil {
		return nil, err
	}
	key := checkpointKey(control)
	dir, err := checkpointDir(base, key)
	if err != nil { return nil, err }
	resuming := dir != ""
	if !resuming {
		dir, err = os.MkdirTemp(base, "run-"+time.Now().UTC().Format("20060102-150405")+"-")
		if err != nil { return nil, err }
	}
	store, err := openLabStore(base, control, filepath.Base(dir))
	if err != nil {
		return nil, err
	}
	if importDir := os.Getenv("SUB_CHECK_IMPORT_DIR"); importDir != "" {
		if err = store.importLegacy(importDir, time.Now()); err != nil {
			store.close()
			return nil, fmt.Errorf("historical import: %w", err)
		}
	}
	hasHistory, err := store.hasNodeHistory()
	if err != nil {
		store.close()
		return nil, err
	}
	return &sourceAudit{store: store, dir: dir, start: time.Now(), sources: map[string]*auditSource{}, nodes: map[string]*auditNode{}, previousFailures: previous, control: control, quality: quality, qualityResults: map[string]qualityOutcome{}, checkpoint: resuming, resumeKey: key, emptyNodeHistory: !hasHistory}, nil
}

func (a *sourceAudit) source(raw, status string, count int) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if status=="ok"||status=="cached"||status=="empty"{labProgress.sourceOK.Add(1)}
	if status=="cached"{labProgress.sourceCached.Add(1)}
	if status=="deferred_source_failure"{labProgress.sourceDeferred.Add(1)}
	labProgress.sourceDone.Add(1)
	id := sourceID(raw)
	display := raw
	if u, err := url.Parse(raw); err == nil {
		u.User = nil
		u.Fragment = ""
		if u.RawQuery != "" {
			u.RawQuery = ""
			u.ForceQuery = false
			display = u.String() + " [query omitted]"
		} else {
			display = u.String()
		}
	}
	a.sources[id] = &auditSource{url: display, status: status, parsed: count}
}

func auditField(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func (a *sourceAudit) add(p map[string]any) {
	server, _ := p["server"].(string)
	id := proxyutils.ConfigID(p)
	if server == "" || id == "" {
		a.unidentified++
		return
	}
	a.addIdentified(p, server, id)
}

func (a *sourceAudit) addIdentified(p map[string]any, server, id string) {
	raw, _ := p["sub_url"].(string)
	sid := sourceID(raw)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sources[sid] == nil {
		a.sources[sid] = &auditSource{status: "history_or_unknown"}
	}
	n := a.nodes[id]
	if n == nil {
		n = &auditNode{protocol: auditField(p["type"]), network: auditField(p["network"]), server: server, port: auditField(p["port"]), sources: map[string]struct{}{}}
		a.nodes[id] = n
	}
	n.sources[sid] = struct{}{}
}

// A previous failure is a scheduling decision, not a fresh test result.
// A previous successful node must always be rechecked.
func (a *sourceAudit) deferPreviousFailure(p map[string]any) bool {
	if a == nil {
		return false
	}
	return a.deferPreviousFailureID(proxyutils.ConfigID(p))
}

func (a *sourceAudit) deferPreviousFailureID(id string) bool {
	_, old := a.previousFailures[id]
	deferIt := old
	if a.store != nil && !a.emptyNodeHistory {
		due, known, priority, e := a.store.classify(id, time.Now())
		if e != nil {
			a.rememberStoreError(e)
			return false
		}
		if n := a.nodes[id]; n != nil {
			n.priority = priority
		}
		if known {
			deferIt = !due
		}
	}
	if !deferIt || (a.control != nil && a.control.ForceFull) {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	n := a.nodes[id]
	if n == nil {
		return false
	}
	n.reason = "deferred_previous_failure"
	return true
}

// Import one fully checked round from the same lab/network. Reports with
// unidentified input records are allowed only if every identified row was checked.
// Expired history fails open (all candidates are tested).
func loadPreviousFailures(dir string, now time.Time) (map[string]struct{}, error) {
	if dir == "" {
		return nil, nil
	}
	data, err := os.ReadFile(filepath.Join(dir, "status.json"))
	if err != nil {
		return nil, err
	}
	var s struct {
		Finished time.Time `json:"finished"`
		Unique   int       `json:"unique"`
		Checked  int       `json:"checked"`
		Alive    int       `json:"alive"`
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, err
	}
	if s.Finished.IsZero() || s.Finished.After(now.Add(5*time.Minute)) || s.Unique <= 0 || s.Checked != s.Unique || s.Alive < 0 || s.Alive > s.Checked {
		return nil, fmt.Errorf("history is not a fully checked identified round")
	}
	if now.Sub(s.Finished) > 24*time.Hour {
		return nil, nil
	}
	f, err := os.Open(filepath.Join(dir, "nodes.csv"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r := csv.NewReader(f)
	header, err := r.Read()
	if err != nil {
		return nil, err
	}
	if len(header) < 8 || strings.TrimPrefix(header[0], "\ufeff") != "config_id" || header[5] != "checked" || header[6] != "alive" || header[7] != "reason" {
		return nil, fmt.Errorf("invalid history CSV header")
	}
	seen := make(map[string]struct{}, s.Unique)
	failed := make(map[string]struct{}, s.Checked-s.Alive)
	alive := 0
	for {
		row, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		id := row[0]
		if _, err := hex.DecodeString(id); len(id) != 64 || err != nil || row[5] != "true" {
			return nil, fmt.Errorf("invalid history row")
		}
		if _, ok := seen[id]; ok {
			return nil, fmt.Errorf("duplicate history ID")
		}
		seen[id] = struct{}{}
		switch row[6] {
		case "true":
			alive++
		case "false":
			if row[7] == "" || row[7] == "deferred_previous_failure" {
				return nil, fmt.Errorf("missing historical failure")
			}
			failed[id] = struct{}{}
		default:
			return nil, fmt.Errorf("invalid history result")
		}
	}
	if len(seen) != s.Unique || alive != s.Alive {
		return nil, fmt.Errorf("history counts mismatch")
	}
	return failed, nil
}

func (a *sourceAudit) probe(p map[string]any, failure string, latency ...time.Duration) {
	id := proxyutils.ConfigID(p)
	var ms int64
	if len(latency) != 0 {
		ms = latency[0].Milliseconds()
	}
	a.mu.Lock()
	if n := a.nodes[id]; n != nil {
		n.checked = true
		n.alive = failure == ""
		n.reason = failure
		n.latency = ms
	}
	a.mu.Unlock()
	if a.store != nil {
		if err := a.store.probe(id, p, failure, time.Now(), ms); err != nil {
			a.rememberStoreError(err)
		}
	}
}

func (n *auditNode) fast() bool { return n.alive && n.measured && n.speed >= 250 && n.latency <= 1500 }

func auditSpeed(client *http.Client, target string) (int, error) {
	u, err := url.Parse(target)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return 0, fmt.Errorf("invalid HTTPS speed URL")
	}
	expected := int64(config.GlobalConfig.DownloadMB) << 20
	if expected <= 0 || expected > 32<<20 {
		return 0, fmt.Errorf("invalid speed payload size")
	}
	timeout := time.Duration(config.GlobalConfig.DownloadTimeout) * time.Second
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	c := *client
	c.Timeout = timeout
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept-Encoding", "identity")
	start := time.Now()
	resp, err := c.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("unexpected speed HTTP status: %d", resp.StatusCode)
	}
	if resp.ContentLength >= 0 && resp.ContentLength != expected {
		return 0, fmt.Errorf("unexpected content length")
	}
	n, err := io.Copy(io.Discard, io.LimitReader(resp.Body, expected+1))
	if err != nil || n != expected {
		return 0, fmt.Errorf("incomplete or unexpected speed payload")
	}
	return int(float64(n) / 1024 / time.Since(start).Seconds()), nil
}

type auditCounts struct{ unique, checked, alive, measured, fast, exclusiveAlive, exclusiveFast int }

func auditSafe(s string) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " ")
	t := strings.TrimSpace(s)
	if t != "" && strings.ContainsRune("=+-@", rune(t[0])) {
		return "'" + s
	}
	return s
}

func (a *sourceAudit) diagnosticsEnabled() bool {return a.control!=nil&&a.control.Diagnostics}

func writeOptionalAuditCSV(enabled bool,path string,header []string,emit func(func([]string) error)error)error{
	if !enabled{return emit(func([]string)error{return nil})}
	return writeAuditCSV(path,header,emit)
}

func writeAuditCSV(path string, header []string, emit func(func([]string) error) error) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.WriteString("\ufeff"); err != nil {
		return err
	}
	w := csv.NewWriter(f)
	if err := w.Write(header); err != nil {
		return err
	}
	err = emit(func(row []string) error {
		for i := range row {
			row[i] = auditSafe(row[i])
		}
		return w.Write(row)
	})
	w.Flush()
	if err != nil {
		return err
	}
	if err := w.Error(); err != nil {
		return err
	}
	return f.Close()
}

func (a *sourceAudit) rememberStoreError(e error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.storeErr == nil {
		a.storeErr = e
	}
}
func (a *sourceAudit) finish(results []Result, roundErr error) error {
	if a.store != nil {
		defer a.store.close()
		if a.storeErr==nil&&roundErr==nil{
			if e:=a.store.saveSources(a.sources);e!=nil{a.storeErr=e}
			if a.storeErr==nil{if e:=a.store.pruneRoundHistory(context.Background(),time.Now());e!=nil{a.storeErr=e}}
		}
	}
	if a.storeErr != nil {
		return fmt.Errorf("persistent result storage: %w", a.storeErr)
	}
	if a.quality!=nil && roundErr==nil {
		reconcileEgress(results)
		for _,r:=range results{
			id:=proxyutils.ConfigID(r.Proxy)
			o,ok:=a.qualityResults[id];if !ok{continue}
			if o.country==r.Country&&o.geoProvider==r.EgressProvider&&o.asn==r.EgressASN&&o.egressState==r.EgressState{continue}
			o.country,o.geoProvider,o.asn,o.egressState=r.Country,r.EgressProvider,r.EgressASN,r.EgressState
			a.qualityResults[id]=o
			if a.store!=nil{if e:=a.store.quality(id,o);e!=nil{return e}}
		}
	}
	for _, r := range results {
		if n := a.nodes[proxyutils.ConfigID(r.Proxy)]; n != nil {
			n.latency = r.Latency.Milliseconds()
			n.measured, n.speed = r.SpeedMeasured, r.Speed
		}
	}
	counts := map[string]*auditCounts{}
	for sid := range a.sources {
		counts[sid] = &auditCounts{}
	}
	ids := make([]string, 0, len(a.nodes))
	checked, alive, measured, fast, deferred := 0, 0, 0, 0, 0
	failures := map[string]int{}
	protocols := map[string]*[3]int{}
	latencyHistogram := make([]int, 6)
	sourceStatus := map[string]int{}
	parsed := 0
	for _, s := range a.sources {
		sourceStatus[s.status]++
		parsed += s.parsed
	}
	for id, n := range a.nodes {
		ids = append(ids, id)
		if n.checked {
			checked++
		} else if n.reason == "deferred_previous_failure" {
			deferred++
		}
		proto := n.protocol
		if proto == "" {
			proto = "unknown"
		}
		pc := protocols[proto]
		if pc == nil {
			pc = &[3]int{}
			protocols[proto] = pc
		}
		if n.checked {
			pc[0]++
			if !n.alive {
				failures[n.reason]++
			}
		} else if n.reason == "deferred_previous_failure" {
			pc[2]++
		}
		if n.alive {
			alive++
			pc[1]++
			idx := 0
			for _, v := range []int64{250, 500, 1000, 2000, 5000} {
				if n.latency >= v {
					idx++
				}
			}
			latencyHistogram[idx]++
		}
		if n.measured {
			measured++
		}
		if n.fast() {
			fast++
		}
		for sid := range n.sources {
			c := counts[sid]
			c.unique++
			if n.checked {
				c.checked++
			}
			if n.alive {
				c.alive++
				if len(n.sources) == 1 {
					c.exclusiveAlive++
				}
			}
			if n.measured {
				c.measured++
			}
			if n.fast() {
				c.fast++
				if len(n.sources) == 1 {
					c.exclusiveFast++
				}
			}
		}
	}
	sort.Strings(ids)
	sids := make([]string, 0, len(counts))
	for sid := range counts {
		sids = append(sids, sid)
	}
	sort.Slice(sids, func(i, j int) bool {
		x, y := counts[sids[i]], counts[sids[j]]
		if x.exclusiveFast != y.exclusiveFast {
			return x.exclusiveFast > y.exclusiveFast
		}
		if x.exclusiveAlive != y.exclusiveAlive {
			return x.exclusiveAlive > y.exclusiveAlive
		}
		if x.alive != y.alive {
			return x.alive > y.alive
		}
		return sids[i] < sids[j]
	})
	atoi := strconv.Itoa
	if err := writeAuditCSV(filepath.Join(a.dir, "sources.csv"), []string{"source_id", "url", "status", "parsed", "unique", "checked", "alive", "alive_percent", "speed_measured", "fast", "exclusive_alive", "exclusive_fast"}, func(write func([]string) error) error {
		for _, sid := range sids {
			s, c := a.sources[sid], counts[sid]
			pct := ""
			if c.checked > 0 {
				pct = fmt.Sprintf("%.2f", 100*float64(c.alive)/float64(c.checked))
			}
			if err := write([]string{sid, s.url, s.status, atoi(s.parsed), atoi(c.unique), atoi(c.checked), atoi(c.alive), pct, atoi(c.measured), atoi(c.fast), atoi(c.exclusiveAlive), atoi(c.exclusiveFast)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if a.diagnosticsEnabled(){
	if err := writeAuditCSV(filepath.Join(a.dir, "nodes.csv"), []string{"config_id", "protocol", "transport", "server", "port", "checked", "alive", "reason", "latency_ms", "speed_KiB_s", "speed_measured", "fast", "source_count"}, func(write func([]string) error) error {
		for _, id := range ids {
			n := a.nodes[id]
			lat, speed := "", ""
			if n.alive {
				lat = strconv.FormatInt(n.latency, 10)
			}
			if n.measured {
				speed = atoi(n.speed)
			}
			if err := write([]string{id, n.protocol, n.network, n.server, n.port, strconv.FormatBool(n.checked), strconv.FormatBool(n.alive), n.reason, lat, speed, strconv.FormatBool(n.measured), strconv.FormatBool(n.fast()), atoi(len(n.sources))}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if err := writeAuditCSV(filepath.Join(a.dir, "memberships.csv"), []string{"config_id", "source_id"}, func(write func([]string) error) error {
		for _, id := range ids {
			for sid := range a.nodes[id].sources {
				if err := write([]string{id, sid}); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	}
	if a.quality != nil {
		if err := a.writeQuality(results, roundErr == nil && checked+deferred == len(ids)); err != nil {
			return err
		}
	}
	state := "complete"
	if roundErr != nil || checked+deferred != len(ids) || (a.quality!=nil && !a.qualityComplete) {
		state = "incomplete"
	}
	data, err := json.MarshalIndent(map[string]any{"state": state, "started": a.start, "finished": time.Now(), "sources": len(sids), "unique": len(ids), "checked": checked, "deferred_previous_failure": deferred, "alive": alive, "speed_measured": measured, "fast": fast, "unidentified": a.unidentified, "invalid_input":a.unidentified, "fast_min_KiB_s": 250, "fast_max_latency_ms": 1500, "parsed": parsed, "failure_reasons": failures, "protocols": protocols, "latency_histogram": latencyHistogram, "source_status": sourceStatus, "progress":LabProgress(), "force_full":a.control!=nil&&a.control.ForceFull,"allow_http_sources":a.control!=nil&&a.control.AllowHTTPSource, "proxy_received_bytes":TotalBytes.Load(),"proxy_sent_bytes":TotalSentBytes.Load(),"source_body_bytes":a.sourceBodyBytes.Load(), "timings":a.timings()}, "", "  ")
	if err != nil {
		return err
	}
	if err=utils.WriteFileAtomic(filepath.Join(a.dir,"status.json"),data);err!=nil{return err}
	if state!="complete" && roundErr==nil {return fmt.Errorf("check did not produce a complete identified report")}
	return nil
}
