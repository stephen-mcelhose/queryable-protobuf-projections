package projection

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReadRecords(t *testing.T) {
	type testCase struct {
		name      string
		input     string
		jsonKey   string
		wantCount int
		wantFirst string
		wantErr   bool
	}

	testCases := []testCase{
		{
			name:      "MUST return nil on empty stream",
			input:     "   \n\t ",
			jsonKey:   "events",
			wantCount: 0,
		},
		{
			name:      "MUST parse wrapper object by jsonKey",
			input:     `{"events":[{"eventId":"a"},{"eventId":"b"}]}`,
			jsonKey:   "events",
			wantCount: 2,
			wantFirst: "a",
		},
		{
			name:      "MUST parse bare JSON array",
			input:     `[{"eventId":"x"},{"eventId":"y"},{"eventId":"z"}]`,
			jsonKey:   "events",
			wantCount: 3,
			wantFirst: "x",
		},
		{
			name:      "MUST parse multi-line JSONL stream",
			input:     "{\"eventId\":\"l1\"}\n\n{\"eventId\":\"l2\"}\n",
			jsonKey:   "events",
			wantCount: 2,
			wantFirst: "l1",
		},
		{
			name:      "MUST parse single-line JSONL object without jsonKey",
			input:     `{"eventId":"solo"}`,
			jsonKey:   "events",
			wantCount: 1,
			wantFirst: "solo",
		},
		{
			name:    "MUST error on invalid JSONL line",
			input:   "{\"eventId\":\"ok\"}\n{broken}\n",
			jsonKey: "events",
			wantErr: true,
		},
		{
			name:    "MUST error on unsupported leading token",
			input:   `12345`,
			jsonKey: "events",
			wantErr: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ReadRecords(strings.NewReader(tc.input), tc.jsonKey)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Len(t, got, tc.wantCount)
			if tc.wantCount > 0 {
				require.Equal(t, tc.wantFirst, got[0]["eventId"])
			}
		})
	}
}

func TestDecodeReader(t *testing.T) {
	tree := SchemaTree{
		RootShortName: "Rec",
		Fields:        []SchemaField{{Name: "code", JSONName: "code"}},
	}
	manifest := Manifest{
		Profile:     "stream_test",
		RootMessage: "Rec",
		Fields:      map[string]FieldTag{"code": {Strategy: StrategyBounded}},
	}
	plan, err := CompilePlan(tree, manifest, nil)
	require.NoError(t, err)

	enc, err := Encode(plan, []map[string]any{{"code": "A"}, {"code": "B"}}, nil)
	require.NoError(t, err)

	ds, err := DecodeReader(bytes.NewReader(enc.Blob), nil)
	require.NoError(t, err)
	require.Equal(t, "stream_test", ds.Profile)
	require.Equal(t, 2, ds.RowCount)
}
