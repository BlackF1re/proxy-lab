package check

import (
	"net/http"
	"time"
)

// Optional direct measurement uses no environment HTTP proxy and runs before
// the worker pools. It is informational, not an automatic acceptance rule.
func (a *sourceAudit) measureBaseline() {
	q:=a.quality
	t:=&http.Transport{Proxy:nil,DisableKeepAlives:true,TLSHandshakeTimeout:10*time.Second}
	defer t.CloseIdleConnections()
	c:=&http.Client{Transport:t}
	m,e:=qualitySpeedDetailed(c,q.LargeURL,int64(q.LargeMiB)<<20,time.Duration(q.TimeoutSeconds)*time.Second,a.ctx)
	a.baseline=map[string]any{"ok":e==nil,"body_mbps":m.BodyMbps,"total_mbps":m.TotalMbps,"header_ms":m.HeaderMS,"body_bytes":m.Bytes,"body_duration_ms":m.BodyMS,"failure":qualityError(e)}
}
