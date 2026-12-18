package codecs

import (
	"encoding/binary"
	"fmt"
	"regexp"
	"strconv"

	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/projection"
)

// PrefixPairU32 is a generic, parameterized bijective codec that packs a grammar-constrained
// two-integer string "<prefixA><intA><sep><intB>" into a single uint32 with (bitsA | bitsB == 32).
type PrefixPairU32 struct {
	name    string
	prefixA string
	sep     string
	bitsA   uint8
	bitsB   uint8
	maxA    uint64
	maxB    uint64
	maskB   uint32
	re      *regexp.Regexp
}

// NewPrefixPairU32 constructs and validates a parameterized 32-bit bijective pair codec.
func NewPrefixPairU32(name, prefixA, sep string, bitsA, bitsB uint8) (*PrefixPairU32, error) {
	if name == "" {
		return nil, fmt.Errorf("codec name must not be empty")
	}
	if bitsA == 0 || bitsB == 0 || bitsA+bitsB != 32 {
		return nil, fmt.Errorf("bitsA (%d) + bitsB (%d) must equal 32 with both > 0", bitsA, bitsB)
	}
	pat := fmt.Sprintf(`^%s(\d+)%s(\d+)$`, regexp.QuoteMeta(prefixA), regexp.QuoteMeta(sep))
	re, err := regexp.Compile(pat)
	if err != nil {
		return nil, fmt.Errorf("compile pattern %q: %w", pat, err)
	}
	return &PrefixPairU32{
		name:    name,
		prefixA: prefixA,
		sep:     sep,
		bitsA:   bitsA,
		bitsB:   bitsB,
		maxA:    uint64(1) << bitsA,
		maxB:    uint64(1) << bitsB,
		maskB:   (uint32(1) << bitsB) - 1,
		re:      re,
	}, nil
}

// Name returns the manifest codec identifier.
func (c *PrefixPairU32) Name() string { return c.name }

// Encode packs one "<prefixA><a_int><sep><b_int>" string into a bijective uint32.
// Empty strings encode to the 0 sentinel; if derivedPrefix is non-empty it must match "<prefixA><a_int>".
func (c *PrefixPairU32) Encode(raw string, derivedPrefix string) (uint32, error) {
	if raw == "" {
		return 0, nil
	}
	m := c.re.FindStringSubmatch(raw)
	if m == nil {
		return 0, fmt.Errorf("%s: invalid format %q", c.name, raw)
	}
	a, err := strconv.ParseUint(m[1], 10, 64)
	if err != nil || a >= c.maxA {
		return 0, fmt.Errorf("%s: upper value out of %d-bit bounds [0, %d): %q", c.name, c.bitsA, c.maxA, m[1])
	}
	b, err := strconv.ParseUint(m[2], 10, 64)
	if err != nil || b >= c.maxB {
		return 0, fmt.Errorf("%s: lower value out of %d-bit bounds [0, %d): %q", c.name, c.bitsB, c.maxB, m[2])
	}
	if derivedPrefix != "" && derivedPrefix != fmt.Sprintf("%s%d", c.prefixA, a) {
		return 0, fmt.Errorf("%s: derived prefix %q disagrees with %q", c.name, derivedPrefix, raw)
	}
	return (uint32(a) << c.bitsB) | uint32(b), nil
}

// Decode unpacks a bijective uint32 into (a, b).
func (c *PrefixPairU32) Decode(u uint32) (uint32, uint32) {
	return u >> c.bitsB, u & c.maskB
}

// EncodeColumn implements projection.BijectiveCodec.
func (c *PrefixPairU32) EncodeColumn(values []any, records []map[string]any, opts map[string]any) ([]byte, error) {
	validateKey, _ := opts["validate_derived_json"].(string)
	out := make([]byte, len(values)*4)
	for i, raw := range values {
		str, _ := raw.(string)
		var derived string
		if validateKey != "" && i < len(records) {
			derived, _ = records[i][validateKey].(string)
		}
		packed, err := c.Encode(str, derived)
		if err != nil {
			return nil, fmt.Errorf("row %d: %w", i, err)
		}
		if str != "" {
			a, b := c.Decode(packed)
			if fmt.Sprintf("%s%d%s%d", c.prefixA, a, c.sep, b) != str {
				return nil, fmt.Errorf("row %d %s round-trip mismatch for %q", i, c.name, str)
			}
		}
		binary.LittleEndian.PutUint32(out[i*4:(i+1)*4], packed)
	}
	return out, nil
}

// DecodeColumn implements projection.BijectiveCodec.
func (c *PrefixPairU32) DecodeColumn(buf []byte, offset int, n int) (projection.ColumnValue, int, error) {
	end := offset + n*4
	if end > len(buf) {
		return projection.ColumnValue{}, offset, fmt.Errorf("%s truncated: need %d bytes, have %d", c.name, n*4, len(buf)-offset)
	}
	arr := make([]uint32, n)
	for i := 0; i < n; i++ {
		arr[i] = binary.LittleEndian.Uint32(buf[offset+i*4 : offset+(i+1)*4])
	}
	return projection.ColumnValue{Strategy: projection.StrategyBijective, Uint32s: arr}, end, nil
}

// NewDefaultRegistry returns a BijectiveRegistry pre-loaded with standard PrefixPairU32 codecs.
func NewDefaultRegistry() *projection.BijectiveRegistry {
	reg := projection.NewRegistry()
	codePair, err := NewPrefixPairU32("code_pair_u32", "G", "-I", 20, 12)
	if err == nil {
		reg.Register(codePair)
	}
	pairU32, err := NewPrefixPairU32("pair_u32", "G", "-I", 20, 12)
	if err == nil {
		reg.Register(pairU32)
	}
	qgiU32, err := NewPrefixPairU32("qgi_u32", "QG", "-I", 20, 12)
	if err == nil {
		reg.Register(qgiU32)
	}
	return reg
}
