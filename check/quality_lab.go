package check

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/BlackF1re/proxy-lab/config"
	proxyutils "github.com/BlackF1re/proxy-lab/proxy"
	"gopkg.in/yaml.v3"
)

type qualityTarget struct {
	URL      string `json:"url"`
	Marker   string `json:"marker"`
	SHA256   string `json:"sha256"`
	MinBytes int64  `json:"min_bytes"`
}
type qualitySettings struct {
	Targets            []qualityTarget `json:"targets"`
	MinContentPasses   int             `json:"min_content_passes,omitempty"`
	SmallURL           string          `json:"small_url"`
	LargeURL           string          `json:"large_url"`
	SecondaryURL       string          `json:"secondary_url"`
	MinMbps            float64         `json:"min_mbps"`
	MaxLatencyMS int64 `json:"max_latency_ms"`
	SmallMiB int `json:"small_mib"`
	LargeMiB int `json:"large_mib"`
	DirectBaseline bool `json:"direct_baseline"`
	ConfirmMiB int `json:"confirm_mib"`
	TimeoutSeconds     int             `json:"timeout_seconds"`
	SmallMinMbps       float64         `json:"small_min_mbps"`
	RepeatCount        int             `json:"repeat_count"`
	NameTemplate       string          `json:"name_template"`
	PreferredCountries []string        `json:"preferred_countries"`
	Profiles           []labProfile    `json:"profiles"`
	QualityWindow int `json:"quality_window,omitempty"`
	QualityMinPasses int `json:"quality_min_passes,omitempty"`
}
type qualityOutcome struct {
	speedFallback string
	stage                        string
	content, repeats             int
	small, large                 float64
	ttfbMS                       int64
	bodyMbps                     float64
	totalMbps, secondaryTotal float64
	transferMS int64
	transferBytes int64
	confirmMbps,confirmTotalMbps float64
	confirmMS,confirmBytes int64
	geoProvider string
	targets                      []qualityTargetResult
	failure                      string
	secondary, primary           float64
	verifiedIP, asn, egressState string
	country, egressIP            string
}

func validQualityURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Fragment == ""
}
func loadQualitySettings(path string) (*qualitySettings, error) {
	if path == "" {
		return nil, nil
	}
	data, err := readQualityFile(path, 1<<20)
	if err != nil {
		return nil, err
	}
	var q qualitySettings
	if err = json.Unmarshal(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf}), &q); err != nil {
		return nil, err
	}
	return validateQuality(&q)
}
func (q *qualitySettings) UnmarshalJSON(b []byte)error{
	type alias qualitySettings
	var a alias
	if e:=json.Unmarshal(b,&a);e!=nil{return e}
	var v map[string]json.RawMessage
	if e:=json.Unmarshal(b,&v);e!=nil{return e}
	if _,ok:=v["confirm_mib"];!ok{a.ConfirmMiB=max(16,a.LargeMiB)}
	*q=qualitySettings(a);return nil
}
func validateQuality(q *qualitySettings) (*qualitySettings, error) {
	if q.SmallMiB == 0 { q.SmallMiB = 1 }
	if q.LargeMiB == 0 { q.LargeMiB = 5 }
	if q.ConfirmMiB<0||q.ConfirmMiB>32||(q.ConfirmMiB!=0&&q.ConfirmMiB<q.LargeMiB){return nil,fmt.Errorf("invalid confirmation size")}
	if q.SmallMiB < 1 || q.SmallMiB > 8 || q.LargeMiB < q.SmallMiB || q.LargeMiB > 32 || q.MaxLatencyMS < 0 || q.MaxLatencyMS > 120000 {
		return nil, fmt.Errorf("invalid transfer size or response time limit")
	}
	// For the bundled endpoint the requested size follows the size setting.
	q.SmallURL = sizedQualityURL(q.SmallURL, q.SmallMiB)
	q.LargeURL = sizedQualityURL(q.LargeURL, q.LargeMiB)
	q.SecondaryURL = sizedQualityURL(q.SecondaryURL, q.LargeMiB)
	if q.QualityWindow==0{q.QualityWindow=1};if q.QualityMinPasses==0{q.QualityMinPasses=1}
	if q.QualityWindow<1||q.QualityWindow>10||q.QualityMinPasses<1||q.QualityMinPasses>q.QualityWindow{return nil,fmt.Errorf("invalid rolling quality rule")}
	if q.RepeatCount == 0 {
		q.RepeatCount = 2
	}
	if q.NameTemplate == "" || q.NameTemplate == legacyLabNameTemplate {
		q.NameTemplate = defaultLabNameTemplate
	}
	if q.PreferredCountries == nil {
		q.PreferredCountries = []string{"EE", "FI", "LV", "LT", "SE", "NL", "CZ", "BE"}
	}
	if q.RepeatCount < 1 || q.RepeatCount > 5 || q.SmallMinMbps < 0 || q.SmallMinMbps > q.MinMbps || len(q.NameTemplate) > 160 || !validNameTemplate(q.NameTemplate) || !validCountries(q.PreferredCountries) || !validProfiles(q.Profiles) {
		return nil, fmt.Errorf("invalid naming, profile or repeat settings")
	}
	if len(q.Targets) < 1 || len(q.Targets) > 5 || q.TimeoutSeconds < 3 || q.TimeoutSeconds > 120 || q.MinMbps <= 0 || q.MinMbps > 1000 || !validQualityURL(q.SmallURL) || !validQualityURL(q.LargeURL) || q.SmallURL == q.LargeURL {
		return nil, fmt.Errorf("invalid quality settings")
	}
	if q.MinContentPasses < 0 || q.MinContentPasses > len(q.Targets) {
		return nil, fmt.Errorf("required content passes must be between 0 and the number of targets")
	}
	if q.SecondaryURL != "" {
		if !validQualityURL(q.SecondaryURL) {
			return nil, fmt.Errorf("invalid secondary speed URL")
		}
		u, _ := url.Parse(q.LargeURL)
		v, _ := url.Parse(q.SecondaryURL)
		if strings.EqualFold(u.Hostname(), v.Hostname()) {
			return nil, fmt.Errorf("secondary speed host must differ")
		}
	}
	hosts := map[string]bool{}
	for _, t := range q.Targets {
		if !validQualityURL(t.URL) || (t.Marker == "" && t.SHA256 == "") || t.MinBytes < 1 || t.MinBytes > 2<<20 {
			return nil, fmt.Errorf("invalid quality target")
		}
		if t.SHA256 != "" {
			if _, e := hex.DecodeString(t.SHA256); e != nil || len(t.SHA256) != 64 {
				return nil, fmt.Errorf("invalid SHA256")
			}
		}
		u, _ := url.Parse(t.URL)
		host := strings.ToLower(u.Hostname())
		if hosts[host] {
			return nil, fmt.Errorf("duplicate quality host")
		}
		hosts[host] = true
	}
	return q, nil
}
func sizedQualityURL(raw string, mib int) string {
	u, err := url.Parse(raw)
	if err != nil || !isCloudflareSpeedURL(u) {
		return raw
	}
	return cloudflareDownloadURL(*u, int64(mib)<<20)
}

func cloudflareDownloadURL(u url.URL, size int64) string {
	query := u.Query()
	query.Set("bytes", strconv.FormatInt(size, 10))
	u.RawQuery = query.Encode()
	return u.String()
}

func isCloudflareSpeedURL(u *url.URL) bool {
	return u.Scheme == "https" && u.Host == "speed.cloudflare.com" && u.Path == "/__down"
}
func readQualityFile(path string, max int64) ([]byte, error) {
	f, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, max+1))
	if e != nil {
		return nil, e
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("quality input too large")
	}
	return b, nil
}
func loadQualityInput(path string) ([]map[string]any, error) {
	b, e := readQualityFile(path, 32<<20)
	if e != nil {
		return nil, e
	}
	var doc struct {
		Proxies []map[string]any `yaml:"proxies"`
	}
	if e = yaml.Unmarshal(b, &doc); e != nil {
		return nil, e
	}
	if len(doc.Proxies) == 0 {
		return nil, fmt.Errorf("local input has no proxies")
	}
	for _, p := range doc.Proxies {
		p["sub_url"] = "local:quality-input"
	}
	return doc.Proxies, nil
}
func qualityRequest(c *http.Client, target string, timeout time.Duration, contexts ...context.Context) (*http.Response, error) {
	cc := *c
	cc.Timeout = timeout
	cc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	ctx := context.Background()
	if len(contexts)>0 && contexts[0]!=nil {ctx=contexts[0]}
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if e != nil {
		return nil, e
	}
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("User-Agent", "subs-check-quality/1.0")
	req.Close = true
	return cc.Do(req)
}
func quality204(c *http.Client, target string, contexts ...context.Context) error {
	r, e := qualityRequest(c, target, c.Timeout, contexts...)
	if e != nil {
		return e
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusNoContent {
		return fmt.Errorf("unexpected HTTP status: %d", r.StatusCode)
	}
	b, e := io.ReadAll(io.LimitReader(r.Body, 1))
	if e != nil || len(b) != 0 {
		return fmt.Errorf("unexpected 204 body")
	}
	return nil
}

const qualityAvailabilityFallback = "https://www.gstatic.com/generate_204"

func qualityAvailability(ctx context.Context, c *http.Client, primary, preferred string) (string, time.Duration, error) {
	targets := []string{primary}
	if primary == config.DefaultAliveTestURL {
		targets = append(targets, qualityAvailabilityFallback)
		if preferred == qualityAvailabilityFallback {
			targets[0], targets[1] = targets[1], targets[0]
		}
	}
	var failures []error
	for _, target := range targets {
		if ctx != nil && ctx.Err() != nil {
			return "", 0, ctx.Err()
		}
		start := time.Now()
		err := quality204(c, target, ctx)
		if err == nil {
			return target, time.Since(start), nil
		}
		failures = append(failures, err)
	}
	if len(failures) == 1 {
		return "", 0, failures[0]
	}
	return "", 0, errors.Join(failures...)
}

func qualityContent(c *http.Client, t qualityTarget, timeout time.Duration, contexts ...context.Context) error {
	r, e := qualityRequest(c, t.URL, timeout, contexts...)
	if e != nil {
		return e
	}
	defer r.Body.Close()
	if r.StatusCode != 200 || (r.ContentLength >= 0 && (r.ContentLength < t.MinBytes || r.ContentLength > 2<<20)) {
		return fmt.Errorf("unexpected content response")
	}
	return validateQualityBody(r.Body,t,r.ContentLength)
}
// Keep only a small streaming window and the marker overlap; exact size,
// marker and SHA-256 requirements are unchanged.
func validateQualityBody(body io.Reader,t qualityTarget,declared int64)error{
 const maxBody=2<<20
 marker:=[]byte(t.Marker)
 if len(marker)>maxBody{return fmt.Errorf("content marker mismatch")}
 buf:=make([]byte,16*1024+max(0,len(marker)-1))
 reader:=io.LimitReader(body,maxBody+1)
 hash:=sha256.New()
 var total int64
 tail:=0
 found:=len(marker)==0
 for{
  n,err:=reader.Read(buf[tail:])
  if n>0{
   chunk:=buf[tail:tail+n]
   total+=int64(n)
   if t.SHA256!=""{_,_=hash.Write(chunk)}
   if !found{
    found=bytes.Contains(buf[:tail+n],marker)
    if !found{
     keep:=min(len(marker)-1,tail+n)
     copy(buf[:keep],buf[tail+n-keep:tail+n])
     tail=keep
    }else{tail=0}
   }
  }
  if err==io.EOF{break}
  if err!=nil||n==0{return fmt.Errorf("incomplete content")}
 }
 if total<t.MinBytes||total>maxBody||(declared>=0&&total!=declared){return fmt.Errorf("incomplete content")}
 if !found{return fmt.Errorf("content marker mismatch")}
 if t.SHA256!=""&&!strings.EqualFold(hex.EncodeToString(hash.Sum(nil)),t.SHA256){return fmt.Errorf("content hash mismatch")}
 return nil
}
func qualityWithClient(r *Result, f func(*http.Client) error) error {
	c := createClientWithTimeout(r.Proxy,true,r.qualityProbeTimeout)
	if c == nil {
		return fmt.Errorf("invalid configuration")
	}
	defer c.Close()
	return f(c.Client)
}
func (a *sourceAudit) recordQuality(id string, o qualityOutcome) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.qualityResults[id] = o
	if a.store != nil && (a.ctx == nil || a.ctx.Err() == nil) {
		if e := a.store.quality(id, o); e != nil && a.storeErr == nil {
			a.storeErr = e
		}
	}
}

func (q *qualitySettings) requiredContentPasses() int {
	if q.MinContentPasses == 0 {
		return len(q.Targets)
	}
	return q.MinContentPasses
}

func checkQualityTargets(ctx context.Context, q *qualitySettings, o *qualityOutcome, probe func(qualityTarget) error) bool {
	required := q.requiredContentPasses()
	for i, target := range q.Targets {
		if ctx != nil && ctx.Err() != nil {
			return false
		}
		start := time.Now()
		err := probe(target)
		result := qualityTargetResult{URL: target.URL, OK: err == nil, MS: time.Since(start).Milliseconds()}
		if err == nil {
			o.content++
		} else {
			result.Reason = qualityError(err)
		}
		o.targets = append(o.targets, result)
		if o.content+len(q.Targets)-i-1 < required {
			o.failure = result.Reason
			return false
		}
	}
	return o.content >= required
}

// Content and stability execute in the larger media pool, not in the
// bandwidth-limited speed pool. Each attempt creates a fresh adapter.
func (a *sourceAudit) prepareQuality(r *Result) bool {
	q := a.quality
	o := qualityOutcome{stage: "content_failed", country: r.Country, egressIP: r.IP, asn:r.EgressASN, verifiedIP:r.EgressOtherIP, egressState:r.EgressState, geoProvider:r.EgressProvider}
	id := proxyutils.ConfigID(r.Proxy)
	defer func() { a.recordQuality(id, o) }()
	if a.store!=nil && a.control!=nil && !a.control.ForceFull {
		due,e:=a.store.qualityDue(id,time.Now(),a.control.QualityRetryMinutes,a.control.QualityRetryMaxMinutes)
		if e!=nil {a.rememberStoreError(e)} else if !due {
			o.stage="quality_deferred"
			labProgress.qualityDeferred.Add(1)
			return false
		}
	}
	labProgress.qualityReady.Add(1)
	timeout := time.Duration(q.TimeoutSeconds) * time.Second
	contentPassed := checkQualityTargets(a.ctx, q, &o, func(t qualityTarget) error {
		return qualityWithClient(r, func(c *http.Client) error { return qualityContent(c, t, timeout, a.ctx) })
	})
	labProgress.contentDone.Add(1)
	if !contentPassed {
		return false
	}
	labProgress.contentPass.Add(1)
	o.stage = "stability_failed"
	preferred := r.qualityProbeURL
	for i := 0; i < q.RepeatCount; i++ {
		err := qualityWithClient(r, func(c *http.Client) error {
			if a.catalogWeb {
                if _,ok:=verifyWebMode(a.ctx,c,catalogPages(),true,min(timeout,6*time.Second),true);ok{return nil}
                if a.ctx.Err()!=nil{return a.ctx.Err()}
                return fmt.Errorf("HTTPS page verification failed")
            }
            target, _, err := qualityAvailability(a.ctx, c, config.GlobalConfig.AliveTestUrl, preferred)
			if err == nil {
				preferred = target
			}
			return err
		})
		if err != nil {
			o.failure = qualityError(err)
			labProgress.stableDone.Add(1)
			return false
		}
		o.repeats++
	}
	labProgress.stableDone.Add(1)
	labProgress.stablePass.Add(1)
	o.stage = "ready_speed"
	return true
}
func (a *sourceAudit) checkQuality(r *Result) {
	q := a.quality
	id := proxyutils.ConfigID(r.Proxy)
	a.mu.Lock()
	o, ok := a.qualityResults[id]
	a.mu.Unlock()
	if !ok || o.stage != "ready_speed" {
		return
	}
	defer func() { a.recordQuality(id, o) }()
	timeout := time.Duration(q.TimeoutSeconds) * time.Second
	// Only the speed stages of this one candidate share a tunnel. Other
 // probes and the independent content checks still use fresh connections.
 withSpeed:=func(f func(*http.Client)error)error{return qualityWithClient(r,f)}
 o.stage = "speed_small_failed"
 if a.catalogWeb {
  pc:=createClientWithTimeout(r.Proxy,true,timeout)
  if pc==nil{o.failure="invalid_configuration";return}
  defer pc.Close()
  speed,closeIdle:=speedSession(pc.Client)
  defer closeIdle()
  withSpeed=func(f func(*http.Client)error)error{return f(speed)}
 }
 e := withSpeed( func(c *http.Client) error { m, e := a.measureSpeed(c, q.SmallURL, int64(q.SmallMiB)<<20, timeout, &o); o.small = m.BodyMbps; return e })
	labProgress.smallDone.Add(1)
	if e != nil {
		o.failure = qualityError(e)
		return
	}
	if o.small < q.SmallMinMbps {
		o.stage = "slow_small"
		return
	}
	labProgress.smallPass.Add(1)
	o.stage = "speed_large_failed"
	initial, confirmation, e := q.primarySpeed(func(target string, size int64) (speedDetails, error) {
		var result speedDetails
		err := withSpeed(func(c *http.Client) error {
			var err error
			result, err = a.measureSpeed(c, target, size, timeout, &o)
			return err
		})
		return result, err
	})
	o.large, o.bodyMbps, o.totalMbps = initial.BodyMbps, initial.BodyMbps, initial.TotalMbps
	o.ttfbMS, o.transferMS, o.transferBytes = initial.HeaderMS, initial.BodyMS, initial.Bytes
	defer labProgress.largeDone.Add(1)
	if confirmation != nil {
		o.stage = "confirmation_failed"
		o.large, o.confirmMbps, o.confirmTotalMbps = confirmation.BodyMbps, confirmation.BodyMbps, confirmation.TotalMbps
		o.confirmMS, o.confirmBytes = confirmation.BodyMS, confirmation.Bytes
	}
	if e != nil {
		o.failure = qualityError(e)
		return
	}
	r.SpeedMeasured = true
	r.Speed = int(math.Round(o.large * 1e6 / 8 / 1024))
	o.primary = o.large
	if o.large < q.MinMbps {
		o.stage = "slow"
		if o.confirmBytes > 0 {
			o.stage = "slow_confirmation"
		}
		return
	}
	if q.SecondaryURL != "" {
		o.stage = "secondary_speed_failed"
		e := qualityWithClient(r, func(c *http.Client) error {
			m, e := qualitySpeedDetailed(c, q.SecondaryURL, int64(q.LargeMiB)<<20, timeout, a.ctx)
			o.secondary = m.BodyMbps
			o.secondaryTotal = m.TotalMbps
			return e
		})
		if e != nil {
			o.failure = qualityError(e)
			return
		}
		o.large = min(o.primary, o.secondary)
		r.Speed = int(math.Round(o.large * 1e6 / 8 / 1024))
		if o.secondary < q.MinMbps {
			o.stage = "slow_secondary"
			return
		}
	}
	if q.MaxLatencyMS > 0 && r.Latency.Milliseconds() > q.MaxLatencyMS {
		o.stage = "latency_failed"
		return
	}
	o.stage = "passed"
	r.QualityPassed = true
	labProgress.largePass.Add(1)

}

func (q *qualitySettings) primarySpeed(measure func(string, int64) (speedDetails, error)) (speedDetails, *speedDetails, error) {
	initial, err := measure(q.LargeURL, int64(q.LargeMiB)<<20)
	if err != nil || q.ConfirmMiB <= q.LargeMiB {
		return initial, nil, err
	}
	if initial.BodyMS >= 2000 {
		if q.MinMbps <= 0 || math.Abs(initial.BodyMbps-q.MinMbps) > q.MinMbps*0.1 {
			return initial, nil, nil
		}
		confirmation, err := measure(q.LargeURL, int64(q.LargeMiB)<<20)
		return initial, &confirmation, err
	}
	target := sizedQualityURL(q.LargeURL, q.ConfirmMiB)
	if target == q.LargeURL {
		return initial, nil, nil
	}
	confirmation, err := measure(target, int64(q.ConfirmMiB)<<20)
	return initial, &confirmation, err
}

func publicEgress(raw string) bool {
	ip, e := netip.ParseAddr(raw)
	return e == nil && ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast()
}
func (a *sourceAudit) writeQuality(results []Result, roundOK bool) error {
	ids := make([]string, 0, len(a.qualityResults))
	for id := range a.qualityResults {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	byID := map[string]*Result{}
	for i := range results {
		r:=&results[i]
		byID[proxyutils.ConfigID(r.Proxy)] = r
	}
	alive := 0
	for _, n := range a.nodes {
		if n.alive {
			alive++
		}
	}
	complete := roundOK && len(ids) == alive
	stages := map[string]int{}
	sourceCounts := map[string]int{}
	sourceUnique := map[string]int{}
	sourceAlive := map[string]int{}
	sourceChecked := map[string]int{}
	for _, n := range a.nodes {
		for sid := range n.sources {
			sourceUnique[sid]++
			if n.checked {
				sourceChecked[sid]++
			}
			if n.alive {
				sourceAlive[sid]++
			}
		}
	}
	exclusive := map[string]int{}
	good := make([]map[string]any, 0)
	preferred := make([]int, 0)
	type rankedNode struct {
		index int
		speed float64
		passes, samples int
		latency time.Duration
	}
	profileNodes := map[string][]rankedNode{}
	for _, p := range a.quality.Profiles {
		profileNodes[p.Name] = make([]rankedNode, 0)
	}
	nameCounts := map[string]int{}
	usedNames := map[string]bool{}
	histogram := make([]int, 6)
	requestHistogram := make([]int, 6)
	requestThroughputs := make([]float64, 0, len(ids))
	aliveCountries := map[string]int{}
	aliveEgress := map[string]bool{}
	for _, r := range results { country := strings.ToUpper(r.Country); if country == "" {country="unknown"}; aliveCountries[country]++; if publicEgress(r.IP) {aliveEgress[r.IP]=true} }
	throughputs := make([]float64, 0, len(ids))
	countries := map[string]int{}
	egress := map[string]int{}
	verifiedEgress := map[string]int{}
	asns := map[string]int{}
	egressStates := map[string]int{}
	entrances := map[string]int{}
	targetStats := map[string]*[2]int{}
	qualityReasons := map[string]int{}
	topSources := make([]map[string]any, 0)
	f := func(x float64) string {
		if x <= 0 {
			return ""
		}
		return strconv.FormatFloat(x, 'f', 3, 64)
	}
	if err := writeOptionalAuditCSV(a.diagnosticsEnabled(),filepath.Join(a.dir, "quality.csv"), []string{"config_id", "stage", "content_passed", "repeat_204_passed", "small_mbps", "large_mbps", "quality_passed", "country", "egress_ip", "response_header_ms", "body_mbps", "failure_detail", "target_results", "primary_mbps", "secondary_mbps", "independent_egress", "asn", "egress_verification", "rolling_samples", "rolling_passes", "median_mbps", "export_eligible", "total_mbps", "secondary_total_mbps", "body_duration_ms", "body_bytes", "confirmation_mbps", "geo_provider", "confirmation_total_mbps","confirmation_body_ms","confirmation_bytes"}, func(write func([]string) error) error {
		for _, id := range ids {
			o := a.qualityResults[id]
			r, ok := byID[id]
			if !ok {r=&Result{Country:o.country,IP:o.egressIP}}
			stages[o.stage]++
			n := a.nodes[id]
			for _, t := range o.targets {
				v := targetStats[t.URL]
				if v == nil {
					v = &[2]int{}
					targetStats[t.URL] = v
				}
				v[0]++
				if t.OK {
					v[1]++
				}
			}
			if o.failure != "" {
				qualityReasons[o.failure]++
			}
			if n == nil || !n.alive || !ok || o.stage == "ready_speed" {
				complete = false
			}
			if o.large > 0 && !math.IsNaN(o.large) && !math.IsInf(o.large, 0) {
				throughputs = append(throughputs, o.large)
				histogram[speedBand(o.large)]++
			}
			if o.totalMbps > 0 && !math.IsNaN(o.totalMbps) && !math.IsInf(o.totalMbps, 0) { requestThroughputs=append(requestThroughputs,o.totalMbps); requestHistogram[speedBand(o.totalMbps)]++ }
			score:=rollingScore{}
			eligible:=false
			// Current availability, content and completed throughput remain mandatory.
			// History is an additional gate, never a substitute for a current pass.
			if ok && n!=nil && n.alive && (o.stage=="passed"||o.stage=="slow"||o.stage=="slow_secondary"){
				if a.quality.QualityWindow<=1{score=rollingScore{Samples:1,Median:o.large};if o.stage=="passed"{score.Passes=1}}else if a.store!=nil{
					var e error;score,e=a.store.rolling(id,a.quality.QualityWindow);if e!=nil{return e}
				}
				eligible=o.stage=="passed" && score.Samples>=a.quality.QualityWindow && score.Passes>=a.quality.QualityMinPasses
			}
			if eligible {
				r.ExportEligible=true
				p := make(map[string]any, len(r.Proxy))
				for k, v := range r.Proxy {
					if k != "sub_url" && k != "sub_tag" {
						p[k] = v
					}
				}
				p["name"] = renderLabName(a.quality.NameTemplate, *r, id, o.large, nameCounts, usedNames)
				r.LabName=p["name"].(string)
				if containsString(a.quality.PreferredCountries, strings.ToUpper(r.Country)) && publicEgress(r.IP) {
					preferred = append(preferred, len(good))
				}
				good = append(good, p)
				country := strings.ToUpper(r.Country)
				if country == "" {
					country = "unknown"
				}
				countries[country]++
				if publicEgress(r.IP) {
					egress[r.IP]++
				}
				entrances[n.server]++
				if o.egressState == "match" {
					verifiedEgress[o.verifiedIP]++
				}
				if o.asn != "" {
					asns[o.asn]++
				}
				egressStates[o.egressState]++
				for _, profile := range a.quality.Profiles {
					if profile.matches(*r, score.Median) {
						profileNodes[profile.Name] = append(profileNodes[profile.Name], rankedNode{
							index: len(good)-1, speed: score.Median, passes: score.Passes, samples: score.Samples, latency: r.Latency,
						})
					}
				}
				for s := range n.sources {
					sourceCounts[s]++
					if len(n.sources) == 1 {
						exclusive[s]++
					}
				}
			}
			if !a.diagnosticsEnabled(){continue}
			details, _ := json.Marshal(o.targets)
			if err := write([]string{id, o.stage, strconv.Itoa(o.content), strconv.Itoa(o.repeats), f(o.small), f(o.large), strconv.FormatBool(o.stage == "passed"), r.Country, r.IP, strconv.FormatInt(o.ttfbMS, 10), f(o.bodyMbps), o.failure, string(details), f(o.primary), f(o.secondary), o.verifiedIP, o.asn, o.egressState,strconv.Itoa(score.Samples),strconv.Itoa(score.Passes),f(score.Median),strconv.FormatBool(eligible), f(o.totalMbps), f(o.secondaryTotal), strconv.FormatInt(o.transferMS,10),strconv.FormatInt(o.transferBytes,10),f(o.confirmMbps),o.geoProvider,f(o.confirmTotalMbps),strconv.FormatInt(o.confirmMS,10),strconv.FormatInt(o.confirmBytes,10)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	sids := make([]string, 0, len(a.sources))
	for s := range a.sources {
		sids = append(sids, s)
	}
	sort.Strings(sids)
	if err := writeAuditCSV(filepath.Join(a.dir, "quality-sources.csv"), []string{"source_id", "quality_passed", "exclusive_quality", "unique", "checked", "alive"}, func(write func([]string) error) error {
		for _, s := range sids {
			if err := write([]string{s, strconv.Itoa(sourceCounts[s]), strconv.Itoa(exclusive[s]), strconv.Itoa(sourceUnique[s]), strconv.Itoa(sourceChecked[s]), strconv.Itoa(sourceAlive[s])}); err != nil {
				return err
			}
			if sourceCounts[s] > 0 {
				topSources = append(topSources, map[string]any{"source": a.sources[s].url, "passed": sourceCounts[s], "exclusive": exclusive[s], "unique": sourceUnique[s], "checked": sourceChecked[s], "alive": sourceAlive[s]})
			}
		}
		return nil
	}); err != nil {
		return err
	}
	sort.Slice(topSources, func(i, j int) bool { return topSources[i]["passed"].(int) > topSources[j]["passed"].(int) })
	if len(topSources) > 20 {
		topSources = topSources[:20]
	}
	profileCounts := map[string]int{"global": len(good), "preferred": len(preferred)}
	if complete {
		data, e := yaml.Marshal(map[string]any{"proxies": good})
		if e != nil {
			return e
		}
		if e = os.WriteFile(filepath.Join(a.dir, "quality.yaml"), data, 0600); e != nil {
			return e
		}
		checkedAt := time.Now().UTC()
		manifest, e := yaml.Marshal(map[string]any{"version": 1, "checked-at": checkedAt, "proxies": good, "preferred": preferred})
		if e != nil {
			return e
		}
		if e = os.WriteFile(filepath.Join(a.dir, "quality-publication.yaml"), manifest, 0600); e != nil {
			return e
		}
		dir := filepath.Join(a.dir, "profiles")
		if e = os.MkdirAll(dir, 0700); e != nil {
			return e
		}
		global := make([]int, len(good))
		for i := range global {
			global[i] = i
		}
		indexes := map[string][]int{"global": global, "preferred": preferred}
		for _, profile := range a.quality.Profiles {
			name := profile.Name
			ranks := profileNodes[name]
			if profile.Top > 0 {
				sort.SliceStable(ranks, func(i, j int) bool {
					x, y := ranks[i], ranks[j]
					if x.speed != y.speed {
						return x.speed > y.speed
					}
					left, right := x.passes*y.samples, y.passes*x.samples
					if left != right {
						return left > right
					}
					return x.latency < y.latency
				})
				ranks = ranks[:min(len(ranks), profile.Top)]
			}
			selected := make([]int, len(ranks))
			nodes := make([]map[string]any, len(ranks))
			for i, rank := range ranks {
				selected[i], nodes[i] = rank.index, good[rank.index]
			}
			indexes[name] = selected
			profileCounts[name] = len(nodes)
			b, e := yaml.Marshal(map[string]any{"proxies": nodes})
			if e != nil {
				return e
			}
			if e = os.WriteFile(filepath.Join(dir, name+".yaml"), b, 0600); e != nil {
				return e
			}
		}
		managed, e := json.Marshal(map[string]any{"version": 2, "checked_at": checkedAt.Unix(), "proxies": good, "profiles": indexes})
		if e != nil {
			return e
		}
		if e = os.WriteFile(filepath.Join(a.dir, "quality-managed.json"), managed, 0600); e != nil {
			return e
		}
	}
	b, e := json.MarshalIndent(map[string]any{"complete": complete, "alive": alive, "quality_tested": len(ids)-stages["quality_deferred"], "quality_deferred":stages["quality_deferred"], "quality_passed": stages["passed"], "exported":len(good),"quality_window":a.quality.QualityWindow,"quality_min_passes":a.quality.QualityMinPasses, "min_mbps": a.quality.MinMbps, "stages": stages, "speed_metric":"body","secondary_enabled":a.quality.SecondaryURL!="", "small_mib":a.quality.SmallMiB, "large_mib":a.quality.LargeMiB, "speed_histogram": histogram, "speed_statistics": summarizeThroughput(throughputs), "request_speed_histogram":requestHistogram, "request_speed_statistics":summarizeThroughput(requestThroughputs), "alive_countries":aliveCountries, "alive_egress_count":len(aliveEgress), "direct_baseline":a.baseline, "confirmation_mib":a.quality.ConfirmMiB, "top_sources": topSources, "profiles": profileCounts, "progress": LabProgress(), "countries": countries, "egress_count": len(egress), "entrance_count": len(entrances), "egress_groups": egress, "target_stats": targetStats, "min_content_passes": a.quality.requiredContentPasses(), "failure_details": qualityReasons, "verified_egress_count": len(verifiedEgress), "asn_groups": asns, "egress_verification": egressStates}, "", "  ")
	if e != nil {
		return e
	}
	if e=os.WriteFile(filepath.Join(a.dir,"quality-status.json"),b,0600);e!=nil{return e}
	a.qualityComplete=complete
	return nil
}

// summarizeThroughput uses linear interpolation on the same measurements as the histogram.
func summarizeThroughput(values []float64) map[string]any {
	if len(values) == 0 {
		return map[string]any{"count": 0}
	}
	sort.Float64s(values)
	quantile := func(p float64) float64 {
		pos := p * float64(len(values)-1)
		i := int(pos)
		if i+1 >= len(values) { return values[i] }
		return values[i] + (pos-float64(i))*(values[i+1]-values[i])
	}
	return map[string]any{"count":len(values),"min":values[0],"median":quantile(.5),"p90":quantile(.9),"p95":quantile(.95),"max":values[len(values)-1]}
}

func speedBand(mbps float64) int {
	i:=0
	for _, v:=range []float64{5,10,20,50,100} {if mbps>=v {i++}}
	return i
}
