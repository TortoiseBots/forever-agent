// Package worlddb reads the ids the scene exporter needs from a ForeverCore world database. Every query is a
// read-only SELECT; the connection string comes from the caller, never from this package.
package worlddb

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"time"

	_ "github.com/go-sql-driver/mysql"
)

// DisplayIDs returns the CreatureDisplayInfo ids of every creature that spawns on a map, ascending and unique.
// It opens the database per call: the exporter asks once per map and the process is short lived.
func DisplayIDs(dsn string, mapID uint32) ([]uint32, error) {
	if dsn == "" {
		return nil, fmt.Errorf("worlddb: no connection string")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, fmt.Errorf("worlddb: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	rows, err := db.QueryContext(ctx, `
SELECT DISTINCT m.CreatureDisplayID
FROM creature c
JOIN creature_template_model m ON m.CreatureID = c.id
WHERE c.map = ?`, mapID)
	if err != nil {
		return nil, fmt.Errorf("worlddb: map %d: %w", mapID, err)
	}
	defer rows.Close()
	var ids []uint32
	for rows.Next() {
		var id uint32
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("worlddb: map %d: %w", mapID, err)
		}
		if id != 0 {
			ids = append(ids, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("worlddb: map %d: %w", mapID, err)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	out := ids[:0]
	for _, id := range ids {
		if len(out) == 0 || out[len(out)-1] != id {
			out = append(out, id)
		}
	}
	return out, nil
}
