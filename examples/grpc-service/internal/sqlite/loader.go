package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	_ "modernc.org/sqlite"

	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/codecs"
	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/projection"
)

// LoadStats reports record counts and file sizes for both SQLite artifacts.
type LoadStats struct {
	RecordCount    int
	PKDBBytes      int64
	IndexedDBBytes int64
	Elapsed        time.Duration
}

type jsonCorpus struct {
	Events []json.RawMessage `json:"events"`
}

type parsedEvent struct {
	EventID       string            `json:"eventId"`
	BatchGroup    string            `json:"batchGroup"`
	GroupInstance string            `json:"groupInstance"`
	GroupClass    string            `json:"groupClass"`
	RecordedAt    string            `json:"recordedAt"`
	Deleted       json.RawMessage   `json:"deleted"`
	Entity        parsedEntity      `json:"entity"`
	Annotations   map[string]string `json:"annotations"`
	Readings      []parsedReading   `json:"readings"`
}

type parsedEntity struct {
	Source string `json:"source"`
	ID     string `json:"id"`
}

type parsedReading struct {
	MetricCode  string             `json:"metricCode"`
	Numeric     *parsedNumeric     `json:"numeric"`
	Categorical *parsedCategorical `json:"categorical"`
	Text        *parsedText        `json:"text"`
}

type parsedNumeric struct {
	Value float32 `json:"value"`
}

type parsedCategorical struct {
	Label string `json:"label"`
}

type parsedText struct {
	Note string `json:"note"`
}

const pkSchemaSQL = `
CREATE TABLE telemetry_events (
	event_id TEXT PRIMARY KEY,
	payload  BLOB NOT NULL
) WITHOUT ROWID;
`

const indexedSchemaSQL = `
CREATE TABLE telemetry_events (
	row_idx            INTEGER NOT NULL,
	event_id           TEXT PRIMARY KEY,
	batch_group        TEXT NOT NULL,
	group_instance     TEXT NOT NULL,
	group_instance_u32 TEXT NOT NULL,
	entity_source      TEXT NOT NULL,
	entity_id          TEXT NOT NULL,
	recorded_at_us     INTEGER NOT NULL,
	deleted            INTEGER NOT NULL
);

CREATE TABLE telemetry_annotations (
	event_id TEXT NOT NULL,
	key      TEXT NOT NULL,
	value    TEXT NOT NULL
);

CREATE TABLE telemetry_readings (
	event_id          TEXT NOT NULL,
	kind              TEXT NOT NULL,
	metric_code       TEXT NOT NULL,
	numeric_value     REAL,
	categorical_label TEXT,
	text_note         TEXT
);

CREATE INDEX idx_events_row_idx        ON telemetry_events(row_idx);
CREATE INDEX idx_events_batch_group    ON telemetry_events(batch_group, deleted);
CREATE INDEX idx_events_group_inst     ON telemetry_events(group_instance);
CREATE INDEX idx_events_group_inst_u32 ON telemetry_events(group_instance_u32);
CREATE INDEX idx_events_entity         ON telemetry_events(entity_source, entity_id);
CREATE INDEX idx_events_recorded_at    ON telemetry_events(recorded_at_us);
CREATE INDEX idx_events_deleted        ON telemetry_events(deleted);
CREATE INDEX idx_ann_key_val           ON telemetry_annotations(key, value, event_id);
CREATE INDEX idx_ann_event_key         ON telemetry_annotations(event_id, key, value);
CREATE INDEX idx_read_num              ON telemetry_readings(kind, metric_code, numeric_value, event_id);
CREATE INDEX idx_read_cat              ON telemetry_readings(kind, categorical_label, metric_code, event_id);
CREATE INDEX idx_read_txt              ON telemetry_readings(kind, event_id, metric_code, text_note);
`

// LoadCorpus populates both the PK-only System-of-Record DB and the normalized indexed DB.
func LoadCorpus(ctx context.Context, inputJSON, pkDBPath, indexedDBPath string) (LoadStats, error) {
	t0 := time.Now()
	raw, err := os.ReadFile(inputJSON)
	if err != nil {
		return LoadStats{}, fmt.Errorf("read corpus %q: %w", inputJSON, err)
	}
	var corpus jsonCorpus
	if err := json.Unmarshal(raw, &corpus); err != nil {
		return LoadStats{}, fmt.Errorf("parse corpus JSON: %w", err)
	}

	codec, err := codecs.NewPrefixPairU32("code_pair_u32", "G", "-I", 20, 12)
	if err != nil {
		return LoadStats{}, fmt.Errorf("init code_pair_u32 codec: %w", err)
	}

	if err := writePKDB(ctx, pkDBPath, corpus.Events); err != nil {
		return LoadStats{}, err
	}
	if err := writeIndexedDB(ctx, indexedDBPath, corpus.Events, codec); err != nil {
		return LoadStats{}, err
	}

	pkInfo, err := os.Stat(pkDBPath)
	if err != nil {
		return LoadStats{}, err
	}
	idxInfo, err := os.Stat(indexedDBPath)
	if err != nil {
		return LoadStats{}, err
	}

	return LoadStats{
		RecordCount:    len(corpus.Events),
		PKDBBytes:      pkInfo.Size(),
		IndexedDBBytes: idxInfo.Size(),
		Elapsed:        time.Since(t0),
	}, nil
}

func openFreshDB(path string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	_ = os.Remove(path)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	return db, nil
}

func writePKDB(ctx context.Context, path string, events []json.RawMessage) error {
	db, err := openFreshDB(path)
	if err != nil {
		return err
	}
	defer db.Close()

	if _, err := db.ExecContext(ctx, pkSchemaSQL); err != nil {
		return fmt.Errorf("init pk schema: %w", err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	stmt, err := tx.PrepareContext(ctx, `INSERT INTO telemetry_events (event_id, payload) VALUES (?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	var idOnly struct {
		EventID string `json:"eventId"`
	}
	for _, raw := range events {
		if err := json.Unmarshal(raw, &idOnly); err != nil {
			return fmt.Errorf("extract eventId: %w", err)
		}
		if _, err := stmt.ExecContext(ctx, idOnly.EventID, []byte(raw)); err != nil {
			return fmt.Errorf("insert pk row %s: %w", idOnly.EventID, err)
		}
	}
	return tx.Commit()
}

type indexedStmts struct {
	event   *sql.Stmt
	ann     *sql.Stmt
	reading *sql.Stmt
}

func prepareIndexedStmts(ctx context.Context, tx *sql.Tx) (*indexedStmts, error) {
	evStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO telemetry_events
			(row_idx, event_id, batch_group, group_instance, group_instance_u32, entity_source, entity_id, recorded_at_us, deleted)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return nil, err
	}
	annStmt, err := tx.PrepareContext(ctx, `INSERT INTO telemetry_annotations (event_id, key, value) VALUES (?, ?, ?)`)
	if err != nil {
		_ = evStmt.Close()
		return nil, err
	}
	readStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO telemetry_readings (event_id, kind, metric_code, numeric_value, categorical_label, text_note)
		VALUES (?, ?, ?, ?, ?, ?)`)
	if err != nil {
		_ = evStmt.Close()
		_ = annStmt.Close()
		return nil, err
	}
	return &indexedStmts{event: evStmt, ann: annStmt, reading: readStmt}, nil
}

func (s *indexedStmts) close() {
	_ = s.event.Close()
	_ = s.ann.Close()
	_ = s.reading.Close()
}

func writeIndexedDB(ctx context.Context, path string, events []json.RawMessage, codec *codecs.PrefixPairU32) error {
	db, err := openFreshDB(path)
	if err != nil {
		return err
	}
	defer db.Close()

	if _, err := db.ExecContext(ctx, indexedSchemaSQL); err != nil {
		return fmt.Errorf("init indexed schema: %w", err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	stmts, err := prepareIndexedStmts(ctx, tx)
	if err != nil {
		return err
	}
	defer stmts.close()

	for idx, raw := range events {
		if err := insertIndexedEvent(ctx, stmts, idx, raw, codec); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func insertIndexedEvent(ctx context.Context, stmts *indexedStmts, idx int, raw json.RawMessage, codec *codecs.PrefixPairU32) error {
	var ev parsedEvent
	if err := json.Unmarshal(raw, &ev); err != nil {
		return fmt.Errorf("parse event %d: %w", idx, err)
	}
	u32, err := codec.Encode(ev.GroupInstance, ev.GroupClass)
	if err != nil {
		return fmt.Errorf("encode group_instance %q: %w", ev.GroupInstance, err)
	}
	tsUs, err := projection.ParseISO8601Micros(ev.RecordedAt)
	if err != nil {
		return fmt.Errorf("parse recordedAt %q: %w", ev.RecordedAt, err)
	}
	del := 0
	if len(ev.Deleted) > 0 && string(ev.Deleted) != "null" {
		del = 1
	}
	if _, err := stmts.event.ExecContext(ctx, idx, ev.EventID, ev.BatchGroup, ev.GroupInstance,
		strconv.FormatUint(uint64(u32), 10), ev.Entity.Source, ev.Entity.ID, tsUs, del); err != nil {
		return err
	}
	if err := insertAnnotations(ctx, stmts.ann, ev.EventID, ev.Annotations); err != nil {
		return err
	}
	return insertReadings(ctx, stmts.reading, ev.EventID, ev.Readings)
}

func insertAnnotations(ctx context.Context, stmt *sql.Stmt, eventID string, anns map[string]string) error {
	for k, v := range anns {
		if _, err := stmt.ExecContext(ctx, eventID, k, v); err != nil {
			return err
		}
	}
	return nil
}

func insertReadings(ctx context.Context, stmt *sql.Stmt, eventID string, readings []parsedReading) error {
	for _, r := range readings {
		if err := insertOneReading(ctx, stmt, eventID, r); err != nil {
			return err
		}
	}
	return nil
}

func insertOneReading(ctx context.Context, stmt *sql.Stmt, eventID string, r parsedReading) error {
	if r.Numeric != nil {
		if _, err := stmt.ExecContext(ctx, eventID, "numeric", r.MetricCode, float64(r.Numeric.Value), nil, nil); err != nil {
			return err
		}
	}
	if r.Categorical != nil {
		if _, err := stmt.ExecContext(ctx, eventID, "categorical", r.MetricCode, nil, r.Categorical.Label, nil); err != nil {
			return err
		}
	}
	if r.Text != nil {
		if _, err := stmt.ExecContext(ctx, eventID, "text", r.MetricCode, nil, nil, r.Text.Note); err != nil {
			return err
		}
	}
	return nil
}
