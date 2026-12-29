package check

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	proxyutils "github.com/BlackF1re/proxy-lab/proxy"
)

type catalogGeography struct {
 Confirmed int64 `json:"confirmed,omitempty"`
 Retry int64 `json:"retry,omitempty"`
 Evidence int64 `json:"evidence,omitempty"`
 ShareFailed bool `json:"share_failed,omitempty"`
	IP      string `json:"egress_ip"`
	Country string `json:"country"`
}

func (c *labCatalog) publicationPool(ctx context.Context, now time.Time) ([]catalogPoolResult, error) {
	probeWindow := c.probeFreshness()
	probeCutoff := now.Add(-probeWindow).Unix()
	qualityCutoff := now.Add(-c.qualityFreshness()).Unix()
	sourceCutoff := c.sourceCutoff(now)
	rows, err := c.readDB().QueryContext(ctx, `SELECT k.config,j.probe_checked,j.latency_ms,
		(SELECT max(max(coalesce(s.last_success,0),coalesce(seen.seen,0))) FROM catalog_memberships m
		 JOIN catalog_sources s ON s.id=m.source_id
		 LEFT JOIN catalog_partial_seen seen ON seen.source_id=m.source_id AND seen.config_id=m.config_id
		 WHERE m.config_id=j.config_id AND s.scope=? AND NOT EXISTS(SELECT 1 FROM catalog_retired_sources r WHERE r.source_id=s.id)),
		CASE WHEN j.eligible=1 AND j.quality_checked>=? THEN j.result END,
		coalesce(
			(SELECT o.quality FROM catalog_observations o WHERE o.scope=j.scope AND o.config_id=j.config_id
			 AND o.kind=0 AND o.checked=j.probe_checked AND o.checked>=? AND o.quality IS NOT NULL ORDER BY o.checked DESC,o.id DESC LIMIT 1),
			(SELECT o.quality FROM catalog_observations o WHERE o.scope=j.scope AND o.config_id=j.config_id
			 AND o.kind=1 AND o.checked>=? ORDER BY o.checked DESC,o.id DESC LIMIT 1)
		)
		FROM catalog_jobs j INDEXED BY catalog_probe_due CROSS JOIN catalog_configs k ON k.id=j.config_id
		WHERE j.scope=? AND j.class=1 AND j.probe_checked>=? AND `+catalogNoSuspicion+` AND `+catalogActive+
		" ORDER BY j.probe_checked DESC,j.config_id",
		c.scope, qualityCutoff, probeCutoff, qualityCutoff, c.jobScope(), probeCutoff, c.scope, sourceCutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	policy := proxyutils.WithProtocolPolicy(ctx, c.control.Protocols)
	out := make([]catalogPoolResult, 0)
	sizeLimit := catalogPoolByteLimit()
	bytesUsed := 0
	for rows.Next() {
		var raw, quality, diagnostic []byte
		var checked, latency, source int64
		if err := rows.Scan(&raw, &checked, &latency, &source, &quality, &diagnostic); err != nil {
			return nil, err
		}
		var node map[string]any
		if err := decodeCatalogConfig(raw, &node); err != nil {
			return nil, err
		}
		if !proxyutils.ProtocolAllowed(policy, node) {
			continue
		}
		bytesUsed += len(raw) + len(quality) + len(diagnostic)
		if bytesUsed > sizeLimit {
			return nil, fmt.Errorf("fresh catalog exceeds publication byte budget")
		}
		var item catalogPoolResult
		if len(quality) > 0 {
			if err := json.Unmarshal(quality, &item); err != nil {
				return nil, err
			}
		}
		var egress catalogGeography
		if len(diagnostic)>0 && json.Unmarshal(diagnostic,&egress)==nil && egress.Confirmed>0 && now.Unix()-egress.Confirmed>=geoTTL {
   egress.IP,egress.Country="",""
   item.Result.IP,item.Result.Country="",""
  }
  if publicEgress(egress.IP) {
			if egress.Country == "" && item.Result.IP == egress.IP {
    egress.Country = item.Result.Country
   }
   item.Result.IP, item.Result.Country = egress.IP, egress.Country
		}
		item.ShareFailed=egress.ShareFailed
        item.Result.Proxy = node
		item.Result.Latency = time.Duration(latency) * time.Millisecond
		item.Checked=checked
        item.Expires = min(checked+int64(probeWindow/time.Second), source+now.Unix()-sourceCutoff)
		out = append(out, item)
	}
 if err := rows.Err(); err != nil {
  return nil, err
 }
 // Country is a property of the observed exit, not the server address.
 // Reuse it for an IP-only observation only when current evidence agrees.
 countries := make(map[string]string)
 for _, item := range out {
  ip, country := item.Result.IP, item.Result.Country
  if ip == "" || country == "" {
   continue
  }
  if known, exists := countries[ip]; !exists {
   countries[ip] = country
  } else if known != country {
   countries[ip] = ""
  }
 }
 for i := range out {
  result := &out[i].Result
  if result.Country == "" {
   result.Country = countries[result.IP]
  }
 }
 return out, nil
}
