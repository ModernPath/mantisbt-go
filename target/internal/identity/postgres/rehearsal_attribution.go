package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// RehearsalAttribution supplies display labels for explicitly mapped
// historical actors without changing session or account eligibility.
type RehearsalAttribution struct{}

func (RehearsalAttribution) Labels(ctx context.Context, snapshot pgx.Tx, actors []string) (map[string]string, error) {
	rows, err := snapshot.Query(ctx, `SELECT actor_id, label FROM issue_rehearsal_actor_labels
		WHERE actor_id = ANY($1::text[])`, actors)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	labels := make(map[string]string)
	for rows.Next() {
		var actorID, label string
		if err := rows.Scan(&actorID, &label); err != nil {
			return nil, err
		}
		labels[actorID] = label
	}
	return labels, rows.Err()
}
