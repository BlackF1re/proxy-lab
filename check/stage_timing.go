package check
import("sync";"time")
type stageTiming struct{mu sync.Mutex;first,last time.Time;work time.Duration;count int}
func(s *stageTiming)record(start time.Time){end:=time.Now();s.mu.Lock();defer s.mu.Unlock();if s.first.IsZero()||start.Before(s.first){s.first=start};if end.After(s.last){s.last=end};s.work+=end.Sub(start);s.count++}
func(a *sourceAudit)timings()map[string]any{out:=map[string]any{};for i,n:=range []string{"availability","egress","content_stability","downloads","sources","source_cache_lookup","source_download","source_decode","source_cache_write"}{s:=&a.timing[i];s.mu.Lock();out[n]=map[string]any{"elapsed_ms":s.last.Sub(s.first).Milliseconds(),"worker_ms":s.work.Milliseconds(),"tasks":s.count};s.mu.Unlock()};return out}
