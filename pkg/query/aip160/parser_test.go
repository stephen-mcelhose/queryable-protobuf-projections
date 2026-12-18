package aip160

import (
	"errors"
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

func TestLexer_Tokens(t *testing.T) {
	type testCase struct {
		name      string
		input     string
		wantKinds []tokenKind
		wantErr   error
	}

	testCases := []testCase{
		{
			name:      "MUST lex comparison operators, strings, identifiers, and EOF",
			input:     `region = "us-east" AND count >= -42.5`,
			wantKinds: []tokenKind{tokIdent, tokOp, tokString, tokIdent, tokIdent, tokOp, tokIdent, tokEOF},
		},
		{
			name:      "MUST lex parentheses, negation, and wildcards",
			input:     `NOT (labels:* OR labels.env != 'staging')`,
			wantKinds: []tokenKind{tokIdent, tokLParen, tokIdent, tokOp, tokStar, tokIdent, tokIdent, tokOp, tokString, tokRParen, tokEOF},
		},
		{
			name:    "MUST error on unexpected single exclamation point",
			input:   `region ! "us-east"`,
			wantErr: ErrSyntax,
		},
		{
			name:    "MUST error on unterminated string literal",
			input:   `region = "us-east`,
			wantErr: ErrSyntax,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			toks, err := newLexer(tc.input).Tokenize()
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			var gotKinds []tokenKind
			for _, tk := range toks {
				gotKinds = append(gotKinds, tk.kind)
			}
			require.Equal(t, tc.wantKinds, gotKinds)
		})
	}
}

func TestCompile_GuardsAndSyntaxErrors(t *testing.T) {
	ds := buildTelemetryDataset(t)

	type testCase struct {
		name    string
		dataset *projection.Dataset
		filter  string
		wantErr error
	}

	testCases := []testCase{
		{
			name:    "MUST error with ErrNilDataset when dataset is nil",
			dataset: nil,
			filter:  `region = "us-east"`,
			wantErr: projection.ErrNilDataset,
		},
		{
			name:    "MUST fail fast with ErrFieldUnresolved when filter references an IGNORED field",
			dataset: ds,
			filter:  `locale = "en-US"`,
			wantErr: projection.ErrFieldUnresolved,
		},
		{
			name:    "MUST fail fast with ErrFieldUnresolved when filter references an unknown field",
			dataset: ds,
			filter:  `nonexistent = "val"`,
			wantErr: projection.ErrFieldUnresolved,
		},
		{
			name:    "MUST error with ErrSyntax when closing parenthesis is missing",
			dataset: ds,
			filter:  `(region = "us-east"`,
			wantErr: ErrSyntax,
		},
		{
			name:    "MUST error with ErrSyntax when comparison operator is missing",
			dataset: ds,
			filter:  `region "us-east"`,
			wantErr: ErrSyntax,
		},
		{
			name:    "MUST error with ErrSyntax when value token is missing",
			dataset: ds,
			filter:  `region =`,
			wantErr: ErrSyntax,
		},
		{
			name:    "MUST error with ErrInvalidLiteral when boolean field receives invalid boolean literal",
			dataset: ds,
			filter:  `deleted = "maybe"`,
			wantErr: ErrInvalidLiteral,
		},
		{
			name:    "MUST error with ErrInvalidLiteral when timestamp field receives invalid RFC3339 string",
			dataset: ds,
			filter:  `recorded_at >= "2026-99-99"`,
			wantErr: ErrInvalidLiteral,
		},
		{
			name:    "MUST error with ErrInvalidLiteral when numeric field receives invalid float literal",
			dataset: ds,
			filter:  `readings.numeric.value_primary >= "NaN_float"`,
			wantErr: ErrInvalidLiteral,
		},
		{
			name:    "MUST error with ErrUnsupportedOperator when map field receives non-colon operator",
			dataset: ds,
			filter:  `labels = "foo"`,
			wantErr: ErrUnsupportedOperator,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Compile(tc.dataset, tc.filter)
			require.Error(t, err)
			require.True(t, errors.Is(err, tc.wantErr), "expected err to wrap %v, got %v", tc.wantErr, err)
		})
	}
}

func TestCompileAndEval_AIP160Execution(t *testing.T) {
	ds := buildTelemetryDataset(t)

	type testCase struct {
		name     string
		filter   string
		wantRows []int
	}

	testCases := []testCase{
		{
			name:     "MUST match all rows on empty filter string",
			filter:   "",
			wantRows: []int{0, 1, 2},
		},
		{
			name:     "MUST evaluate equality and whitespace implicit AND",
			filter:   `region = "us-east" deleted = false`,
			wantRows: []int{0, 2},
		},
		{
			name:     "MUST evaluate explicit AND conjunction",
			filter:   `region = "us-east" AND deleted = false`,
			wantRows: []int{0, 2},
		},
		{
			name:     "MUST evaluate explicit OR disjunction",
			filter:   `region = "eu-west" OR labels.tier = "gold"`,
			wantRows: []int{0, 1},
		},
		{
			name:     "MUST evaluate NOT negation",
			filter:   `NOT region = "us-east"`,
			wantRows: []int{1},
		},
		{
			name:     "MUST evaluate parenthesized precedence (OR inside AND)",
			filter:   `(region = "eu-west" OR labels.tier = "gold") AND deleted = false`,
			wantRows: []int{0},
		},
		{
			name:     "MUST evaluate SHREDDED_MAP wildcard key existence (labels:*)",
			filter:   `labels.tier:*`,
			wantRows: []int{0},
		},
		{
			name:     "MUST evaluate SHREDDED_MAP key-value colon syntax (labels.env:prod)",
			filter:   `labels.env:prod`,
			wantRows: []int{0, 2},
		},
		{
			name:     "MUST evaluate TIMESTAMP range operators (<, <=, >, >=)",
			filter:   `recorded_at >= "2026-03-02T00:00:00Z" AND recorded_at < "2026-03-04T00:00:00Z"`,
			wantRows: []int{1},
		},
		{
			name:     "MUST evaluate repeated child table float range on numeric subtable",
			filter:   `readings.numeric.value_primary >= 50.0`,
			wantRows: []int{1},
		},
		{
			name:     "MUST evaluate repeated child table substring search on text subtable",
			filter:   `readings.text.note:"spike"`,
			wantRows: []int{1},
		},
		{
			name:     "MUST evaluate compound multi-strategy query across root, map, and child tables",
			filter:   `region = "eu-west" AND labels.env = "staging" AND readings.text.note:"spike"`,
			wantRows: []int{1},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			expr, err := Compile(ds, tc.filter)
			require.NoError(t, err)
			res, err := projection.Eval(ds, expr)
			require.NoError(t, err)
			require.Equal(t, tc.wantRows, res.RowIndices)
		})
	}
}
