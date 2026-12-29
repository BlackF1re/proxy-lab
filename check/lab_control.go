package check

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/BlackF1re/proxy-lab/config"
	proxyutils "github.com/BlackF1re/proxy-lab/proxy"
	"github.com/biter777/countries"
)

type LabControl struct {
	Diagnostics bool `json:"diagnostics"`
	LocalShare bool `json:"local_share"`
	LocalSharePort int `json:"local_share_port"`
	LocalShareToken string `json:"local_share_token,omitempty"`
	Protocols           *[]string        `json:"protocols,omitempty"`
	Sources             *[]string        `json:"sources"`
	InputMode           string           `json:"input_mode"`
	QualityMiBPerHour *int64 `json:"quality_mib_per_hour,omitempty"`
	CPUPercent          int              `json:"cpu_percent"`
	AliveWorkers        int              `json:"alive_workers"`
	FetchWorkers        int              `json:"fetch_workers"`
	ContentWorkers      int              `json:"content_workers"`
	SpeedWorkers        int              `json:"speed_workers"`
	Quality             *qualitySettings `json:"quality"`
	PublishURL          string           `json:"publish_url"`
	PublishUser         string           `json:"publish_user"`
	NetworkID           string           `json:"network_id"`
	Continuous          bool             `json:"continuous"`
	IntervalMinutes     int              `json:"interval_minutes"`
	FailureRetryMinutes int              `json:"failure_retry_minutes"`
	FailureMaxMinutes   int              `json:"failure_max_minutes"`
	ForceFull           bool             `json:"force_full"`
	AllowHTTPSource bool `json:"allow_http_sources"`
	SourceRefreshMinutes int `json:"source_refresh_minutes"`
	SourceRetryMinutes int `json:"source_retry_minutes"`
	SourceRetryMaxMinutes int `json:"source_retry_max_minutes"`
	QualityRetryMinutes int `json:"quality_retry_minutes"`
	QualityRetryMaxMinutes int `json:"quality_retry_max_minutes"`
}
type labProfile struct {
	Name         string   `json:"name"`
	Countries    []string `json:"countries"`
	Protocols    []string `json:"protocols"`
	MinMbps      float64  `json:"min_mbps"`
	MaxLatencyMS int64    `json:"max_latency_ms"`
	Top          int      `json:"top,omitempty"`
}

func containsString(values []string, v string) bool {
	for _, x := range values {
		if x == v {
			return true
		}
	}
	return false
}
func validCountries(v []string) bool {
	for _, s := range v {
		if len(s) != 2 || s[0] < 'A' || s[0] > 'Z' || s[1] < 'A' || s[1] > 'Z' {
			return false
		}
	}
	return true
}

var profileName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)

func validProfiles(ps []labProfile) bool {
	if len(ps) > 32 {
		return false
	}
	seen := map[string]bool{"global": true, "preferred": true}
	for _, p := range ps {
		if !profileName.MatchString(p.Name) || seen[p.Name] || !validCountries(p.Countries) || p.MinMbps < 0 || p.MinMbps > 1000 || p.MaxLatencyMS < 0 || p.MaxLatencyMS > 120000 || p.Top < 0 || p.Top > 100000 {
			return false
		}
		seen[p.Name] = true
	}
	return true
}
func (p labProfile) matches(r Result, speed float64) bool {
	return (len(p.Countries) == 0 || containsString(p.Countries, strings.ToUpper(r.Country))) &&
		(len(p.Protocols) == 0 || containsString(p.Protocols, auditField(r.Proxy["type"]))) && speed >= p.MinMbps &&
		(p.MaxLatencyMS == 0 || r.Latency.Milliseconds() <= p.MaxLatencyMS)
}

const (
	legacyLabNameTemplate = "{flag}{country}_{index}"
	defaultLabNameTemplate = "{flag}{country_name} | {node_id} | {protocol_detail}"
)

var nameToken = regexp.MustCompile(`\{[a-z_]+\}`)

func validNameTemplate(s string) bool {
	for _, m := range nameToken.FindAllString(s, -1) {
		if !containsString([]string{"{flag}", "{country}", "{index}", "{protocol}", "{speed}", "{latency}", "{id}", "{country_name}", "{node_id}", "{protocol_detail}"}, m) {
			return false
		}
	}
	return !strings.ContainsAny(nameToken.ReplaceAllString(s, ""), "{}\r\n\x00")
}
func renderLabName(t string, r Result, id string, speed float64, counts map[string]int, used map[string]bool) string {
	if t == "" || t == legacyLabNameTemplate {
		t = defaultLabNameTemplate
	}
	country := strings.ToUpper(strings.TrimSpace(r.Country))
	flag, countryName := "🌐", "Unknown"
	if code := countries.ByName(country); code != countries.Unknown && code.Alpha2() == country {
		flag, countryName = code.Emoji(), code.String()
		if country == "US" {
			countryName = "USA"
		}
	} else {
		country = "Other"
	}
	counts[country]++
	short := id
	if len(short) > 12 {
		short = short[:12]
	}
	nodeID := short
	if observed := normalizeEgress(egressObservation{IP: r.IP}); observed.IP != "" {
		nodeID = observed.IP
	}
	protocol := auditField(r.Proxy["type"])
	detail := labProtocolDetail(r.Proxy, protocol)
	render := func(identifier string) string {
		return strings.TrimSpace(strings.NewReplacer(
			"{flag}", flag, "{country}", country, "{country_name}", countryName,
			"{index}", strconv.Itoa(counts[country]), "{id}", short, "{node_id}", identifier,
			"{protocol}", protocol, "{protocol_detail}", detail,
			"{speed}", strconv.FormatFloat(speed, 'f', 1, 64),
			"{latency}", strconv.FormatInt(r.Latency.Milliseconds(), 10),
		).Replace(t))
	}
	name := render(nodeID)
	if used[name] && nodeID != short && short != "" && strings.Contains(t, "{node_id}") {
		name = render(nodeID + " #" + short)
	}
	if name == "" {
		name = "node"
	}
	base := name
	for i := 2; used[name]; i++ {
		name = base + "_" + strconv.Itoa(i)
	}
	used[name] = true
	return name
}
func labProtocolDetail(node map[string]any, protocol string) string {
	protocol = strings.ToLower(strings.TrimSpace(protocol))
	if opts, ok := node["reality-opts"].(map[string]any); ok && auditField(opts["public-key"]) != "" {
		return protocol + "+reality"
	}
	if tls, _ := strconv.ParseBool(auditField(node["tls"])); tls {
		if protocol == "http" || protocol == "https" {
			return "https"
		}
		return protocol + "+tls"
	}
	return protocol
}

func validLabSource(raw string) bool {return validSubscriptionSource(raw,false)}
func validSubscriptionSource(raw string,allowHTTP bool) bool {
	u, e := url.Parse(raw)
	if e != nil || (u.Scheme != "https" && !(allowHTTP && u.Scheme=="http")) || u.Hostname() == "" || u.User != nil || len(raw) > 4096 {
		return false
	}
	h := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if h == "localhost" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".local") {
		return false
	}
	if ip, e := netip.ParseAddr(h); e == nil {
		return ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast()
	}
	return strings.Contains(h, ".")
}
func ValidateLabControl(c *LabControl) error {
	if c.LocalSharePort==0{c.LocalSharePort=18300}
	if c.LocalSharePort<1024||c.LocalSharePort>65535{return fmt.Errorf("invalid local subscription port")}
	if c.LocalShareToken!=""&&!regexp.MustCompile("^[0-9a-f]{64}$").MatchString(c.LocalShareToken){return fmt.Errorf("invalid local subscription token")}
	if c.NetworkID == "" {
		c.NetworkID = "home"
	}
	if !regexp.MustCompile("^[a-zA-Z0-9_-]{1,64}$").MatchString(c.NetworkID) {
		return fmt.Errorf("invalid network ID")
	}
	if c.IntervalMinutes == 0 {
		c.IntervalMinutes = 60
	}
	if c.FailureRetryMinutes == 0 {
		c.FailureRetryMinutes = 60
	}
	if c.FailureMaxMinutes == 0 {
		c.FailureMaxMinutes = 1440
	}
	if c.IntervalMinutes < 5 || c.IntervalMinutes > 10080 || c.FailureRetryMinutes < 5 || c.FailureMaxMinutes < c.FailureRetryMinutes || c.FailureMaxMinutes > 10080 {
		return fmt.Errorf("invalid scheduling limits")
	}
	if c.SourceRefreshMinutes == 0 { c.SourceRefreshMinutes = 180 }
	if c.SourceRetryMinutes == 0 { c.SourceRetryMinutes = 15 }
	if c.SourceRetryMaxMinutes == 0 { c.SourceRetryMaxMinutes = 1440 }
	if c.SourceRefreshMinutes < 5 || c.SourceRefreshMinutes > 10080 || c.SourceRetryMinutes < 5 || c.SourceRetryMaxMinutes < c.SourceRetryMinutes || c.SourceRetryMaxMinutes > 10080 {
		return fmt.Errorf("invalid source refresh or retry interval")
	}
	if c.QualityRetryMinutes == 0 {c.QualityRetryMinutes=30}
	if c.QualityRetryMaxMinutes == 0 {c.QualityRetryMaxMinutes=360}
	if c.QualityRetryMinutes<5 || c.QualityRetryMaxMinutes<c.QualityRetryMinutes || c.QualityRetryMaxMinutes>10080 {return fmt.Errorf("invalid quality retry interval")}
	if c.InputMode != "" && c.InputMode != "local" && c.InputMode != "subscriptions" {
		return fmt.Errorf("invalid input mode")
	}
	if c.CPUPercent==0&&!CatalogEngineEnabled(){c.CPUPercent=min(35,CatalogCPUCeiling())}
	if c.CPUPercent!=0&&(c.CPUPercent<5||c.CPUPercent>100){return fmt.Errorf("CPU budget must be 0 (automatic) or between 5 and 100 percent")}
	if !CatalogEngineEnabled()&&c.CPUPercent>CatalogCPUCeiling(){return fmt.Errorf("CPU budget exceeds service ceiling")}
	// An existing manual preference may exceed a newly lowered service
	// ceiling after deployment. Runtime clamps it, not the stored preference.
	if CatalogEngineEnabled(){
		// Resource envelopes are internal, not user-tuned pool sizes.
		c.AliveWorkers,c.FetchWorkers,c.ContentWorkers,c.SpeedWorkers=catalogWorkerCeilings(catalogMemoryEnvelope())
	}
	if c.AliveWorkers == 0 {
		c.AliveWorkers = 32
		if lowMemoryProfile(){c.AliveWorkers=4}
	}
	if c.FetchWorkers == 0 {
		c.FetchWorkers = 6
		if lowMemoryProfile(){c.FetchWorkers=1}
	}
	if c.ContentWorkers == 0 {
		c.ContentWorkers = 16
		if lowMemoryProfile(){c.ContentWorkers=2}
	}
	if c.SpeedWorkers == 0 {
		c.SpeedWorkers = 1
		if lowMemoryProfile(){c.SpeedWorkers=1}
	}
	if c.AliveWorkers < 1 || c.AliveWorkers > 128 || c.FetchWorkers < 1 || c.FetchWorkers > 16 || c.ContentWorkers < 1 || c.ContentWorkers > 32 || c.SpeedWorkers < 1 || c.SpeedWorkers > 8 {
		return fmt.Errorf("invalid worker limits")
	}
	if !CatalogEngineEnabled() && lowMemoryProfile() && (c.AliveWorkers>16||c.FetchWorkers>2||c.ContentWorkers>4||c.SpeedWorkers>1){return fmt.Errorf("low-memory profile: maximum workers 16/2/4/1 (availability/fetch/content/speed)")}
	if c.Protocols!=nil{
		seen:=map[string]bool{}
		out:=make([]string,0,len(*c.Protocols))
		if len(*c.Protocols)>64{return fmt.Errorf("too many protocol selections")}
		for _,raw:=range *c.Protocols{
			v:=proxyutils.CanonicalProtocol(raw)
			if !proxyutils.KnownProtocol(v){return fmt.Errorf("unsupported protocol: %s",raw)}
			if !seen[v]{out=append(out,v);seen[v]=true}
		}
		c.Protocols=&out
	}
	if c.Sources != nil {
		if len(*c.Sources) > 20000 {
			return fmt.Errorf("too many sources")
		}
		seen := map[string]bool{}
		out := make([]string, 0, len(*c.Sources))
		for i, raw := range *c.Sources {
			raw = strings.TrimSpace(raw)
			if !validSubscriptionSource(raw,c.AllowHTTPSource) {
				if strings.HasPrefix(raw,"http://")&&!c.AllowHTTPSource{return fmt.Errorf("HTTP source at row %d requires allow_http_sources",i+1)}
				return fmt.Errorf("invalid public subscription URL at row %d", i+1)
			}
			if !seen[raw] {
				out = append(out, raw)
				seen[raw] = true
			}
		}
		c.Sources = &out
	}
	if c.Quality != nil {
		if c.QualityMiBPerHour!=nil{
            if _,e:=configuredQualityBudget(c.Quality,c.QualityMiBPerHour);e!=nil{return e}
        }
        if _, e := validateQuality(c.Quality); e != nil {
			return e
		}
	}
	if c.PublishURL != "" {
		u, e := url.Parse(c.PublishURL)
		if e != nil || !validLabSource(c.PublishURL) || u.RawQuery != "" || u.Fragment != "" || !strings.HasSuffix(u.Path, "/aggregate/upload/") {
			return fmt.Errorf("publisher must be an HTTPS /aggregate/upload/ URL")
		}
	}
	if c.PublishUser == "" {
		c.PublishUser = "subscheck"
	}
	if strings.ContainsAny(c.PublishUser, ":\r\n") || len(c.PublishUser) > 128 {
		return fmt.Errorf("invalid publisher username")
	}
	return nil
}
func ParseLabControl(data []byte) (*LabControl, error) {
	var c LabControl
	if e := json.Unmarshal(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf}), &c); e != nil {
		return nil, e
	}
	if e := ValidateLabControl(&c); e != nil {
		return nil, e
	}
	return &c, nil
}
func ReadLabControl() (*LabControl, error) {
	path := os.Getenv("SUB_CHECK_CONTROL_FILE")
	if path != "" {
		data, e := readLabControlFile(path)
		if os.IsNotExist(e)&&strings.HasSuffix(path,".gz"){data,e=readLabControlFile(strings.TrimSuffix(path,".gz"))}
		if e == nil {
			return ParseLabControl(data)
		}
		if !os.IsNotExist(e) {
			return nil, e
		}
	}
	q, e := loadQualitySettings(os.Getenv("SUB_CHECK_QUALITY_FILE"))
	if e != nil {
		return nil, e
	}
	c := &LabControl{Quality: q, AliveWorkers: min(config.GlobalConfig.Concurrent, 128), FetchWorkers: min(config.GlobalConfig.SubUrlsConcurrent, 16)}
	// Existing r10 manifest gets the new independent content pool.
	if config.GlobalConfig.SpeedConcurrent > 0 {
		c.SpeedWorkers = min(config.GlobalConfig.SpeedConcurrent, 8)
	}
	if e = ValidateLabControl(c); e != nil {
		return nil, e
	}
	return c, nil
}

type labCounters struct {
	sourceTotal,sourceDone,sourceOK,sourceCached,sourceDeferred,sourceReady,queueReady,forceFull,qualityEnabled,geoDone,geoPass,qualityReady,finished,exported,outcome atomic.Uint64
	qualityDeferred atomic.Uint64
	started, parsed, unique, scheduled                                                           atomic.Uint64
	contentDone, contentPass, stableDone, stablePass, smallDone, smallPass, largeDone, largePass atomic.Uint64
}

var labProgress labCounters

func resetLabProgress() {
	for _, p := range []*atomic.Uint64{&labProgress.sourceTotal,&labProgress.sourceDone,&labProgress.sourceOK,&labProgress.sourceCached,&labProgress.sourceDeferred,&labProgress.sourceReady,&labProgress.queueReady,&labProgress.forceFull,&labProgress.qualityEnabled,&labProgress.geoDone,&labProgress.geoPass,&labProgress.qualityReady,&labProgress.finished,&labProgress.exported,&labProgress.outcome, &labProgress.qualityDeferred, &labProgress.parsed, &labProgress.unique, &labProgress.scheduled, &labProgress.contentDone, &labProgress.contentPass, &labProgress.stableDone, &labProgress.stablePass, &labProgress.smallDone, &labProgress.smallPass, &labProgress.largeDone, &labProgress.largePass} {
		p.Store(0)
	}
	labProgress.started.Store(uint64(time.Now().Unix()))
}
func LabProgress() map[string]uint64 {
	return map[string]uint64{"source_total":labProgress.sourceTotal.Load(),"source_done":labProgress.sourceDone.Load(),"source_ok":labProgress.sourceOK.Load(),"source_cached":labProgress.sourceCached.Load(),"source_deferred":labProgress.sourceDeferred.Load(),"source_ready":labProgress.sourceReady.Load(),"queue_ready":labProgress.queueReady.Load(),"force_full":labProgress.forceFull.Load(),"quality_enabled":labProgress.qualityEnabled.Load(),"geo_done":labProgress.geoDone.Load(),"geo_pass":labProgress.geoPass.Load(),"quality_ready":labProgress.qualityReady.Load(),"finished":labProgress.finished.Load(),"exported":labProgress.exported.Load(),"outcome":labProgress.outcome.Load(), "quality_deferred":labProgress.qualityDeferred.Load(),"started": labProgress.started.Load(), "parsed": labProgress.parsed.Load(), "unique": labProgress.unique.Load(), "scheduled": labProgress.scheduled.Load(), "alive_done": uint64(Progress.Load()), "alive_pass": uint64(Available.Load()), "content_done": labProgress.contentDone.Load(), "content_pass": labProgress.contentPass.Load(), "stable_done": labProgress.stableDone.Load(), "stable_pass": labProgress.stablePass.Load(), "small_done": labProgress.smallDone.Load(), "small_pass": labProgress.smallPass.Load(), "large_done": labProgress.largeDone.Load(), "large_pass": labProgress.largePass.Load()}
}

func lowMemoryProfile()bool{
 if v:=os.Getenv("PROXY_LAB_LOW_MEMORY");v!=""{return v=="1"}
 if CatalogEngineEnabled(){n:=catalogMemoryEnvelope();return n>0&&n<=192<<20}
 return false
}

// FinishLabProgress records the result only after the output saver has returned.
// Outcome 1 = saved, 2 = failed, 3 = stopped or nothing due.
func FinishLabProgress(count int,outcome uint64){labProgress.exported.Store(uint64(max(0,count)));labProgress.outcome.Store(outcome);labProgress.finished.Store(uint64(time.Now().Unix()))}

func LabControlByteLimit()int64{
 if os.Getenv("PROXY_LAB_STORAGE_MANAGED")=="1"{return 2<<20}
 return 8<<20
}
func readLabControlFile(path string)([]byte,error){
 data,e:=readQualityFile(path,LabControlByteLimit());if e!=nil{return nil,e}
 if len(data)<2||data[0]!=0x1f||data[1]!=0x8b{return data,nil}
 reader,e:=gzip.NewReader(bytes.NewReader(data));if e!=nil{return nil,e};defer reader.Close()
 b,e:=io.ReadAll(io.LimitReader(reader,LabControlByteLimit()+1))
 if e!=nil{return nil,e};if int64(len(b))>LabControlByteLimit(){return nil,fmt.Errorf("expanded settings exceed storage limit")}
 return b,nil
}
// Deterministic gzip (zero mtime) avoids writing unchanged preferences.
func EncodeLabControl(c *LabControl,path string)([]byte,error){
 raw,e:=json.Marshal(c);if e!=nil{return nil,e}
 if int64(len(raw))>LabControlByteLimit(){return nil,fmt.Errorf("settings exceed input budget")}
 if !strings.HasSuffix(path,".gz"){return raw,nil}
 var b bytes.Buffer
 z:=gzip.NewWriter(&b)
 if _,e=z.Write(raw);e!=nil{return nil,e};if e=z.Close();e!=nil{return nil,e}
 return b.Bytes(),nil
}
