package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/stephen-mcelhose/queryable-protobuf-projections/examples/grpc-service/internal/domain"
	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/projection"
)

// Engine evaluates typed domain.Filter queries against the normalized indexed SQLite DB.
type Engine struct {
	db *sql.DB
}

// OpenEngine opens a read-only SQLite connection to the indexed relational DB.
func OpenEngine(dbPath string) (*Engine, error) {
	db, err := sql.Open("sqlite", dbPath+"?mode=ro")
	if err != nil {
		return nil, fmt.Errorf("open indexed db %q: %w", dbPath, err)
	}
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping indexed db %q: %w", dbPath, err)
	}
	return &Engine{db: db}, nil
}

// Close releases the underlying SQLite connection.
func (e *Engine) Close() error { return e.db.Close() }

// Name identifies this backend.
func (e *Engine) Name() domain.Backend { return domain.BackendSQLite }

// Search compiles flt into a parameterized SQLite query and returns ordered matching UUIDs.
func (e *Engine) Search(ctx context.Context, flt domain.Filter) (domain.SearchResult, error) {
	t0 := time.Now()
	query, args, err := buildSearchSQL(flt)
	if err != nil {
		return domain.SearchResult{}, err
	}
	rows, err := e.db.QueryContext(ctx, query, args...)
	if err != nil {
		return domain.SearchResult{}, err
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return domain.SearchResult{}, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return domain.SearchResult{}, err
	}
	return domain.SearchResult{
		Backend:       domain.BackendSQLite,
		IDs:           ids,
		ElapsedMicros: float64(time.Since(t0).Nanoseconds()) / 1000.0,
	}, nil
}

func buildSearchSQL(flt domain.Filter) (string, []any, error) {
	var where []string
	var args []any

	appendIn(&where, &args, "e.event_id", flt.EventIDs)
	appendIn(&where, &args, "e.batch_group", flt.BatchGroups)
	if len(flt.GroupInstances) > 0 {
		ph, vals := inPlaceholders(flt.GroupInstances)
		where = append(where, fmt.Sprintf("(e.group_instance IN (%s) OR e.group_instance_u32 IN (%s))", ph, ph))
		args = append(args, vals...)
		args = append(args, vals...)
	}
	appendIn(&where, &args, "e.entity_source", flt.EntitySources)
	appendIn(&where, &args, "e.entity_id", flt.EntityIDs)

	if flt.RecordedAtAfter != "" {
		us, err := projection.ParseISO8601Micros(flt.RecordedAtAfter)
		if err != nil {
			return "", nil, err
		}
		where = append(where, "e.recorded_at_us >= ?")
		args = append(args, us)
	}
	if flt.RecordedAtBefore != "" {
		us, err := projection.ParseISO8601Micros(flt.RecordedAtBefore)
		if err != nil {
			return "", nil, err
		}
		where = append(where, "e.recorded_at_us < ?")
		args = append(args, us)
	}
	if !flt.IncludeDeleted {
		where = append(where, "e.deleted = 0")
	}

	if len(flt.AnnotationKeys) > 0 {
		ph, vals := inPlaceholders(flt.AnnotationKeys)
		where = append(where, fmt.Sprintf("EXISTS (SELECT 1 FROM telemetry_annotations a WHERE a.event_id = e.event_id AND a.key IN (%s))", ph))
		args = append(args, vals...)
	}
	if len(flt.AnnotationKV) > 0 {
		keys := make([]string, 0, len(flt.AnnotationKV))
		for k := range flt.AnnotationKV {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			where = append(where, "EXISTS (SELECT 1 FROM telemetry_annotations a WHERE a.event_id = e.event_id AND a.key = ? AND a.value = ?)")
			args = append(args, k, flt.AnnotationKV[k])
		}
	}

	appendChildReadingClauses(&where, &args, flt)

	q := "SELECT e.event_id FROM telemetry_events e"
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	q += " ORDER BY e.row_idx"
	return q, args, nil
}

func appendChildReadingClauses(where *[]string, args *[]any, flt domain.Filter) {
	if flt.ReadingsNumericValueMin != nil || flt.ReadingsNumericValueMax != nil {
		var sub []string
		sub = append(sub, "r.event_id = e.event_id", "r.kind = 'numeric'")
		if flt.ReadingsNumericValueMin != nil {
			sub = append(sub, "r.numeric_value >= ?")
			*args = append(*args, *flt.ReadingsNumericValueMin)
		}
		if flt.ReadingsNumericValueMax != nil {
			sub = append(sub, "r.numeric_value <= ?")
			*args = append(*args, *flt.ReadingsNumericValueMax)
		}
		appendIn(&sub, args, "r.metric_code", flt.ReadingsMetricCodes)
		*where = append(*where, "EXISTS (SELECT 1 FROM telemetry_readings r WHERE "+strings.Join(sub, " AND ")+")")
	}

	if len(flt.ReadingsCategoricalLabels) > 0 {
		var sub []string
		sub = append(sub, "r.event_id = e.event_id", "r.kind = 'categorical'")
		appendIn(&sub, args, "r.categorical_label", flt.ReadingsCategoricalLabels)
		appendIn(&sub, args, "r.metric_code", flt.ReadingsMetricCodes)
		*where = append(*where, "EXISTS (SELECT 1 FROM telemetry_readings r WHERE "+strings.Join(sub, " AND ")+")")
	}

	if flt.ReadingsTextNoteContains != "" {
		var sub []string
		sub = append(sub, "r.event_id = e.event_id", "r.kind = 'text'", "instr(r.text_note, ?) > 0")
		*args = append(*args, flt.ReadingsTextNoteContains)
		appendIn(&sub, args, "r.metric_code", flt.ReadingsMetricCodes)
		*where = append(*where, "EXISTS (SELECT 1 FROM telemetry_readings r WHERE "+strings.Join(sub, " AND ")+")")
	}
}

func appendIn(where *[]string, args *[]any, col string, vals []string) {
	if len(vals) == 0 {
		return
	}
	ph, anyVals := inPlaceholders(vals)
	*where = append(*where, fmt.Sprintf("%s IN (%s)", col, ph))
	*args = append(*args, anyVals...)
}

func inPlaceholders(vals []string) (string, []any) {
	ph := make([]string, len(vals))
	out := make([]any, len(vals))
	for i, v := range vals {
		ph[i] = "?"
		out[i] = v
	}
	return strings.Join(ph, ","), out
}
