package projection

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

func buildQueryTestDataset(t *testing.T) *Dataset {
	t.Helper()
	reg := newTestRegistry()
	tree := SchemaTree{
		RootShortName: "TelemetryEvent",
		Fields: []SchemaField{
			{Name: "event_id", JSONName: "eventId"},
			{Name: "sensor_name", JSONName: "sensorName"},
			{Name: "region", JSONName: "region"},
			{Name: "group_instance", JSONName: "groupInstance"},
			{Name: "group_class", JSONName: "groupClass"},
			{Name: "reading_f32", JSONName: "readingF32"},
			{Name: "recorded_at", JSONName: "recordedAt"},
			{Name: "locale", JSONName: "locale"},
			{Name: "deleted", JSONName: "deleted", IsMessage: true, Children: []SchemaField{{Name: "by", JSONName: "by"}}},
			{Name: "labels", JSONName: "labels", IsMessage: true, IsMap: true},
			{
				Name: "readings", JSONName: "readings", IsMessage: true, IsRepeated: true,
				Children: []SchemaField{
					{Name: "metric_code", JSONName: "metricCode"},
					{Name: "numeric", JSONName: "numeric", IsMessage: true, Children: []SchemaField{{Name: "value_primary", JSONName: "valuePrimary"}}},
					{Name: "text", JSONName: "text", IsMessage: true, Children: []SchemaField{{Name: "note", JSONName: "note"}}},
				},
			},
		},
	}
	manifest := Manifest{
		Profile:     "telemetry_query_test",
		RootMessage: "TelemetryEvent",
		Fields: map[string]FieldTag{
			"event_id":                       {Strategy: StrategyUUID},
			"sensor_name":                    {Strategy: StrategyBounded},
			"region":                         {Strategy: StrategyBounded},
			"group_instance":                 {Strategy: StrategyBijective, Codec: "pair_u32", ValidateDerivedJSON: "groupClass"},
			"group_class":                    {Strategy: StrategyDerived, DerivedFrom: "group_instance"},
			"reading_f32":                    {Strategy: StrategyNumeric, Precision: "f32"},
			"recorded_at":                    {Strategy: StrategyTimestamp},
			"locale":                         {Strategy: StrategyIgnored},
			"deleted":                        {Strategy: StrategyEnum, Mode: "presence_bit"},
			"labels":                         {Strategy: StrategyShreddedMap},
			"readings.metric_code":           {Strategy: StrategyBounded},
			"readings.numeric.value_primary": {Strategy: StrategyNumeric, Precision: "f32", Required: true},
			"readings.text.note":             {Strategy: StrategyTextResidual, Required: true},
		},
	}
	plan, err := CompilePlan(tree, manifest, reg)
	require.NoError(t, err)

	records := []map[string]any{
		{
			"eventId":       "00a981f3-c647-43b9-a356-490d1d5ce7cc",
			"sensorName":    "RACK/S100",
			"region":        "us-east",
			"groupInstance": "G100-I1",
			"groupClass":    "G100",
			"readingF32":    21.5,
			"recordedAt":    "2026-03-01T10:00:00Z",
			"labels":        map[string]any{"env": "prod", "tier": "gold"},
			"readings": []any{
				map[string]any{"metricCode": "TEMP_C", "numeric": map[string]any{"valuePrimary": 21.5}},
				map[string]any{"metricCode": "NOTE", "text": map[string]any{"note": "Nominal baseline"}},
			},
		},
		{
			"eventId":       "85907058-7d2c-48c1-be92-bd35cd228313",
			"sensorName":    "RACK/S200",
			"region":        "eu-west",
			"groupInstance": "G200-I2",
			"groupClass":    "G200",
			"readingF32":    88.0,
			"recordedAt":    "2026-03-02T10:00:00Z",
			"deleted":       map[string]any{"by": "ops"},
			"labels":        map[string]any{"env": "staging"},
			"readings": []any{
				map[string]any{"metricCode": "TEMP_C", "numeric": map[string]any{"valuePrimary": 88.0}},
				map[string]any{"metricCode": "NOTE", "text": map[string]any{"note": "Thermal spike detected"}},
			},
		},
		{
			"eventId":       "11111111-2222-3333-4444-555555555555",
			"sensorName":    "EDGE/S100",
			"region":        "us-east",
			"groupInstance": "G100-I3",
			"groupClass":    "G100",
			"readingF32":    10.0,
			"recordedAt":    "2026-03-05T10:00:00Z",
			"labels":        map[string]any{"env": "prod"},
			"readings":      []any{},
		},
	}
	enc, err := Encode(plan, records, reg)
	require.NoError(t, err)
	ds, err := Decode(enc.Blob, reg)
	require.NoError(t, err)
	return ds
}

func TestEval_TopLevelGuards(t *testing.T) {
	ds := buildQueryTestDataset(t)

	type testCase struct {
		name     string
		dataset  *Dataset
		expr     Expr
		wantRows []int
		wantErr  string
	}

	testCases := []testCase{
		{
			name:    "MUST error when dataset is nil",
			dataset: nil,
			expr:    MatchAll(),
			wantErr: "dataset must not be nil",
		},
		{
			name:     "MUST return all rows when expr is nil",
			dataset:  ds,
			expr:     nil,
			wantRows: []int{0, 1, 2},
		},
		{
			name:     "MUST return all rows on MatchAll()",
			dataset:  ds,
			expr:     MatchAll(),
			wantRows: []int{0, 1, 2},
		},
		{
			name:     "MUST return zero rows on MatchNone()",
			dataset:  ds,
			expr:     MatchNone(),
			wantRows: []int{},
		},
		{
			name:    "MUST fail fast when referencing an IGNORED field",
			dataset: ds,
			expr:    ColInExpr{Column: "locale", Values: []string{"en-US"}},
			wantErr: "field \"locale\" is not present in projection profile \"telemetry_query_test\" (ignored or unknown)",
		},
		{
			name:    "MUST fail fast when referencing an unknown child table",
			dataset: ds,
			expr:    ChildMatchExpr{Table: "readings:unknown"},
			wantErr: "child table \"readings:unknown\" is not present in projection profile \"telemetry_query_test\" (ignored or unknown)",
		},
		{
			name:    "MUST fail fast when referencing an unknown child column",
			dataset: ds,
			expr: ChildMatchExpr{
				Table:   "readings:numeric",
				Clauses: []ChildClause{{Column: "readings.numeric.nonexistent"}},
			},
			wantErr: "child column \"readings.numeric.nonexistent\" is not present in table \"readings:numeric\"",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := Eval(tc.dataset, tc.expr)
			if tc.wantErr != "" {
				require.Error(t, err)
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.wantRows, res.RowIndices)
		})
	}
}

func TestEval_RootColumnEvaluators(t *testing.T) {
	ds := buildQueryTestDataset(t)
	tsMar02, err := ParseISO8601Micros("2026-03-02T00:00:00Z")
	require.NoError(t, err)
	tsMar04, err := ParseISO8601Micros("2026-03-04T00:00:00Z")
	require.NoError(t, err)

	type testCase struct {
		name     string
		expr     Expr
		wantRows []int
	}

	testCases := []testCase{
		{
			name:     "MUST evaluate ColInExpr on BOUNDED dictionary column with single value",
			expr:     ColInExpr{Column: "region", Values: []string{"eu-west"}},
			wantRows: []int{1},
		},
		{
			name:     "MUST evaluate ColInExpr on BOUNDED dictionary column with multi values",
			expr:     ColInExpr{Column: "region", Values: []string{"us-east", "eu-west"}},
			wantRows: []int{0, 1, 2},
		},
		{
			name:     "MUST evaluate ColInExpr on UUID column",
			expr:     ColInExpr{Column: "event_id", Values: []string{"85907058-7d2c-48c1-be92-bd35cd228313"}},
			wantRows: []int{1},
		},
		{
			name:     "MUST evaluate ColInExpr on BIJECTIVE uint32 column",
			expr:     ColInExpr{Column: "group_instance", Values: []string{string(strconv.FormatUint(uint64((100<<12)|1), 10))}},
			wantRows: []int{0},
		},
		{
			name:     "MUST evaluate BoolEqExpr on presence_bit column for false",
			expr:     BoolEqExpr{Column: "deleted", Value: false},
			wantRows: []int{0, 2},
		},
		{
			name:     "MUST evaluate BoolEqExpr on presence_bit column for true",
			expr:     BoolEqExpr{Column: "deleted", Value: true},
			wantRows: []int{1},
		},
		{
			name:     "MUST evaluate DictPartInExpr splitting dictionary strings by delimiter and part index",
			expr:     DictPartInExpr{Column: "sensor_name", Sep: "/", Part: 1, Values: []string{"S100"}},
			wantRows: []int{0, 2},
		},
		{
			name:     "MUST evaluate RangeExpr on TIMESTAMP column with inclusive lower and exclusive upper bounds",
			expr:     RangeExpr{Column: "recorded_at", Lower: &tsMar02, LowerInclusive: true, Upper: &tsMar04, UpperInclusive: false},
			wantRows: []int{1},
		},
		{
			name:     "MUST evaluate FloatRangeExpr on NUMERIC column",
			expr:     FloatRangeExpr{Column: "reading_f32", Lower: func(v float64) *float64 { return &v }(50.0), LowerInclusive: true},
			wantRows: []int{1},
		},
		{
			name:     "MUST evaluate MapHasKeyExpr on SHREDDED_MAP",
			expr:     MapHasKeyExpr{Column: "labels", Keys: []string{"tier"}},
			wantRows: []int{0},
		},
		{
			name:     "MUST evaluate MapKVExpr on SHREDDED_MAP",
			expr:     MapKVExpr{Column: "labels", Key: "env", Value: "prod"},
			wantRows: []int{0, 2},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := Eval(ds, tc.expr)
			require.NoError(t, err)
			require.Equal(t, tc.wantRows, res.RowIndices)
		})
	}
}

func TestEval_ChildMatchAndBooleanCombinators(t *testing.T) {
	ds := buildQueryTestDataset(t)
	hiTemp := 50.0

	type testCase struct {
		name     string
		expr     Expr
		wantRows []int
	}

	testCases := []testCase{
		{
			name: "MUST evaluate ChildMatchExpr with numeric float range",
			expr: ChildMatchExpr{
				Table: "readings:numeric",
				Clauses: []ChildClause{
					{Column: "readings.metric_code", Op: ChildOpEq, Values: []string{"TEMP_C"}},
					{Column: "readings.numeric.value_primary", Op: ChildOpFloatRange, Lower: &hiTemp, LowerInclusive: true},
				},
			},
			wantRows: []int{1},
		},
		{
			name: "MUST evaluate ChildMatchExpr with case-insensitive substring match",
			expr: ChildMatchExpr{
				Table: "readings:text",
				Clauses: []ChildClause{
					{Column: "readings.text.note", Op: ChildOpSubstr, Values: []string{"SPIKE"}},
				},
			},
			wantRows: []int{1},
		},
		{
			name: "MUST evaluate compound AND / OR / NOT expressions",
			expr: AndExpr{Children: []Expr{
				OrExpr{Children: []Expr{
					ColInExpr{Column: "region", Values: []string{"us-east"}},
					ColInExpr{Column: "region", Values: []string{"eu-west"}},
				}},
				NotExpr{Inner: BoolEqExpr{Column: "deleted", Value: true}},
				MapHasKeyExpr{Column: "labels", Keys: []string{"tier"}},
			}},
			wantRows: []int{0},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := Eval(ds, tc.expr)
			require.NoError(t, err)
			require.Equal(t, tc.wantRows, res.RowIndices)
		})
	}
}

func TestExtractUUIDs(t *testing.T) {
	ds := buildQueryTestDataset(t)

	type testCase struct {
		name      string
		idCol     string
		rows      []int
		wantUUIDs []string
		wantErr   string
	}

	testCases := []testCase{
		{
			name:    "MUST error when idCol does not exist in dataset",
			idCol:   "missing_col",
			rows:    []int{0},
			wantErr: "id column \"missing_col\" is not present in projection profile",
		},
		{
			name:    "MUST error when idCol is not StrategyUUID",
			idCol:   "sensor_name",
			rows:    []int{0},
			wantErr: "has strategy \"BOUNDED\" (expected UUID)",
		},
		{
			name:      "MUST format matched row UUIDs as canonical lowercase strings",
			idCol:     "event_id",
			rows:      []int{0, 2},
			wantUUIDs: []string{"00a981f3-c647-43b9-a356-490d1d5ce7cc", "11111111-2222-3333-4444-555555555555"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			uuids, err := ExtractUUIDs(ds, tc.idCol, tc.rows)
			if tc.wantErr != "" {
				require.Error(t, err)
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.wantUUIDs, uuids)
		})
	}
}
