package aip160

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/codecs"
	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/projection"
)

func buildTelemetryDataset(t *testing.T) *projection.Dataset {
	t.Helper()
	reg := codecs.NewDefaultRegistry()
	tree := projection.SchemaTree{
		RootShortName: "TelemetryEvent",
		Fields: []projection.SchemaField{
			{Name: "event_id", JSONName: "eventId"},
			{Name: "region", JSONName: "region"},
			{Name: "recorded_at", JSONName: "recordedAt"},
			{Name: "locale", JSONName: "locale"},
			{Name: "deleted", JSONName: "deleted", IsMessage: true, Children: []projection.SchemaField{{Name: "by", JSONName: "by"}}},
			{Name: "labels", JSONName: "labels", IsMessage: true, IsMap: true},
			{
				Name: "readings", JSONName: "readings", IsMessage: true, IsRepeated: true,
				Children: []projection.SchemaField{
					{Name: "metric_code", JSONName: "metricCode"},
					{Name: "numeric", JSONName: "numeric", IsMessage: true, Children: []projection.SchemaField{{Name: "value_primary", JSONName: "valuePrimary"}}},
					{Name: "text", JSONName: "text", IsMessage: true, Children: []projection.SchemaField{{Name: "note", JSONName: "note"}}},
				},
			},
		},
	}
	manifest := projection.Manifest{
		Profile:     "telemetry_aip160",
		RootMessage: "TelemetryEvent",
		Fields: map[string]projection.FieldTag{
			"event_id":                       {Strategy: projection.StrategyUUID},
			"region":                         {Strategy: projection.StrategyBounded},
			"recorded_at":                    {Strategy: projection.StrategyTimestamp},
			"locale":                         {Strategy: projection.StrategyIgnored},
			"deleted":                        {Strategy: projection.StrategyEnum, Mode: "presence_bit"},
			"labels":                         {Strategy: projection.StrategyShreddedMap},
			"readings.metric_code":           {Strategy: projection.StrategyBounded},
			"readings.numeric.value_primary": {Strategy: projection.StrategyNumeric, Precision: "f32", Required: true},
			"readings.text.note":             {Strategy: projection.StrategyTextResidual, Required: true},
		},
	}
	plan, err := projection.CompilePlan(tree, manifest, reg)
	require.NoError(t, err)

	records := []map[string]any{
		{
			"eventId":    "00a981f3-c647-43b9-a356-490d1d5ce7cc",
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
			"region":     "us-east",
			"recordedAt": "2026-03-05T10:00:00Z",
			"labels":     map[string]any{"env": "prod"},
			"readings":   []any{},
		},
	}
	enc, err := projection.Encode(plan, records, reg)
	require.NoError(t, err)
	ds, err := projection.Decode(enc.Blob, reg)
	require.NoError(t, err)
	return ds
}

func TestCompileAndEval_AIP160(t *testing.T) {
	ds := buildTelemetryDataset(t)

	type testCase struct {
		name           string
		filter         string
		wantRows       []int
		wantErrContain string
	}

	testCases := []testCase{
		{
			name:           "MUST fail fast when AIP-160 filter references IGNORED field",
			filter:         `locale = "en-US"`,
			wantErrContain: "locale",
		},
		{
			name:           "MUST fail on unterminated string literal",
			filter:         `region = "us-east`,
			wantErrContain: "unterminated",
		},
		{
			name:     "MUST match all rows on empty filter",
			filter:   "",
			wantRows: []int{0, 1, 2},
		},
		{
			name:     "MUST evaluate equality and implicit AND",
			filter:   `region = "us-east" deleted = false`,
			wantRows: []int{0, 2},
		},
		{
			name:     "MUST evaluate OR with parentheses and NOT",
			filter:   `(region = "us-east" OR region = "eu-west") AND NOT deleted = true AND labels.tier:*`,
			wantRows: []int{0},
		},
		{
			name:     "MUST evaluate unary minus negation",
			filter:   `-deleted = true`,
			wantRows: []int{0, 2},
		},
		{
			name:     "MUST evaluate timestamp range comparisons",
			filter:   `recorded_at >= "2026-03-02T00:00:00Z" AND recorded_at < "2026-03-04T00:00:00Z"`,
			wantRows: []int{1},
		},
		{
			name:     "MUST evaluate shredded map key presence and key=value",
			filter:   `labels:"env" AND labels.env = "prod"`,
			wantRows: []int{0, 2},
		},
		{
			name:     "MUST evaluate repeated child numeric range",
			filter:   `readings.numeric.value_primary >= 50.0`,
			wantRows: []int{1},
		},
		{
			name:     "MUST evaluate repeated child text substring via ':' operator",
			filter:   `readings.text.note : "spike"`,
			wantRows: []int{1},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			expr, err := Compile(ds, tc.filter)
			if tc.wantErrContain != "" {
				require.Error(t, err)
				require.Contains(t, err.Error(), tc.wantErrContain)
				return
			}
			require.NoError(t, err)
			res, err := projection.Eval(ds, expr)
			require.NoError(t, err)
			require.Equal(t, tc.wantRows, res.RowIndices)
		})
	}
}
