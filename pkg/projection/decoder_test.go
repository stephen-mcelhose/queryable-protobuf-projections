package projection

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWireReader_ReadStringTable(t *testing.T) {
	type testCase struct {
		name    string
		buf     []byte
		want    []string
		wantErr string
	}

	testCases := []testCase{
		{
			name:    "MUST error when string table count is truncated",
			buf:     []byte{1, 0},
			wantErr: "string table count truncated",
		},
		{
			name:    "MUST error without OOM when string count exceeds remaining buffer capacity",
			buf:     []byte{0xFF, 0xFF, 0xFF, 0x7F, 0, 0},
			wantErr: "exceeds remaining buffer",
		},
		{
			name:    "MUST error when string entry length prefix is truncated",
			buf:     []byte{1, 0, 0, 0, 5},
			wantErr: "exceeds remaining buffer",
		},
		{
			name:    "MUST error when string entry body is truncated",
			buf:     []byte{1, 0, 0, 0, 5, 0, 'a', 'b'},
			wantErr: "string table body truncated",
		},
		{
			name: "MUST decode valid length-prefixed UTF-8 strings",
			buf:  []byte{2, 0, 0, 0, 2, 0, 'g', 'o', 0, 0},
			want: []string{"go", ""},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			r := newWireReader(tc.buf)
			got, err := r.readStringTable()
			if tc.wantErr != "" {
				require.Error(t, err)
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
			require.Equal(t, 0, r.remaining())
		})
	}
}

func TestWireReader_ReadDictColumn(t *testing.T) {
	type testCase struct {
		name    string
		buf     []byte
		wantErr string
	}

	testCases := []testCase{
		{
			name:    "MUST error when 5-byte dict header is truncated",
			buf:     []byte{1, 0, 0},
			wantErr: "dict header truncated",
		},
		{
			name:    "MUST error when dict width flag is not 1, 2, or 4",
			buf:     []byte{3, 1, 0, 0, 0, 0, 0, 0, 0, 0},
			wantErr: "invalid dict width flag 3",
		},
		{
			name:    "MUST error when dict ID payload is truncated",
			buf:     []byte{2, 2, 0, 0, 0, 0, 0, 0, 0, 1, 0},
			wantErr: "dict ids truncated",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			r := newWireReader(tc.buf)
			_, err := r.readDictColumn()
			require.Error(t, err)
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

func TestWireReader_ReadNumericColumn(t *testing.T) {
	type testCase struct {
		name    string
		buf     []byte
		n       int
		prec    string
		wantErr string
	}

	testCases := []testCase{
		{
			name:    "MUST error when f32 column is truncated",
			buf:     []byte{0, 0},
			n:       1,
			prec:    "f32",
			wantErr: "f32 column truncated",
		},
		{
			name:    "MUST error when f64 column is truncated",
			buf:     []byte{0, 0, 0, 0},
			n:       1,
			prec:    "f64",
			wantErr: "f64 column truncated",
		},
		{
			name:    "MUST error when i64 column is truncated",
			buf:     []byte{0, 0, 0, 0},
			n:       1,
			prec:    "i64",
			wantErr: "i64 column truncated",
		},
		{
			name:    "MUST error when numeric precision is unsupported",
			buf:     nil,
			n:       0,
			prec:    "u8",
			wantErr: "unsupported numeric precision",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			r := newWireReader(tc.buf)
			_, err := r.readNumericColumn(tc.n, tc.prec)
			require.Error(t, err)
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

func TestWireReader_ReadShreddedMapErrors(t *testing.T) {
	type testCase struct {
		name    string
		buf     []byte
		wantErr string
	}

	testCases := []testCase{
		{
			name:    "MUST error when shredded map key count is truncated",
			buf:     []byte{1, 0},
			wantErr: "shredded map count truncated",
		},
		{
			name:    "MUST error when shredded map tag byte is truncated",
			buf:     []byte{1, 0, 0, 0},
			wantErr: "shredded map tag truncated",
		},
		{
			name:    "MUST error when shredded map tag is unknown",
			buf:     []byte{1, 0, 0, 0, 99},
			wantErr: "unknown shredded map tag 99",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			r := newWireReader(tc.buf)
			r.rowIDBytes = 2
			_, err := r.readShreddedMap(1)
			require.Error(t, err)
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

func buildRawBlob(n uint32, rowIDBytes byte, metaJSON []byte, payload []byte) []byte {
	var b bytes.Buffer
	b.Write(MagicQPP[:])
	_ = binary.Write(&b, binary.LittleEndian, n)
	b.WriteByte(rowIDBytes)
	_ = binary.Write(&b, binary.LittleEndian, uint32(len(metaJSON)))
	b.Write(metaJSON)
	b.Write(payload)
	return b.Bytes()
}

func TestDecode_HeaderAndFramingErrors(t *testing.T) {
	validEmptyMeta, err := json.Marshal(wireMeta{Profile: "p", Root: "R"})
	require.NoError(t, err)

	unknownStratMeta, err := json.Marshal(wireMeta{
		Profile:  "p",
		Root:     "R",
		RootCols: []wireColMeta{{Path: "x", Strategy: "BOGUS"}},
	})
	require.NoError(t, err)

	missingCodecMeta, err := json.Marshal(wireMeta{
		Profile: "p",
		Root:    "R",
		RootCols: []wireColMeta{{
			Path: "g", Strategy: string(StrategyBijective), Options: map[string]any{"codec": "nope"},
		}},
	})
	require.NoError(t, err)

	truncMetaBlob := buildRawBlob(0, 2, []byte("{}"), nil)
	binary.LittleEndian.PutUint32(truncMetaBlob[13:headerFixedSize], 999)

	badMagicBlob := buildRawBlob(0, 2, validEmptyMeta, nil)
	copy(badMagicBlob[:4], "NOPE")

	type testCase struct {
		name    string
		blob    []byte
		wantErr string
	}

	testCases := []testCase{
		{
			name:    "MUST error when blob is shorter than 17-byte header",
			blob:    []byte("short"),
			wantErr: "blob too short",
		},
		{
			name:    "MUST error when magic bytes do not match MagicQPP",
			blob:    badMagicBlob,
			wantErr: "bad magic",
		},
		{
			name:    "MUST error when metadata length exceeds remaining blob bytes",
			blob:    truncMetaBlob,
			wantErr: "metadata truncated",
		},
		{
			name:    "MUST error when wire metadata JSON is malformed",
			blob:    buildRawBlob(0, 2, []byte("{not-json"), nil),
			wantErr: "unmarshal wire metadata",
		},
		{
			name:    "MUST error when trailing unconsumed bytes remain after decode",
			blob:    buildRawBlob(0, 2, validEmptyMeta, []byte{0xDE, 0xAD}),
			wantErr: "trailing bytes after decode",
		},
		{
			name:    "MUST error when wire metadata references an unsupported strategy",
			blob:    buildRawBlob(0, 2, unknownStratMeta, nil),
			wantErr: "unsupported wire strategy",
		},
		{
			name:    "MUST error when BIJECTIVE codec is missing from decode registry",
			blob:    buildRawBlob(0, 2, missingCodecMeta, nil),
			wantErr: "unknown bijective codec",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Decode(tc.blob, NewRegistry())
			require.Error(t, err)
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

func TestDecode_RoundTripAndUUIDIndex(t *testing.T) {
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

	id0 := "00a981f3-c647-43b9-a356-490d1d5ce7cc"
	id1 := "85907058-7d2c-48c1-be92-bd35cd228313"
	records := []map[string]any{
		{
			"eventId":       id0,
			"groupInstance": "G12345-I7",
			"groupClass":    "G12345",
			"labels":        map[string]any{"env": "prod", "k1": "v1"},
			"readings": []any{
				map[string]any{"metricCode": "TEMP_C", "numeric": map[string]any{"valuePrimary": 42.5}},
				map[string]any{"metricCode": "HUM_PCT", "numeric": map[string]any{}}, // missing required valuePrimary -> skipped
			},
		},
		{
			"eventId":       id1,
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
	require.Equal(t, id0, FormatUUID(ds.Columns["event_id"].UUIDs[0]))
	require.Equal(t, uint32((12345<<12)|7), ds.Columns["group_instance"].Uint32s[0])
	require.Equal(t, []bool{false, true}, ds.Columns["deleted"].Bools)
	require.Equal(t, ShredConstFull, ds.Columns["labels"].ShreddedMap["env"].Kind)
	require.Equal(t, ShredConstMask, ds.Columns["labels"].ShreddedMap["k1"].Kind)

	// MUST build O(1) UUIDIndex for root UUID columns on decode.
	u0, err := ParseUUID(id0)
	require.NoError(t, err)
	u1, err := ParseUUID(id1)
	require.NoError(t, err)
	require.Equal(t, 0, ds.Columns["event_id"].UUIDIndex[u0])
	require.Equal(t, 1, ds.Columns["event_id"].UUIDIndex[u1])

	numTbl := ds.Tables["readings:numeric"]
	require.Equal(t, 1, numTbl.Count)
	require.Equal(t, []uint32{0}, numTbl.RowIDs)
	require.InDelta(t, 42.5, numTbl.Columns["readings.numeric.value_primary"].Float32s[0], 1e-6)
}
