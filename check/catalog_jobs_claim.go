package check

import (
	"context"
	"database/sql"
	"time"
)

func (c *labCatalog) claimJob(ctx context.Context, quality bool, preferred int, now time.Time) (*catalogJob, error) {
	token, err := catalogToken()
	if err != nil {
		return nil, err
	}
	return storageWrite(c.batch, c.db, ctx, func(tx *sql.Tx) (*catalogJob, error) {
		var err error
		if err := c.checkLock(ctx, tx); err != nil {
			return nil, err
		}
		scope := c.jobScope()
		j := &catalogJob{token: token, claimed: now}
		var raw []byte
		var name string
		var ms, hintMS int64
		classes := []int{preferred}
		if quality {
			classes = append(classes, 1-preferred)
		} else {
			for _, class := range [...]int{catalogNew, catalogAlive, catalogFailed} {
				if class != preferred {
					classes = append(classes, class)
				}
			}
		}
		due, until, lease := "next_probe", "probe_until", "probe_lease"
		extra := ""
		hint := ""
		if quality {
			due, until, lease = "next_quality", "quality_until", "quality_lease"
			hint = " INDEXED BY catalog_quality_priority"
			extra = " AND j.probe_checked>=? AND j.eligible=? AND susp.config_id IS NULL"
		}
		found := false
		for _, class := range classes {
			args := []any{scope, class, now.Unix(), now.Unix(), c.scope, c.sourceCutoff(now)}
			if quality {
				args[1] = catalogAlive
				args = append(args, now.Add(-c.probeFreshness()).Unix(), class)
			}
			query := `SELECT j.config_id,j.class,j.latency_ms,k.config,j.failures,coalesce(h.preferred,''),coalesce(h.timeout_ms,0),susp.config_id IS NOT NULL,
			coalesce((SELECT m.name FROM catalog_memberships m JOIN catalog_sources s ON s.id=m.source_id WHERE m.config_id=j.config_id AND s.scope=j_scope.scope ORDER BY m.source_id LIMIT 1),'')
			FROM catalog_jobs j` + hint + ` CROSS JOIN catalog_configs k ON k.id=j.config_id
			LEFT JOIN catalog_probe_hints h ON h.scope=j.scope AND h.config_id=j.config_id
			LEFT JOIN catalog_suspicions susp ON susp.scope=j.scope AND susp.config_id=j.config_id
			CROSS JOIN (SELECT ? AS scope) j_scope
			WHERE j.scope=? AND j.class=? AND j.` + due + `<=? AND j.` + until + `<=? AND ` + catalogActive + extra +
				" ORDER BY j." + due + ",j.config_id LIMIT 1"
			args = append([]any{c.scope}, args...)
			err = tx.QueryRowContext(ctx, query, args...).Scan(&j.id, &j.class, &ms, &raw, &j.failures, &j.preferred, &hintMS, &j.suspected, &name)
			if err == sql.ErrNoRows {
				continue
			}
			if err != nil {
				return nil, err
			}
			found = true
			break
		}
		if !found {
			return nil, nil
		}
		if err = decodeClientNode(raw, j.id, name, &j.node); err != nil {
			// Undecodable rows must not be re-claimed forever (worker error flood).
			_, _ = tx.ExecContext(ctx, `UPDATE catalog_jobs SET class=2,failures=failures+1,next_probe=?,probe_lease='',probe_until=0,
			eligible=0,result=NULL,quality_lease='',quality_until=0,next_quality=0 WHERE scope=? AND config_id=?`,
				now.Add(24*time.Hour).Unix(), scope, j.id)
			return nil, nil
		}
		if quality {
			_,g,e:=c.latestGeo(ctx,tx,j.id)
			if e!=nil{return nil,e}
			if g.Confirmed>now.Unix()-geoTTL && publicEgress(g.IP) {
				j.egress=egressObservation{IP:g.IP,Country:g.Country}
			}
		}
		j.latency = time.Duration(ms) * time.Millisecond
		j.timeout = time.Duration(hintMS) * time.Millisecond
		if _, err = tx.ExecContext(ctx, "UPDATE catalog_jobs SET "+lease+"=?,"+until+"=? WHERE scope=? AND config_id=?", token, now.Add(catalogLease).Unix(), scope, j.id); err != nil {
			return nil, err
		}
		return j, nil
	})
}
