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
