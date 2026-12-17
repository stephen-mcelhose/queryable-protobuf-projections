package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// Hydrator fetches full 41-field TelemetryEvent payloads by primary key.
type Hydrator struct {
	db *sql.DB
}

// OpenHydrator opens a read-only SQLite connection to the PK-only System-of-Record DB.
func OpenHydrator(dbPath string) (*Hydrator, error) {
	db, err := sql.Open("sqlite", dbPath+"?mode=ro")
	if err != nil {
		return nil, fmt.Errorf("open pk db %q: %w", dbPath, err)
	}
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping pk db %q: %w", dbPath, err)
	}
	return &Hydrator{db: db}, nil
}

// Close releases the underlying SQLite connection.
func (h *Hydrator) Close() error { return h.db.Close() }

// GetByID retrieves one full TelemetryEvent JSON payload by primary key.
func (h *Hydrator) GetByID(ctx context.Context, eventID string) ([]byte, bool, error) {
	var payload []byte
	err := h.db.QueryRowContext(ctx, `SELECT payload FROM telemetry_events WHERE event_id = ?`, eventID).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return payload, true, nil
}

// BatchGetByIDs retrieves full payloads for eventIDs in a single PK IN (...) query,
// preserving the caller's exact UUID order.
func (h *Hydrator) BatchGetByIDs(ctx context.Context, eventIDs []string) ([][]byte, error) {
	if len(eventIDs) == 0 {
		return nil, nil
	}
	placeholders := make([]string, len(eventIDs))
	args := make([]any, len(eventIDs))
	for i, id := range eventIDs {
		placeholders[i] = "?"
		args[i] = id
	}
	query := fmt.Sprintf(`SELECT event_id, payload FROM telemetry_events WHERE event_id IN (%s)`, strings.Join(placeholders, ","))
	rows, err := h.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	byID := make(map[string][]byte, len(eventIDs))
	for rows.Next() {
		var id string
		var payload []byte
		if err := rows.Scan(&id, &payload); err != nil {
			return nil, err
		}
		byID[id] = payload
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	ordered := make([][]byte, 0, len(eventIDs))
	for _, id := range eventIDs {
		if p, ok := byID[id]; ok {
			ordered = append(ordered, p)
		}
	}
	return ordered, nil
}
