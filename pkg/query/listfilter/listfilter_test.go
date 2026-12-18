package listfilter

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/projection"
)

func buildTestMapping() TableMapping {
	return TableMapping{
		Dialect:       DialectSQLite,
		RootTable:     "telemetry_events",
		PrimaryKeyCol: "event_id",
		RowOrderCol:   "row_idx",
		ColumnAliases: map[string]string{
			"event_id":       "e.event_id",
			"batch_group":    "e.batch_group",
			"entity_source":  "e.entity_source",
			"entity_id":      "e.entity_id",
			"group_instance": "e.group_instance",
			"reading_f32":    "e.reading_f32",
			"recorded_at":    "e.recorded_at_us",
			"deleted":        "e.deleted",
		},
		ChildTables: map[string]ChildTableMapping{
			"readings:numeric": {
				TableName:            "telemetry_readings",
				ForeignKeyCol:        "event_id",
				KindDiscriminatorCol: "kind",
				KindValue:            "numeric",
				ColumnAliases: map[string]string{
					"readings.metric_code":           "metric_code",
					"readings.numeric.value_primary": "numeric_value",
				},
			},
			"readings:text": {
				TableName:            "telemetry_readings",
				ForeignKeyCol:        "event_id",
				KindDiscriminatorCol: "kind",
				KindValue:            "text",
				ColumnAliases: map[string]string{
					"readings.metric_code": "metric_code",
					"readings.text.note":   "text_note",
				},
			},
		},
		ShreddedMaps: map[string]ShreddedMapMapping{
			"labels": {
				TableName:     "telemetry_annotations",
				ForeignKeyCol: "event_id",
				KeyCol:        "key",
				ValCol:        "value",
			},
		},
	}
}

func TestCompiler_LeafExpressions(t *testing.T) {
	mapping := buildTestMapping()
	compiler, err := NewCompiler(mapping)
	require.NoError(t, err)

	tsLower := int64(1772359200000000)
	tsUpper := int64(1772532000000000)
	fVal := 50.0

	type testCase struct {
		name      string
		expr      projection.Expr
		wantQuery string
		wantArgs  []any
		wantErr   error
	}

	testCases := []testCase{
		{
			name:      "MUST compile MatchAll into full table scan ordered by row index",
			expr:      projection.MatchAll(),
			wantQuery: "SELECT e.event_id FROM telemetry_events e ORDER BY e.row_idx",
			wantArgs:  nil,
		},
		{
			name:      "MUST compile MatchNone into 1=0 predicate",
			expr:      projection.MatchNone(),
			wantQuery: "SELECT e.event_id FROM telemetry_events e WHERE 1 = 0 ORDER BY e.row_idx",
			wantArgs:  nil,
		},
		{
			name:      "MUST compile ColInExpr on string column with single value",
			expr:      projection.ColInExpr{Column: "entity_source", Values: []string{"RACK"}},
			wantQuery: "SELECT e.event_id FROM telemetry_events e WHERE e.entity_source IN (?) ORDER BY e.row_idx",
			wantArgs:  []any{"RACK"},
		},
		{
			name:      "MUST compile ColInExpr on string column with multiple values",
			expr:      projection.ColInExpr{Column: "entity_source", Values: []string{"RACK", "EDGE"}},
			wantQuery: "SELECT e.event_id FROM telemetry_events e WHERE e.entity_source IN (?, ?) ORDER BY e.row_idx",
			wantArgs:  []any{"RACK", "EDGE"},
		},
		{
			name:      "MUST compile BoolEqExpr for true presence bit as 1",
			expr:      projection.BoolEqExpr{Column: "deleted", Value: true},
			wantQuery: "SELECT e.event_id FROM telemetry_events e WHERE e.deleted = 1 ORDER BY e.row_idx",
			wantArgs:  nil,
		},
		{
			name:      "MUST compile BoolEqExpr for false presence bit as 0",
			expr:      projection.BoolEqExpr{Column: "deleted", Value: false},
			wantQuery: "SELECT e.event_id FROM telemetry_events e WHERE e.deleted = 0 ORDER BY e.row_idx",
			wantArgs:  nil,
		},
		{
			name:      "MUST compile RangeExpr with inclusive bounds",
			expr:      projection.RangeExpr{Column: "recorded_at", Lower: &tsLower, LowerInclusive: true, Upper: &tsUpper, UpperInclusive: true},
			wantQuery: "SELECT e.event_id FROM telemetry_events e WHERE e.recorded_at_us >= ? AND e.recorded_at_us <= ? ORDER BY e.row_idx",
			wantArgs:  []any{tsLower, tsUpper},
		},
		{
			name:      "MUST compile FloatRangeExpr with lower-only bound",
			expr:      projection.FloatRangeExpr{Column: "reading_f32", Lower: &fVal, LowerInclusive: true},
			wantQuery: "SELECT e.event_id FROM telemetry_events e WHERE e.reading_f32 >= ? ORDER BY e.row_idx",
			wantArgs:  []any{fVal},
		},
		{
			name:      "MUST compile MapHasKeyExpr into EXISTS subquery on key-value table",
			expr:      projection.MapHasKeyExpr{Column: "labels", Keys: []string{"tier"}},
			wantQuery: "SELECT e.event_id FROM telemetry_events e WHERE EXISTS (SELECT 1 FROM telemetry_annotations m WHERE m.event_id = e.event_id AND m.key IN (?)) ORDER BY e.row_idx",
			wantArgs:  []any{"tier"},
		},
		{
			name:      "MUST compile MapKVExpr into EXISTS subquery on key and value",
			expr:      projection.MapKVExpr{Column: "labels", Key: "env", Value: "prod"},
			wantQuery: "SELECT e.event_id FROM telemetry_events e WHERE EXISTS (SELECT 1 FROM telemetry_annotations m WHERE m.event_id = e.event_id AND m.key = ? AND m.value = ?) ORDER BY e.row_idx",
			wantArgs:  []any{"env", "prod"},
		},
		{
			name: "MUST compile ChildMatchExpr with OpEq and OpFloatRange into EXISTS subquery on child table",
			expr: projection.ChildMatchExpr{
				Table: "readings:numeric",
				Clauses: []projection.ChildClause{
					{Column: "readings.metric_code", Op: projection.ChildOpEq, Values: []string{"TEMP_C"}},
					{Column: "readings.numeric.value_primary", Op: projection.ChildOpFloatRange, Lower: &fVal, LowerInclusive: true},
				},
			},
			wantQuery: "SELECT e.event_id FROM telemetry_events e WHERE EXISTS (SELECT 1 FROM telemetry_readings c WHERE c.event_id = e.event_id AND c.kind = 'numeric' AND c.metric_code IN (?) AND c.numeric_value >= ?) ORDER BY e.row_idx",
			wantArgs:  []any{"TEMP_C", fVal},
		},
		{
			name: "MUST compile ChildMatchExpr with OpSubstr into SQLite instr() predicate",
			expr: projection.ChildMatchExpr{
				Table: "readings:text",
				Clauses: []projection.ChildClause{
					{Column: "readings.text.note", Op: projection.ChildOpSubstr, Values: []string{"spike"}},
				},
			},
			wantQuery: "SELECT e.event_id FROM telemetry_events e WHERE EXISTS (SELECT 1 FROM telemetry_readings c WHERE c.event_id = e.event_id AND c.kind = 'text' AND instr(c.text_note, ?) > 0) ORDER BY e.row_idx",
			wantArgs:  []any{"spike"},
		},
		{
			name:    "MUST fail with ErrFieldUnresolved when column alias is not found in mapping",
			expr:    projection.ColInExpr{Column: "unknown_col", Values: []string{"x"}},
			wantErr: ErrFieldUnresolved,
		},
		{
			name:    "MUST fail with ErrTableUnresolved when child table is not found in mapping",
			expr:    projection.ChildMatchExpr{Table: "readings:unknown"},
			wantErr: ErrTableUnresolved,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := compiler.Compile(tc.expr)
			if tc.wantErr != nil {
				require.Error(t, err)
				require.True(t, errors.Is(err, tc.wantErr), "expected err to wrap %v, got %v", tc.wantErr, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.wantQuery, got.Query)
			require.Equal(t, tc.wantArgs, got.Args)
		})
	}
}

func TestCompiler_CompoundExpressions(t *testing.T) {
	mapping := buildTestMapping()
	compiler, err := NewCompiler(mapping)
	require.NoError(t, err)

	type testCase struct {
		name      string
		expr      projection.Expr
		wantQuery string
		wantArgs  []any
		wantErr   error
	}

	testCases := []testCase{
		{
			name: "MUST compile AndExpr combining multiple root expressions",
			expr: projection.AndExpr{
				Children: []projection.Expr{
					projection.ColInExpr{Column: "entity_source", Values: []string{"RACK"}},
					projection.BoolEqExpr{Column: "deleted", Value: false},
				},
			},
			wantQuery: "SELECT e.event_id FROM telemetry_events e WHERE (e.entity_source IN (?) AND e.deleted = 0) ORDER BY e.row_idx",
			wantArgs:  []any{"RACK"},
		},
		{
			name: "MUST compile OrExpr combining alternatives",
			expr: projection.OrExpr{
				Children: []projection.Expr{
					projection.ColInExpr{Column: "entity_source", Values: []string{"RACK"}},
					projection.ColInExpr{Column: "entity_source", Values: []string{"EDGE"}},
				},
			},
			wantQuery: "SELECT e.event_id FROM telemetry_events e WHERE (e.entity_source IN (?) OR e.entity_source IN (?)) ORDER BY e.row_idx",
			wantArgs:  []any{"RACK", "EDGE"},
		},
		{
			name: "MUST compile NotExpr wrapping nested predicate",
			expr: projection.NotExpr{
				Inner: projection.BoolEqExpr{Column: "deleted", Value: true},
			},
			wantQuery: "SELECT e.event_id FROM telemetry_events e WHERE NOT (e.deleted = 1) ORDER BY e.row_idx",
			wantArgs:  nil,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := compiler.Compile(tc.expr)
			if tc.wantErr != nil {
				require.Error(t, err)
				require.True(t, errors.Is(err, tc.wantErr), "expected err to wrap %v, got %v", tc.wantErr, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.wantQuery, got.Query)
			require.Equal(t, tc.wantArgs, got.Args)
		})
	}
}
