package projection

import (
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
			"eventId":    "00a981f3-c647-43b9-a356-490d1d5ce7cc",
			"sensorName": "RACK/S100",
			"region":     "us-east",
			"recordedAt": "2026-03-01T10:00:00Z",
			"labels":     map[string]any{"env": "prod", "tier": "gold"},
			"readings": []any{
				map[string]any{"metricCode": "TEMP_C", "numeric": map[string]any{"valuePrimary": 21.5}},
				map[string]any{"metricCode": "NOTE", "text": map[string]any{"note": "Nominal baseline"}},
			},
		},
		{
			"eventId":    "85907058-7d2c-48c1-be92-bd35cd228313",
			"sensorName": "RACK/S200",
			"region":     "eu-west",
			"recordedAt": "2026-03-02T10:00:00Z",
			"deleted":    map[string]any{"by": "ops"},
			"labels":     map[string]any{"env": "staging"},
			"readings": []any{
				map[string]any{"metricCode": "TEMP_C", "numeric": map[string]any{"valuePrimary": 88.0}},
				map[string]any{"metricCode": "NOTE", "text": map[string]any{"note": "Thermal spike detected"}},
			},
		},
		{
			"eventId":    "11111111-2222-3333-4444-555555555555",
			"sensorName": "EDGE/S100",
			"region":     "us-east",
			"recordedAt": "2026-03-05T10:00:00Z",
			"labels":     map[string]any{"env": "prod"},
			"readings":   []any{},
		},
	}
	enc, err := Encode(plan, records, reg)
	require.NoError(t, err)
	ds, err := Decode(enc.Blob, reg)
	require.NoError(t, err)
	return ds
}

func TestEval_QueryAST(t *testing.T) {
	ds := buildQueryTestDataset(t)
	tsMar02, err := ParseISO8601Micros("2026-03-02T00:00:00Z")
	require.NoError(t, err)
	tsMar04, err := ParseISO8601Micros("2026-03-04T00:00:00Z")
	require.NoError(t, err)
	hiTemp := 50.0

	type testCase struct {
		name           string
		expr           Expr
		wantRows       []int
		wantErrContain string
	}

	testCases := []testCase{
		{
			name:           "MUST fail fast when referencing an IGNORED field",
			expr:           ColInExpr{Column: "locale", Values: []string{"en-US"}},
			wantErrContain: "locale",
		},
		{
			name:           "MUST fail fast when referencing an unknown child table",
			expr:           ChildMatchExpr{Table: "readings:missing"},
			wantErrContain: "readings:missing",
		},
		{
			name:     "MUST evaluate ColInExpr on BOUNDED dictionary column",
			expr:     ColInExpr{Column: "region", Values: []string{"us-east"}},
			wantRows: []int{0, 2},
		},
		{
			name:     "MUST evaluate ColInExpr on UUID column",
			expr:     ColInExpr{Column: "event_id", Values: []string{"85907058-7d2c-48c1-be92-bd35cd228313"}},
			wantRows: []int{1},
		},
		{
			name:     "MUST evaluate BoolEqExpr on presence_bit column",
			expr:     BoolEqExpr{Column: "deleted", Value: false},
			wantRows: []int{0, 2},
		},
		{
			name:     "MUST evaluate DictPartInExpr on suffix after separator",
			expr:     DictPartInExpr{Column: "sensor_name", Sep: "/", Part: 1, Values: []string{"S100"}},
			wantRows: []int{0, 2},
		},
		{
			name:     "MUST evaluate RangeExpr on TIMESTAMP column",
			expr:     RangeExpr{Column: "recorded_at", Lower: &tsMar02, LowerInclusive: true, Upper: &tsMar04, UpperInclusive: false},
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
			name: "MUST evaluate compound AND / OR / NOT",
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
			if tc.wantErrContain != "" {
				require.Error(t, err)
				require.Contains(t, err.Error(), tc.wantErrContain)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.wantRows, res.RowIndices)
		})
	}
}
