package repository

import (
	"context"
	"time"
)

// Once published the bound must never rewind, including after an administrator
// selects a longer retention period. Writers hold a shared lock for one batch;
// cleanup releases the exclusive lock before deleting any history.
func (r *dashboardAggregationRepository) CleanupTraffic(ctx context.Context, cutoff time.Time) error {
	var effective time.Time
	if _, err := r.sql.ExecContext(ctx, `UPDATE user_traffic_retention SET retained_from=$1
		WHERE singleton AND retained_from < $1`, cutoff.UTC()); err != nil {
		return err
	}
	if err := scanSingleRow(ctx, r.sql, `SELECT retained_from FROM user_traffic_retention WHERE singleton`, nil, &effective); err != nil {
		return err
	}
	const batch = 2000
	for _, query := range []string{
		`WITH old AS (SELECT event_id FROM user_traffic_events WHERE started_at < $1
			ORDER BY started_at, event_id LIMIT $2)
		 DELETE FROM user_traffic_events t USING old WHERE t.event_id=old.event_id`,
		`WITH old AS (SELECT bucket_start,user_id,api_key_id,group_id FROM user_traffic_hourly
			WHERE bucket_start < $1 ORDER BY bucket_start LIMIT $2)
		 DELETE FROM user_traffic_hourly t USING old
		 WHERE (t.bucket_start,t.user_id,t.api_key_id,t.group_id)=(old.bucket_start,old.user_id,old.api_key_id,old.group_id)`,
	} {
		for {
			res, err := r.sql.ExecContext(ctx, query, effective, batch)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n < batch {
				break
			}
		}
	}
	return nil
}
