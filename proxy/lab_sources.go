package proxies

import "context"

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
