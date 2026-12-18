package projection

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCompilePlan_HeaderGuards(t *testing.T) {
	type testCase struct {
		name     string
		manifest Manifest
		wantErr  string
	}

	testCases := []testCase{
		{
			name:     "MUST error when profile is empty",
			manifest: Manifest{Profile: "", RootMessage: "R", Fields: map[string]FieldTag{}},
			wantErr:  "manifest must define profile, root_message, and fields",
		},
		{
			name:     "MUST error when root_message is empty",
			manifest: Manifest{Profile: "p", RootMessage: "", Fields: map[string]FieldTag{}},
			wantErr:  "manifest must define profile, root_message, and fields",
		},
		{
			name:     "MUST error when fields map is nil",
			manifest: Manifest{Profile: "p", RootMessage: "R", Fields: nil},
			wantErr:  "manifest must define profile, root_message, and fields",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CompilePlan(sampleTree(), tc.manifest, nil)
			require.Error(t, err)
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

func TestCompilePlan_FailClosedAndCompatibilityGuards(t *testing.T) {
	type testCase struct {
		name     string
		manifest Manifest
		wantErr  string
	}

	validFields := func() map[string]FieldTag {
		return map[string]FieldTag{
			"event_id":                       {Strategy: StrategyUUID},
			"group_instance":                 {Strategy: StrategyBijective, Codec: "pair_u32"},
			"group_class":                    {Strategy: StrategyDerived, DerivedFrom: "group_instance"},
			"locale":                         {Strategy: StrategyIgnored},
			"deleted":                        {Strategy: StrategyEnum, Mode: "presence_bit"},
			"labels":                         {Strategy: StrategyShreddedMap},
			"readings.metric_code":           {Strategy: StrategyBounded},
			"readings.numeric.value_primary": {Strategy: StrategyNumeric, Precision: "f32", Required: true},
		}
	}

	withMutation := func(fn func(map[string]FieldTag)) Manifest {
		f := validFields()
		fn(f)
		return Manifest{Profile: "test", RootMessage: "TelemetryEvent", Fields: f}
	}

	testCases := []testCase{
		{
			name:     "MUST fail closed when any proto field lacks an explicit strategy",
			manifest: withMutation(func(f map[string]FieldTag) { delete(f, "locale") }),
			wantErr:  "fail-closed violation: 1 proto field(s) lack an explicit ADR-0003 EncodingStrategy: [locale]",
		},
		{
			name: "MUST fail closed on ENCODING_UNSPECIFIED",
			manifest: withMutation(func(f map[string]FieldTag) {
				f["locale"] = FieldTag{Strategy: StrategyUnspecified}
			}),
			wantErr: "ENCODING_UNSPECIFIED (forbidden by ADR-0003 fail-closed policy)",
		},
		{
			name: "MUST fail closed on invalid strategy string",
			manifest: withMutation(func(f map[string]FieldTag) {
				f["locale"] = FieldTag{Strategy: EncodingStrategy("UNKNOWN_STRAT")}
			}),
			wantErr: "has invalid strategy \"UNKNOWN_STRAT\"",
		},
		{
			name: "MUST fail closed on unknown BIJECTIVE codec",
			manifest: withMutation(func(f map[string]FieldTag) {
				f["group_instance"] = FieldTag{Strategy: StrategyBijective, Codec: "missing_codec"}
			}),
			wantErr: "requires registered BIJECTIVE codec, got \"missing_codec\"",
		},
		{
			name: "MUST fail closed on stale unreachable manifest path",
			manifest: withMutation(func(f map[string]FieldTag) {
				f["does_not_exist"] = FieldTag{Strategy: StrategyIgnored}
			}),
			wantErr: "manifest contains unknown/unreachable proto paths: [does_not_exist]",
		},
		{
			name: "MUST fail closed when map field uses non-SHREDDED_MAP strategy",
			manifest: withMutation(func(f map[string]FieldTag) {
				f["labels"] = FieldTag{Strategy: StrategyBounded}
			}),
			wantErr: "map field \"labels\" must use SHREDDED_MAP or IGNORED, got BOUNDED",
		},
		{
			name: "MUST fail closed when message field uses leaf strategy without presence_bit",
			manifest: withMutation(func(f map[string]FieldTag) {
				f["deleted"] = FieldTag{Strategy: StrategyBounded}
			}),
			wantErr: "message field \"deleted\" cannot use leaf strategy BOUNDED",
		},
	}

	reg := newTestRegistry()
	tree := sampleTree()

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := CompilePlan(tree, tc.manifest, reg)
			require.Error(t, err)
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

func TestCompilePlan_OptionPassThroughAndPartitioning(t *testing.T) {
	manifest := Manifest{
		Profile:     "valid_profile",
		RootMessage: "TelemetryEvent",
		Fields: map[string]FieldTag{
			"event_id":                       {Strategy: StrategyUUID},
			"group_instance":                 {Strategy: StrategyBijective, Codec: "pair_u32", ValidateDerivedJSON: "groupClass"},
			"group_class":                    {Strategy: StrategyDerived, DerivedFrom: "group_instance"},
			"locale":                         {Strategy: StrategyIgnored},
			"deleted":                        {Strategy: StrategyEnum, Mode: "presence_bit"},
			"labels":                         {Strategy: StrategyShreddedMap},
			"readings.metric_code":           {Strategy: StrategyBounded, FallbackJSON: "altCode"},
			"readings.numeric.value_primary": {Strategy: StrategyNumeric, Precision: "f32", Required: true},
		},
	}

	plan, err := CompilePlan(sampleTree(), manifest, newTestRegistry())
	require.NoError(t, err)

	require.Equal(t, "valid_profile", plan.Profile)
	require.Equal(t, "TelemetryEvent", plan.RootShortName)
	require.Equal(t, []string{"group_class"}, plan.DerivedPaths)
	require.Equal(t, []string{"locale"}, plan.IgnoredPaths)
	require.Equal(t, 6, len(plan.Columns))

	colMap := make(map[string]ColumnSpec, len(plan.Columns))
	for _, c := range plan.Columns {
		colMap[c.ProtoPath] = c
	}

	// Root column options
	require.Equal(t, "pair_u32", colMap["group_instance"].Options["codec"])
	require.Equal(t, "groupClass", colMap["group_instance"].Options["validate_derived_json"])
	require.Equal(t, "presence_bit", colMap["deleted"].Options["mode"])

	// Child column repeated metadata and options
	metricCol := colMap["readings.metric_code"]
	require.Equal(t, "readings", metricCol.RepeatedRoot)
	require.Equal(t, "readings", metricCol.RepeatedJSONKey)
	require.Equal(t, "", metricCol.SubtableBranch)
	require.Equal(t, "altCode", metricCol.Options["fallback_json"])

	valCol := colMap["readings.numeric.value_primary"]
	require.Equal(t, "readings", valCol.RepeatedRoot)
	require.Equal(t, "numeric", valCol.SubtableBranch)
	require.Equal(t, "numeric", valCol.SubtableJSONKey)
	require.Equal(t, "f32", valCol.Options["precision"])
	require.Equal(t, true, valCol.Options["required"])
}
