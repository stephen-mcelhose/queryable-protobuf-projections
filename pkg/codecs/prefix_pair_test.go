package codecs

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNewPrefixPairU32(t *testing.T) {
	type testCase struct {
		name    string
		cName   string
		bitsA   uint8
		bitsB   uint8
		wantErr bool
	}

	testCases := []testCase{
		{name: "MUST reject empty name", cName: "", bitsA: 20, bitsB: 12, wantErr: true},
		{name: "MUST reject bit widths not summing to 32", cName: "bad", bitsA: 16, bitsB: 10, wantErr: true},
		{name: "MUST reject zero bit width", cName: "bad", bitsA: 32, bitsB: 0, wantErr: true},
		{name: "MUST construct valid 20/12 split", cName: "code_pair_u32", bitsA: 20, bitsB: 12},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			c, err := NewPrefixPairU32(tc.cName, "G", "-I", tc.bitsA, tc.bitsB)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.cName, c.Name())
		})
	}
}

func TestPrefixPairU32_EncodeDecode(t *testing.T) {
	pair, err := NewPrefixPairU32("code_pair_u32", "G", "-I", 20, 12)
	require.NoError(t, err)

	type testCase struct {
		name          string
		raw           string
		derivedPrefix string
		want          uint32
		wantA         uint32
		wantB         uint32
		wantErr       bool
	}

	testCases := []testCase{
		{name: "MUST reject malformed format", raw: "BAD-FORMAT", wantErr: true},
		{name: "MUST reject upper value >= 2^20", raw: "G1048576-I1", wantErr: true},
		{name: "MUST reject lower value >= 2^12", raw: "G10-I4096", wantErr: true},
		{name: "MUST reject mismatched derived prefix", raw: "G12345-I7", derivedPrefix: "G99999", wantErr: true},
		{name: "MUST encode empty string to 0 sentinel", raw: "", want: 0, wantA: 0, wantB: 0},
		{name: "MUST bijectively pack and unpack 20/12 pair", raw: "G12345-I7", derivedPrefix: "G12345", want: (12345 << 12) | 7, wantA: 12345, wantB: 7},
		{name: "MUST pack max 20-bit and 12-bit bounds", raw: "G1048575-I4095", derivedPrefix: "G1048575", want: 0xFFFFFFFF, wantA: 1048575, wantB: 4095},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := pair.Encode(tc.raw, tc.derivedPrefix)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, got)

			gotA, gotB := pair.Decode(got)
			require.Equal(t, tc.wantA, gotA)
			require.Equal(t, tc.wantB, gotB)
		})
	}
}
