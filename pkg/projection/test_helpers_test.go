package projection

import (
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"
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
