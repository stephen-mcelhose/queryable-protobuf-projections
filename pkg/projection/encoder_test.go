package projection

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWireWriter_WriteStringTable(t *testing.T) {
	type testCase struct {
		name string
		strs []string
		want []byte
	}

	testCases := []testCase{
		{
			name: "MUST encode empty string table as 4-byte zero count",
			strs: nil,
			want: []byte{0, 0, 0, 0},
		},
		{
			name: "MUST encode count as u32 LE followed by u16 LE length-prefixed UTF-8 strings",
			strs: []string{"hi", ""},
			want: []byte{
				2, 0, 0, 0, // count = 2
				2, 0, 'h', 'i', // len=2, "hi"
				0, 0, // len=0, ""
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			w := newWireWriter(2)
			w.writeStringTable(tc.strs)
			require.Equal(t, tc.want, w.bytes())
		})
	}
}

func TestWireWriter_WriteBitmask(t *testing.T) {
	type testCase struct {
		name  string
		flags []bool
		want  []byte
	}

	testCases := []testCase{
		{
			name:  "MUST encode empty flags as zero bytes",
			flags: nil,
			want:  nil,
		},
		{
			name:  "MUST pack flags LSB-first within each byte",
			flags: []bool{true, false, true, false, false, false, false, true, true},
			want:  []byte{0b10000101, 0b00000001},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			w := newWireWriter(2)
			w.writeBitmask(tc.flags)
			require.Equal(t, tc.want, w.bytes())
		})
	}
}

func TestWireWriter_WriteDict(t *testing.T) {
	type testCase struct {
		name          string
		values        []any
		wantWidthFlag byte
		wantCount     uint32
		wantIDs       []uint32
	}

	distinct255 := make([]any, 255)
	want255IDs := make([]uint32, 255)
	for i := range distinct255 {
		distinct255[i] = fmt.Sprintf("v%03d", i)
		want255IDs[i] = uint32(i + 1)
	}

	testCases := []testCase{
		{
			name:          "MUST encode nil values as 0 sentinel and distinct values starting at 1 with u8 width",
			values:        []any{nil, "alpha", "beta", "alpha"},
			wantWidthFlag: 1,
			wantCount:     4,
			wantIDs:       []uint32{0, 1, 2, 1},
		},
		{
			name:          "MUST widen dict width flag from u8 to u16 when distinct vocab reaches 255",
			values:        distinct255,
			wantWidthFlag: 2,
			wantCount:     255,
			wantIDs:       want255IDs,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			w := newWireWriter(2)
			w.writeDict(tc.values)
			raw := w.bytes()

			require.GreaterOrEqual(t, len(raw), 5)
			require.Equal(t, tc.wantWidthFlag, raw[0])
			require.Equal(t, tc.wantCount, binary.LittleEndian.Uint32(raw[1:5]))

			r := newWireReader(raw)
			dc, err := r.readDictColumn()
			require.NoError(t, err)
			require.Equal(t, tc.wantWidthFlag, dc.Width)
			require.Equal(t, tc.wantIDs, dc.IDs)
		})
	}
}

func TestWireWriter_WriteNumeric(t *testing.T) {
	type testCase struct {
		name      string
		values    []any
		prec      string
		wantBytes []byte
		wantErr   string
	}

	f32Bytes := make([]byte, 4)
	binary.LittleEndian.PutUint32(f32Bytes, math.Float32bits(3.5))
	f64Bytes := make([]byte, 8)
	binary.LittleEndian.PutUint64(f64Bytes, math.Float64bits(12345.625))
	neg42 := int64(-42)
	i64Bytes := make([]byte, 8)
	binary.LittleEndian.PutUint64(i64Bytes, uint64(neg42))

	testCases := []testCase{
		{
			name:    "MUST error when numeric precision is unsupported",
			values:  []any{1.0},
			prec:    "f16",
			wantErr: "unsupported numeric precision",
		},
		{
			name:      "MUST encode f32 as IEEE-754 little-endian 4-byte float",
			values:    []any{3.5},
			prec:      "f32",
			wantBytes: f32Bytes,
		},
		{
			name:      "MUST encode f64 as IEEE-754 little-endian 8-byte float",
			values:    []any{12345.625},
			prec:      "f64",
			wantBytes: f64Bytes,
		},
		{
			name:      "MUST encode i64 as signed little-endian 8-byte integer",
			values:    []any{json.Number("-42")},
			prec:      "i64",
			wantBytes: i64Bytes,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			w := newWireWriter(2)
			err := w.writeNumeric(tc.values, tc.prec)
			if tc.wantErr != "" {
				require.Error(t, err)
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.wantBytes, w.bytes())
		})
	}
}

func TestWireWriter_WriteRowIDs(t *testing.T) {
	type testCase struct {
		name       string
		rowIDBytes uint8
		rows       []uint32
		want       []byte
	}

	testCases := []testCase{
		{
			name:       "MUST pack row IDs as u16 LE when rowIDBytes is 2",
			rowIDBytes: 2,
			rows:       []uint32{1, 258},
			want:       []byte{1, 0, 2, 1},
		},
		{
			name:       "MUST pack row IDs as u32 LE when rowIDBytes is 4",
			rowIDBytes: 4,
			rows:       []uint32{70000},
			want:       []byte{0x70, 0x11, 0x01, 0x00},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			w := newWireWriter(tc.rowIDBytes)
			w.writeRowIDs(tc.rows)
			require.Equal(t, tc.want, w.bytes())
		})
	}
}

func TestWireWriter_WriteShreddedMap(t *testing.T) {
	// 20 rows allows exercising all 4 shredded tiers in one corpus:
	// - "always": 20/20 rows same value -> ShredConstFull
	// - "masked": 1/20 rows same value  -> ShredConstMask
	// - "dense":  4/20 rows (cov=0.2 >= 0.1), 2 distinct -> ShredDenseDict
	// - "sparse": 1/20 is 1 distinct, so 2/20 rows (cov=0.1) won't be sparse;
	//   use 30 rows so 2/30 (cov=0.067 < 0.1) with 2 distinct -> ShredSparseCOO.
	values := make([]any, 30)
	for i := range values {
		m := map[string]any{"always": "prod"}
		if i == 0 {
			m["masked"] = "only-one"
			m["sparse"] = "s0"
		}
		if i == 1 {
			m["sparse"] = "s1"
		}
		if i < 6 {
			if i%2 == 0 {
				m["dense"] = "even"
			} else {
				m["dense"] = "odd"
			}
		}
		values[i] = m
	}

	type testCase struct {
		name     string
		key      string
		wantKind ShreddedKeyKind
	}

	w := newWireWriter(2)
	w.writeShreddedMap(values)
	r := newWireReader(w.bytes())
	r.rowIDBytes = 2
	got, err := r.readShreddedMap(len(values))
	require.NoError(t, err)
	require.Equal(t, 0, r.remaining())

	testCases := []testCase{
		{name: "MUST select ShredConstFull when 1 distinct value covers 100% of rows", key: "always", wantKind: ShredConstFull},
		{name: "MUST select ShredConstMask when 1 distinct value covers < 100% of rows", key: "masked", wantKind: ShredConstMask},
		{name: "MUST select ShredDenseDict when coverage >= 10% and distinct <= 254", key: "dense", wantKind: ShredDenseDict},
		{name: "MUST select ShredSparseCOO when coverage < 10% and distinct > 1", key: "sparse", wantKind: ShredSparseCOO},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			entry, ok := got[tc.key]
			require.True(t, ok, "missing key %q", tc.key)
			require.Equal(t, tc.wantKind, entry.Kind)
		})
	}
}

func TestExtractNested(t *testing.T) {
	type testCase struct {
		name         string
		obj          map[string]any
		path         []string
		fallbackLeaf string
		want         any
	}

	testCases := []testCase{
		{
			name: "MUST return nested value when full path exists",
			obj:  map[string]any{"a": map[string]any{"b": "ok"}},
			path: []string{"a", "b"},
			want: "ok",
		},
		{
			name:         "MUST fall back to fallbackLeaf when primary leaf key is absent",
			obj:          map[string]any{"a": map[string]any{"alt": 7}},
			path:         []string{"a", "primary"},
			fallbackLeaf: "alt",
			want:         7,
		},
		{
			name: "MUST return nil when intermediate node is missing or not a map",
			obj:  map[string]any{"a": "scalar"},
			path: []string{"a", "b"},
			want: nil,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, extractNested(tc.obj, tc.path, tc.fallbackLeaf))
		})
	}
}

func TestEncode_Errors(t *testing.T) {
	type testCase struct {
		name    string
		plan    CompiledPlan
		records []map[string]any
		reg     *BijectiveRegistry
		wantErr string
	}

	testCases := []testCase{
		{
			name: "MUST error when UUID column contains malformed UUID string",
			plan: CompiledPlan{
				Profile: "p", RootShortName: "R",
				Columns: []ColumnSpec{{ProtoPath: "id", JSONPath: []string{"id"}, Strategy: StrategyUUID}},
			},
			records: []map[string]any{{"id": "not-a-uuid"}},
			wantErr: "expected 32 hex chars",
		},
		{
			name: "MUST error when TIMESTAMP column contains invalid RFC3339 string",
			plan: CompiledPlan{
				Profile: "p", RootShortName: "R",
				Columns: []ColumnSpec{{ProtoPath: "ts", JSONPath: []string{"ts"}, Strategy: StrategyTimestamp}},
			},
			records: []map[string]any{{"ts": "2026-99-99"}},
			wantErr: "timestamp",
		},
		{
			name: "MUST error when BIJECTIVE codec is not registered",
			plan: CompiledPlan{
				Profile: "p", RootShortName: "R",
				Columns: []ColumnSpec{{
					ProtoPath: "g", JSONPath: []string{"g"}, Strategy: StrategyBijective,
					Options: map[string]any{"codec": "missing_codec"},
				}},
			},
			records: []map[string]any{{"g": "X"}},
			reg:     NewRegistry(),
			wantErr: "unknown bijective codec",
		},
		{
			name: "MUST error when NUMERIC column specifies unsupported precision",
			plan: CompiledPlan{
				Profile: "p", RootShortName: "R",
				Columns: []ColumnSpec{{
					ProtoPath: "v", JSONPath: []string{"v"}, Strategy: StrategyNumeric,
					Options: map[string]any{"precision": "decimal128"},
				}},
			},
			records: []map[string]any{{"v": 1.0}},
			wantErr: "unsupported numeric precision",
		},
		{
			name: "MUST error when column strategy is unsupported",
			plan: CompiledPlan{
				Profile: "p", RootShortName: "R",
				Columns: []ColumnSpec{{ProtoPath: "x", JSONPath: []string{"x"}, Strategy: EncodingStrategy("BOGUS")}},
			},
			records: []map[string]any{{"x": 1}},
			wantErr: "unsupported strategy",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Encode(tc.plan, tc.records, tc.reg)
			require.Error(t, err)
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

func TestEncode_WireHeaderContract(t *testing.T) {
	type testCase struct {
		name           string
		plan           CompiledPlan
		records        []map[string]any
		wantRowCount   uint32
		wantRowIDBytes byte
	}

	minPlan := CompiledPlan{
		Profile:       "hdr_profile",
		RootShortName: "TelemetryEvent",
		Columns: []ColumnSpec{
			{ProtoPath: "recorded_at", JSONPath: []string{"recordedAt"}, Strategy: StrategyTimestamp},
		},
	}

	testCases := []testCase{
		{
			name:           "MUST encode empty corpus with MagicQPP header, N=0, and 2-byte rowIDWidth",
			plan:           minPlan,
			records:        nil,
			wantRowCount:   0,
			wantRowIDBytes: 2,
		},
		{
			name:           "MUST encode non-empty corpus with MagicQPP header and valid JSON wireMeta",
			plan:           minPlan,
			records:        []map[string]any{{"recordedAt": ""}, {"recordedAt": "2026-03-06T00:00:00Z"}},
			wantRowCount:   2,
			wantRowIDBytes: 2,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := Encode(tc.plan, tc.records, nil)
			require.NoError(t, err)
			require.GreaterOrEqual(t, len(res.Blob), headerFixedSize)
			require.Equal(t, MagicQPP[:], res.Blob[:8])
			require.Equal(t, tc.wantRowCount, binary.LittleEndian.Uint32(res.Blob[8:12]))
			require.Equal(t, tc.wantRowIDBytes, res.Blob[12])

			metaLen := int(binary.LittleEndian.Uint32(res.Blob[13:headerFixedSize]))
			require.LessOrEqual(t, headerFixedSize+metaLen, len(res.Blob))
			var meta wireMeta
			require.NoError(t, json.Unmarshal(res.Blob[headerFixedSize:headerFixedSize+metaLen], &meta))
			require.Equal(t, "hdr_profile", meta.Profile)
			require.Equal(t, "TelemetryEvent", meta.Root)
		})
	}
}
