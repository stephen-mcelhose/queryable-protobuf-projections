package projection

import (
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// stubPairCodec is a minimal pure-test BijectiveCodec ("G<a>-I<b>" -> uint32)
// keeping internal/projection tests decoupled from internal/codecs.
type stubPairCodec struct{}

func (stubPairCodec) Name() string { return "pair_u32" }

func (stubPairCodec) EncodeColumn(values []any, records []map[string]any, opts map[string]any) ([]byte, error) {
	validateKey, _ := opts["validate_derived_json"].(string)
	out := make([]byte, len(values)*4)
	for i, raw := range values {
		str, _ := raw.(string)
		if str == "" {
			continue
		}
		parts := strings.Split(strings.TrimPrefix(str, "G"), "-I")
		if len(parts) != 2 {
			return nil, fmt.Errorf("bad pair %q", str)
		}
		a, err := strconv.ParseUint(parts[0], 10, 32)
		if err != nil {
			return nil, err
		}
		b, err := strconv.ParseUint(parts[1], 10, 32)
		if err != nil {
			return nil, err
		}
		if validateKey != "" && i < len(records) {
			if derived, _ := records[i][validateKey].(string); derived != "" && derived != fmt.Sprintf("G%d", a) {
				return nil, fmt.Errorf("derived mismatch %q vs %q", derived, str)
			}
		}
		binary.LittleEndian.PutUint32(out[i*4:(i+1)*4], (uint32(a)<<12)|uint32(b))
	}
	return out, nil
}

func (stubPairCodec) DecodeColumn(buf []byte, offset int, n int) (ColumnValue, int, error) {
	end := offset + n*4
	if end > len(buf) {
		return ColumnValue{}, offset, fmt.Errorf("truncated pair_u32")
	}
	arr := make([]uint32, n)
	for i := 0; i < n; i++ {
		arr[i] = binary.LittleEndian.Uint32(buf[offset+i*4 : offset+(i+1)*4])
	}
	return ColumnValue{Strategy: StrategyBijective, Uint32s: arr}, end, nil
}

func newTestRegistry() *BijectiveRegistry {
	reg := NewRegistry()
	reg.Register(stubPairCodec{})
	return reg
}

func sampleTree() SchemaTree {
	return SchemaTree{
		RootShortName: "TelemetryEvent",
		Fields: []SchemaField{
			{Name: "event_id", JSONName: "eventId"},
			{Name: "group_instance", JSONName: "groupInstance"},
			{Name: "group_class", JSONName: "groupClass"},
			{Name: "locale", JSONName: "locale"},
			{
				Name:      "deleted",
				JSONName:  "deleted",
				IsMessage: true,
				Children: []SchemaField{
					{Name: "user_id", JSONName: "userId"},
				},
			},
			{Name: "labels", JSONName: "labels", IsMessage: true, IsMap: true},
			{
				Name:       "readings",
				JSONName:   "readings",
				IsMessage:  true,
				IsRepeated: true,
				Children: []SchemaField{
					{Name: "metric_code", JSONName: "metricCode"},
					{
						Name:      "numeric",
						JSONName:  "numeric",
						IsMessage: true,
						Children: []SchemaField{
							{Name: "value_primary", JSONName: "valuePrimary"},
						},
					},
				},
			},
		},
	}
}

func TestCompilePlan(t *testing.T) {
	type testCase struct {
		name           string
		manifest       Manifest
		wantActiveCols int
		wantErrContain string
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
			name:           "MUST fail closed when a proto field lacks an explicit strategy",
			manifest:       withMutation(func(f map[string]FieldTag) { delete(f, "locale") }),
			wantErrContain: "locale",
		},
		{
			name: "MUST fail closed on ENCODING_UNSPECIFIED",
			manifest: withMutation(func(f map[string]FieldTag) {
				f["locale"] = FieldTag{Strategy: StrategyUnspecified}
			}),
			wantErrContain: "ENCODING_UNSPECIFIED",
		},
		{
			name: "MUST fail closed on unknown BIJECTIVE codec",
			manifest: withMutation(func(f map[string]FieldTag) {
				f["group_instance"] = FieldTag{Strategy: StrategyBijective, Codec: "missing"}
			}),
			wantErrContain: "missing",
		},
		{
			name: "MUST fail closed on stale unknown manifest path",
			manifest: withMutation(func(f map[string]FieldTag) {
				f["does_not_exist"] = FieldTag{Strategy: StrategyIgnored}
			}),
			wantErrContain: "does_not_exist",
		},
		{
			name: "MUST fail closed when map field uses non-SHREDDED_MAP strategy",
			manifest: withMutation(func(f map[string]FieldTag) {
				f["labels"] = FieldTag{Strategy: StrategyBounded}
			}),
			wantErrContain: "SHREDDED_MAP",
		},
		{
			name:           "MUST compile valid fail-closed manifest with repeated subtable branch",
			manifest:       withMutation(func(map[string]FieldTag) {}),
			wantActiveCols: 6,
		},
	}

	reg := newTestRegistry()
	tree := sampleTree()

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := CompilePlan(tree, tc.manifest, reg)
			if tc.wantErrContain != "" {
				require.Error(t, err)
				require.Contains(t, err.Error(), tc.wantErrContain)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.wantActiveCols, len(plan.Columns))
			require.Equal(t, []string{"group_class"}, plan.DerivedPaths)
			require.Equal(t, []string{"locale"}, plan.IgnoredPaths)
		})
	}
}
