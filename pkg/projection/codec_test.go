package projection

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEncodeDecodeRoundTrip(t *testing.T) {
	reg := newTestRegistry()
	manifest := Manifest{
		Profile:     "test_roundtrip",
		RootMessage: "TelemetryEvent",
		Fields: map[string]FieldTag{
			"event_id":                       {Strategy: StrategyUUID},
			"group_instance":                 {Strategy: StrategyBijective, Codec: "pair_u32", ValidateDerivedJSON: "groupClass"},
			"group_class":                    {Strategy: StrategyDerived, DerivedFrom: "group_instance"},
			"locale":                         {Strategy: StrategyIgnored},
			"deleted":                        {Strategy: StrategyEnum, Mode: "presence_bit"},
			"labels":                         {Strategy: StrategyShreddedMap},
			"readings.metric_code":           {Strategy: StrategyBounded},
			"readings.numeric.value_primary": {Strategy: StrategyNumeric, Precision: "f32", Required: true},
		},
	}
	plan, err := CompilePlan(sampleTree(), manifest, reg)
	require.NoError(t, err)

	records := []map[string]any{
		{
			"eventId":       "00a981f3-c647-43b9-a356-490d1d5ce7cc",
			"groupInstance": "G12345-I7",
			"groupClass":    "G12345",
			"labels":        map[string]any{"env": "prod", "k1": "v1"},
			"readings": []any{
				map[string]any{"metricCode": "TEMP_C", "numeric": map[string]any{"valuePrimary": 42.5}},
				map[string]any{"metricCode": "HUM_PCT", "numeric": map[string]any{}}, // missing required valuePrimary -> skipped
			},
		},
		{
			"eventId":       "85907058-7d2c-48c1-be92-bd35cd228313",
			"groupInstance": "G2036-I1",
			"groupClass":    "G2036",
			"deleted":       map[string]any{"userId": "u1"},
			"labels":        map[string]any{"env": "prod"},
			"readings":      []any{},
		},
	}

	enc, err := Encode(plan, records, reg)
	require.NoError(t, err)
	require.NotEmpty(t, enc.Blob)

	ds, err := Decode(enc.Blob, reg)
	require.NoError(t, err)
	require.Equal(t, 2, ds.RowCount)
	require.Equal(t, "test_roundtrip", ds.Profile)
	require.Equal(t, "00a981f3-c647-43b9-a356-490d1d5ce7cc", FormatUUID(ds.Columns["event_id"].UUIDs[0]))
	require.Equal(t, uint32((12345<<12)|7), ds.Columns["group_instance"].Uint32s[0])
	require.Equal(t, []bool{false, true}, ds.Columns["deleted"].Bools)
	require.Equal(t, ShredConstFull, ds.Columns["labels"].ShreddedMap["env"].Kind)
	require.Equal(t, ShredConstMask, ds.Columns["labels"].ShreddedMap["k1"].Kind)

	numTbl := ds.Tables["readings:numeric"]
	require.Equal(t, 1, numTbl.Count)
	require.Equal(t, []uint32{0}, numTbl.RowIDs)
	require.InDelta(t, 42.5, numTbl.Columns["readings.numeric.value_primary"].Float32s[0], 1e-6)
}
