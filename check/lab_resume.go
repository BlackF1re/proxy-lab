package check

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/gob"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BlackF1re/proxy-lab/config"
	"github.com/BlackF1re/proxy-lab/utils"
)

const pendingLabFile = "pending-run.json"

type labCheckpoint struct {
	Run string
	Key string
}

func checkpointKey(c *LabControl) string {
	settings := *c
	settings.PublishURL, settings.PublishUser = "", ""
	settings.LocalShare,settings.LocalSharePort,settings.LocalShareToken=false,0,""
	settings.Continuous, settings.IntervalMinutes = false, 0
	global := *config.GlobalConfig
	global.APIKey, global.ListenPort, global.OutputDir = "", "", ""
	global.EnableWebUI, global.PrintProgress = false, false
	global.CheckInterval, global.CronExpression = 0, ""
	data, _ := json.Marshal([]any{1, settings, global,
		os.Getenv("SUB_CHECK_LOCAL_INPUT"), os.Getenv("SUB_CHECK_PROVENANCE_DIR"),
		os.Getenv("SUB_CHECK_TRUST_PRIVATE_NETWORK"), os.Getenv("SUB_CHECK_SKIP"), lowMemoryProfile()})
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func pendingCheckpoint(base string) (labCheckpoint, error) {
	var p labCheckpoint
	b, err := os.ReadFile(filepath.Join(base, pendingLabFile))
	if err != nil {
		return p, err
	}
	if err = json.Unmarshal(b, &p); err != nil {
		return p, fmt.Errorf("invalid pending run: %w", err)
	}
	if !strings.HasPrefix(p.Run, "run-") || filepath.Base(p.Run) != p.Run || strings.ContainsAny(p.Run, "/\\:") {
		return p, errors.New("invalid pending run directory")
	}
	return p, nil
}

func HasPendingLabRun() bool {
	base := os.Getenv("SUB_CHECK_AUDIT_DIR")
	if base == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(base, pendingLabFile))
	return err == nil
}

func checkpointDir(base, key string) (string, error) {
	p, err := pendingCheckpoint(base)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	dir := filepath.Join(base, p.Run)
	if p.Key != key {
		return "", FinishLabCheckpoint(dir)
	}
	return dir, nil
}

func FinishLabCheckpoint(dir string) error {
	if dir == "" {
		return nil
	}
	base := filepath.Dir(dir)
	p, err := pendingCheckpoint(base)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if p.Run != filepath.Base(dir) {
		return nil
	}
	db, err := sql.Open(labSQLiteDriver, filepath.Join(base, "lab.sqlite"))
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _,err=db.Exec("PRAGMA busy_timeout=5000");err!=nil{return err}
	for{
		if err=guardStorageWAL(context.Background(),db,filepath.Join(base,"lab.sqlite"));err!=nil{return err}
		res,e:=db.Exec("DELETE FROM round_results WHERE rowid IN (SELECT rowid FROM round_results WHERE run=? LIMIT 1024)",p.Run)
		if e!=nil{return e}
		n,e:=res.RowsAffected();if e!=nil{return e};if n<1024{break}
	}
	if err = os.Remove(filepath.Join(base, pendingLabFile)); err != nil {
		return err
	}
	for _, name := range []string{"queue.bin", "queue.gob"} {
		if err = os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func restoreQualityOutcome(raw []byte) (qualityOutcome, error) {
	var q struct {
		Stage                 string
		Content, Repeats      int
		Small                 float64 `json:"small_mbps"`
		Large                 float64 `json:"large_mbps"`
		Header                int64   `json:"header_ms"`
		Body                  float64 `json:"body_mbps"`
		Total                 float64 `json:"total_mbps"`
		SecondaryTotal        float64 `json:"secondary_total_mbps"`
		TransferMS            int64   `json:"body_duration_ms"`
		TransferBytes         int64   `json:"body_bytes"`
		Confirm               float64 `json:"confirmation_mbps"`
		ConfirmTotal          float64 `json:"confirmation_total_mbps"`
		ConfirmMS             int64   `json:"confirmation_body_ms"`
		ConfirmBytes          int64   `json:"confirmation_bytes"`
		GeoProvider           string  `json:"geo_provider"`
		Targets               []qualityTargetResult
		Failure, Country, ASN string
		Primary               float64 `json:"primary_mbps"`
		Secondary             float64 `json:"secondary_mbps"`
		EgressIP              string  `json:"egress_ip"`
		VerifiedIP            string  `json:"independent_egress"`
		EgressState           string  `json:"egress_verification"`
	}
	if err := json.Unmarshal(raw, &q); err != nil {
		return qualityOutcome{}, err
	}
	if q.Stage == "" || q.Stage == "ready_speed" {
		return qualityOutcome{}, errors.New("incomplete checkpoint quality result")
	}
	return qualityOutcome{
		stage: q.Stage, content: q.Content, repeats: q.Repeats, small: q.Small, large: q.Large, ttfbMS: q.Header,
		bodyMbps: q.Body, totalMbps: q.Total, secondaryTotal: q.SecondaryTotal, transferMS: q.TransferMS,
		transferBytes: q.TransferBytes, confirmMbps: q.Confirm, confirmTotalMbps: q.ConfirmTotal, confirmMS: q.ConfirmMS,
		confirmBytes: q.ConfirmBytes, geoProvider: q.GeoProvider, targets: q.Targets, failure: q.Failure,
		primary: q.Primary, secondary: q.Secondary, country: q.Country, egressIP: q.EgressIP, verifiedIP: q.VerifiedIP,
		asn: q.ASN, egressState: q.EgressState,
	}, nil
}

type savedQueue struct {
	Started                    time.Time
	Records                    []candidateRecord
	Priorities                 []uint8
	Totals                     map[string]int
	Total, Nodes, Unidentified int
	SourceBytes                uint64
	Progress                   map[string]uint64
	Sources                    map[string]savedSource
}

type savedSource struct {
	URL, Status string
	Parsed      int
}

type savedAuditNode struct {
	ID, Protocol, Network, Server, Port, Reason string
	Sources                                     map[string]struct{}
	Priority                                    uint8
}

func (a *sourceAudit) saveQueue(s *candidateSpool) error {
	if err := s.file.Sync(); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(a.dir, "queue.gob"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	defer func() {
		if !a.checkpoint {
			f.Close()
			_ = os.Remove(f.Name())
		}
	}()
	w := bufio.NewWriterSize(f, 64<<10)
	enc := gob.NewEncoder(w)
	sources := make(map[string]savedSource, len(a.sources))
	for id, source := range a.sources {
		sources[id] = savedSource{source.url, source.status, source.parsed}
	}
	header := savedQueue{
		Started: a.start, Records: s.records, Priorities: s.priorities, Totals: s.totals, Total: s.total,
		Nodes: len(a.nodes), Unidentified: a.unidentified, SourceBytes: a.sourceBodyBytes.Load(), Progress: LabProgress(), Sources: sources,
	}
	if err = enc.Encode(header); err != nil {
		return err
	}
	for id, n := range a.nodes {
		if err = enc.Encode(savedAuditNode{id, n.protocol, n.network, n.server, n.port, n.reason, n.sources, n.priority}); err != nil {
			return err
		}
	}
	if err = w.Flush(); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	b, err := json.Marshal(labCheckpoint{filepath.Base(a.dir), a.resumeKey})
	if err != nil {
		return err
	}
	if err = utils.WriteFileAtomic(filepath.Join(filepath.Dir(a.dir), pendingLabFile), b); err != nil {
		return err
	}
	a.checkpoint = true
	return nil
}

func (a *sourceAudit) loadQueue(s *candidateSpool) error {
	f, err := os.Open(filepath.Join(a.dir, "queue.gob"))
	if err != nil {
		return err
	}
	defer f.Close()
	dec := gob.NewDecoder(bufio.NewReaderSize(f, 64<<10))
	var h savedQueue
	if err = dec.Decode(&h); err != nil {
		return err
	}
	stat, err := s.file.Stat()
	if err != nil {
		return err
	}
	if len(h.Records) != len(h.Priorities) {
		return errors.New("invalid checkpoint priorities")
	}
	var size int64
	for _, r := range h.Records {
		if r.Offset != size || r.Size <= 0 || int64(r.Size) > stat.Size()-size {
			return errors.New("invalid checkpoint candidate record")
		}
		size += int64(r.Size)
	}
	if size != stat.Size() {
		return errors.New("incomplete checkpoint queue")
	}
	for range h.Nodes {
		var n savedAuditNode
		if err = dec.Decode(&n); err != nil {
			return err
		}
		a.nodes[n.ID] = &auditNode{protocol: n.Protocol, network: n.Network, server: n.Server, port: n.Port,
			reason: n.Reason, sources: n.Sources, priority: n.Priority}
	}
	for i, record := range h.Records {
		n := a.nodes[record.ID]
		if n == nil || n.queueIndex != 0 {
			return errors.New("invalid checkpoint candidate ID")
		}
		n.queueIndex = i + 1
	}
	for id, source := range h.Sources {
		a.sources[id] = &auditSource{source.URL, source.Status, source.Parsed}
	}
	a.start, a.unidentified = h.Started, h.Unidentified
	a.sourceBodyBytes.Store(h.SourceBytes)
	s.records, s.priorities, s.totals, s.total, s.size = h.Records, h.Priorities, h.Totals, h.Total, size
	labProgress.started.Store(h.Progress["started"])
	labProgress.sourceTotal.Store(h.Progress["source_total"])
	labProgress.sourceDone.Store(h.Progress["source_done"])
	labProgress.sourceOK.Store(h.Progress["source_ok"])
	labProgress.sourceCached.Store(h.Progress["source_cached"])
	labProgress.sourceDeferred.Store(h.Progress["source_deferred"])
	return nil
}

func (a *sourceAudit) checkpointResult(id string, result Result) error {
	result.Proxy = nil // The original candidate remains in the queue.
	body, err := json.Marshal(result)
	if err != nil {
		return err
	}
	_,err=storageWrite(a.store.batch,a.store.db,context.Background(),func(tx *sql.Tx)(bool,error){
		_,e:=tx.Exec("INSERT OR REPLACE INTO round_results(scope,run,id,result) VALUES(?,?,?,?)",a.store.scope,a.store.run,id,body)
		return e==nil,e
	})
	return err
}

// Failed probes are already terminal. A successful probe with an unfinished
// quality check is retried so a crash cannot publish a partial result.
func (a *sourceAudit) restoreResults(s *candidateSpool, stats *RoundStats) (map[int]*Result, error) {
	done := make(map[int]*Result)
	rows, err := a.store.db.Query(`SELECT o.id,o.alive,o.reason,o.latency_ms,o.quality,r.result
		FROM observations o LEFT JOIN round_results r
		ON r.scope=o.scope AND r.run=o.run AND r.id=o.id
		WHERE o.scope=? AND o.run=? AND (o.alive=0 OR r.result IS NOT NULL)`, a.store.scope, a.store.run)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, reason string
		var alive bool
		var latency int64
		var quality, body []byte
		if err = rows.Scan(&id, &alive, &reason, &latency, &quality, &body); err != nil {
			return nil, err
		}
		n := a.nodes[id]
		if n == nil || n.queueIndex == 0 {
			return nil, errors.New("checkpoint result has no candidate")
		}
		i := n.queueIndex - 1
		n.checked, n.alive, n.reason, n.latency = true, alive, reason, latency
		stats.countProbe(n.protocol, reason)
		done[i] = nil
		if alive {
			var result Result
			if err = json.Unmarshal(body, &result); err != nil {
				return nil, err
			}
			if result.Proxy, err = s.read(i); err != nil {
				return nil, err
			}
			if a.quality != nil {
				o, err := restoreQualityOutcome(quality)
				if err != nil {
					return nil, err
				}
				a.qualityResults[id] = o
			}
			done[i] = &result
		}
	}
	return done, rows.Err()
}

func (pc *ProxyChecker) restoreProgress() {
	Progress.Store(uint32(len(pc.resumed)))
	for index, r := range pc.resumed {
		if r == nil {
			continue
		}
		Available.Add(1)
		MediaDone.Add(1)
		FilterPassed.Add(1)
		a := pc.stats.audit
		if a.quality == nil {
			if r.SpeedMeasured {
				SpeedDone.Add(1)
				if r.Speed >= config.GlobalConfig.MinSpeed {
					SpeedOk.Add(1)
				}
			}
			continue
		}
		labProgress.geoDone.Add(1)
		if r.Country != "" && r.Country != "XX" && r.Country != "ZZ" {
			labProgress.geoPass.Add(1)
		}
		o := a.qualityResults[pc.recordIDs[index].ID]
		if o.stage == "quality_deferred" {
			labProgress.qualityDeferred.Add(1)
			continue
		}
		labProgress.qualityReady.Add(1)
		labProgress.contentDone.Add(1)
		if o.stage == "content_failed" {
			continue
		}
		labProgress.contentPass.Add(1)
		labProgress.stableDone.Add(1)
		if o.stage == "stability_failed" {
			continue
		}
		labProgress.stablePass.Add(1)
		labProgress.smallDone.Add(1)
		SpeedDone.Add(1)
		if o.stage == "speed_small_failed" || o.stage == "slow_small" {
			continue
		}
		labProgress.smallPass.Add(1)
		labProgress.largeDone.Add(1)
		if r.QualityPassed {
			labProgress.largePass.Add(1)
			SpeedOk.Add(1)
		}
	}
}
