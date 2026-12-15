package proxies

import ("context";"errors";"net/http";"net/url";"time")

type SourcePhase int

const (
	SourceCacheLookup SourcePhase = iota
	SourceDownload
	SourceDecode
	SourceCacheWrite
)

type labSourceTimingKey struct{}

func WithLabSourceTiming(ctx context.Context, record func(SourcePhase, time.Time)) context.Context {
	return context.WithValue(ctx, labSourceTimingKey{}, record)
}

func recordSourceTiming(ctx context.Context, phase SourcePhase, start time.Time) {
	if record, ok := ctx.Value(labSourceTimingKey{}).(func(SourcePhase, time.Time)); ok {
		record(phase, start)
	}
}

type labSourcesKey struct{}
type labSourcesValue struct {
	urls    []string
	workers int
}

func WithLabSources(ctx context.Context, urls []string, workers int) context.Context {
	return context.WithValue(ctx, labSourcesKey{}, labSourcesValue{urls, workers})
}
func resolveLabSubUrls(ctx context.Context) ([]subEntry, int, int) {
	if v, ok := ctx.Value(labSourcesKey{}).(labSourcesValue); ok {
		out := make([]subEntry, 0, len(v.urls))
		for _, u := range v.urls {
			out = append(out, subEntry{url: u, source: "managed lab"})
		}
		return out, len(out), 0
	}
	return resolveSubUrls(ctx)
}
func labFetchConcurrency(ctx context.Context, fallback int) int {
	if v, ok := ctx.Value(labFetchWorkersKey{}).(int); ok && v > 0 {
		return v
	}
	if v, ok := ctx.Value(labSourcesKey{}).(labSourcesValue); ok && v.workers > 0 {
		return v.workers
	}
	return fallback
}

// LabSourceCache stores only successful subscription bodies and retry metadata.
// A cached body is parsed again, then its nodes are checked normally.
type LabSourceCache interface {
	Lookup(raw string) (body []byte, deferred bool, err error)
	Record(raw string, body []byte, status string) error
}
type labSourceCacheKey struct{}
func WithLabSourceCache(ctx context.Context, cache LabSourceCache) context.Context {
	return context.WithValue(ctx,labSourceCacheKey{},cache)
}
func labSourceCache(ctx context.Context) LabSourceCache {
	v,_:=ctx.Value(labSourceCacheKey{}).(LabSourceCache);return v
}

type labSourceBytesKey struct{}
func WithLabSourceBytes(ctx context.Context,record func(int))context.Context{return context.WithValue(ctx,labSourceBytesKey{},record)}
func recordLabSourceBytes(ctx context.Context,n int){if f,ok:=ctx.Value(labSourceBytesKey{}).(func(int));ok{f(n)}}

type labSourceTransportKey struct{}
var errHTTPSourceDisabled=errors.New("HTTP subscription disabled")
var errSourceRedirect=errors.New("subscription redirect blocked")

// The policy is attached to the lab run, including inherited sources.
func WithLabSourceTransport(ctx context.Context,allowHTTP bool)context.Context{
 return context.WithValue(ctx,labSourceTransportKey{},allowHTTP)
}
func validateSourceTransport(ctx context.Context,raw string)error{
 allow,managed:=ctx.Value(labSourceTransportKey{}).(bool)
 if !managed{return nil}
 u,e:=url.Parse(raw)
 if e!=nil||u.Hostname()==""||u.User!=nil{return errSourceRedirect}
 if u.Scheme=="https"{return nil}
 if u.Scheme=="http"{if allow{return nil};return errHTTPSourceDisabled}
 return errSourceRedirect
}
func sourceRedirectPolicy(ctx context.Context)func(*http.Request,[]*http.Request)error{
 if _,managed:=ctx.Value(labSourceTransportKey{}).(bool);!managed{return nil}
 return func(req *http.Request,via []*http.Request)error{
  if len(via)>=10{return errSourceRedirect}
  if e:=validateSourceTransport(ctx,req.URL.String());e!=nil{return e}
  if len(via)>0&&via[len(via)-1].URL.Scheme=="https"&&req.URL.Scheme!="https"{return errSourceRedirect}
  req.Header.Del("Referer")
  req.Header.Del("If-None-Match")
  req.Header.Del("If-Modified-Since")
  return nil
 }
}

type labSourceCountKey struct{}
func WithLabSourceCount(ctx context.Context,record func(int))context.Context{return context.WithValue(ctx,labSourceCountKey{},record)}
func recordLabSourceCount(ctx context.Context,n int){if f,ok:=ctx.Value(labSourceCountKey{}).(func(int));ok{f(n)}}


// WithLabSourceFilter selects due sources before any download is dispatched.
// Returning false must not be interpreted as a source failure or empty snapshot.
type labSourceFilterKey struct{}

func WithLabSourceFilter(ctx context.Context, due func(string) (bool, error)) context.Context {
	return context.WithValue(ctx, labSourceFilterKey{}, due)
}

// WithLabSourceSnapshot receives each completed source in the serial consumer,
// including failed and empty sources. The callback owns no worker goroutines.
type labSourceSnapshotKey struct{}

func WithLabSourceSnapshot(ctx context.Context, record func(string, string, []map[string]any, LabSourceVersion) error) context.Context {
	return context.WithValue(ctx, labSourceSnapshotKey{}, record)
}


type labFetchWorkersKey struct{}

// WithLabFetchWorkers also caps acquisition when source discovery uses remote lists.
func WithLabFetchWorkers(ctx context.Context, workers int) context.Context {
	return context.WithValue(ctx, labFetchWorkersKey{}, workers)
}

type labSourceFingerprintKey struct{}

// WithLabSourceFingerprint checks a downloaded body's digest against a previously
// committed snapshot. Returning true bypasses decode and emits "unchanged".
func WithLabSourceFingerprint(ctx context.Context, match func(string, string) (bool, error)) context.Context {
	return context.WithValue(ctx, labSourceFingerprintKey{}, match)
}


// LabSourceVersion is committed with the parsed snapshot. HTTP validators
// are only used for a single stable representation without redirects.
type LabSourceVersion struct{
	Hash string
	ETag string
	LastModified string
	Spool string // private transient JSON stream; never persisted as a validator
	Count int
	// Private acquisition cursor, not an HTTP validator. For a pre-windowed
	// spool the cursor refers to the original stream of allowed nodes.
	Windowed bool
	Offset,NextOffset int
}

type labSourceValidatorsKey struct{}

func WithLabSourceValidators(ctx context.Context,lookup func(string)(LabSourceVersion,error))context.Context{
	return context.WithValue(ctx,labSourceValidatorsKey{},lookup)
}


// ResolveLabSourceURLs discovers configured sources without downloading their
// subscriptions. A caller must not interpret partial remote discovery as an
// authoritative deletion of missing URLs.
func ResolveLabSourceURLs(ctx context.Context)[]string{
	entries,_,_:=resolveLabSubUrls(ctx)
	out:=make([]string,0,len(entries))
	for _,entry:=range entries{out=append(out,entry.url)}
	return out
}


type labSourceSpoolKey struct{}

// WithLabSourceSpool enables bounded parsing of common large subscriptions.
// Spools live only for the duration of GetProxies and are private to the
// catalog snapshot consumer.
func WithLabSourceSpool(ctx context.Context,base string)context.Context{
 return context.WithValue(ctx,labSourceSpoolKey{},base)
}

type LabSourceWindow struct{Offset,MaxRows,MaxBytes,NextOffset int}
type labSourceWindowKey struct{}
func WithLabSourceWindow(ctx context.Context,lookup func(string)(LabSourceWindow,error))context.Context{
 return context.WithValue(ctx,labSourceWindowKey{},lookup)
}
