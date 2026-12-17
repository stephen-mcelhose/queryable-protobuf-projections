package projection

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Expr is a pure, schema-agnostic predicate node evaluated against a decoded Dataset.
type Expr interface {
	evalMask(ds *Dataset, mask []bool) error
	validate(ds *Dataset) error
}

// EvalResult holds matched row indices and pure evaluation latency.
type EvalResult struct {
	RowIndices    []int
	ElapsedMicros float64
}

// ValidateExpr checks that every column and child table referenced by expr exists in ds.
// Fails fast when a query references an IGNORED or unknown field.
func ValidateExpr(ds *Dataset, expr Expr) error {
	if ds == nil {
		return fmt.Errorf("dataset must not be nil")
	}
	if expr == nil {
		return nil
	}
	return expr.validate(ds)
}

// Eval validates and evaluates a QueryAST expression against ds, returning matched 0-based row indices.
func Eval(ds *Dataset, expr Expr) (EvalResult, error) {
	if ds == nil {
		return EvalResult{}, fmt.Errorf("dataset must not be nil")
	}
	if err := ValidateExpr(ds, expr); err != nil {
		return EvalResult{}, err
	}

	t0 := time.Now()
	mask := make([]bool, ds.RowCount)
	for i := range mask {
		mask[i] = true
	}
	if expr != nil {
		if err := expr.evalMask(ds, mask); err != nil {
			return EvalResult{}, err
		}
	}

	rows := make([]int, 0, 64)
	for i, keep := range mask {
		if keep {
			rows = append(rows, i)
		}
	}
	elapsed := float64(time.Since(t0).Nanoseconds()) / 1000.0
	return EvalResult{RowIndices: rows, ElapsedMicros: elapsed}, nil
}

// ExtractUUIDs resolves matched row indices into canonical lowercase UUID strings from idCol.
func ExtractUUIDs(ds *Dataset, idCol string, rows []int) ([]string, error) {
	col, ok := ds.Columns[idCol]
	if !ok {
		return nil, fmt.Errorf("id column %q is not present in projection profile %q", idCol, ds.Profile)
	}
	if col.Strategy != StrategyUUID {
		return nil, fmt.Errorf("id column %q has strategy %q (expected UUID)", idCol, col.Strategy)
	}
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = formatUUID(col.UUIDs[r])
	}
	return out, nil
}

// ConstExpr matches all rows (Match=true) or zero rows (Match=false).
type ConstExpr struct{ Match bool }

// MatchAll returns a predicate that matches every row.
func MatchAll() Expr { return ConstExpr{Match: true} }

// MatchNone returns a predicate that matches zero rows.
func MatchNone() Expr { return ConstExpr{Match: false} }

func (e ConstExpr) validate(_ *Dataset) error { return nil }

func (e ConstExpr) evalMask(_ *Dataset, mask []bool) error {
	if !e.Match {
		clear(mask)
	}
	return nil
}

// AndExpr intersects all child predicates into mask, short-circuiting if no rows survive.
type AndExpr struct{ Children []Expr }

func (e AndExpr) validate(ds *Dataset) error {
	for _, c := range e.Children {
		if c != nil {
			if err := c.validate(ds); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e AndExpr) evalMask(ds *Dataset, mask []bool) error {
	for _, c := range e.Children {
		if c == nil {
			continue
		}
		if err := c.evalMask(ds, mask); err != nil {
			return err
		}
	}
	return nil
}

// OrExpr unions all child predicates, then intersects with the incoming mask.
type OrExpr struct{ Children []Expr }

func (e OrExpr) validate(ds *Dataset) error {
	for _, c := range e.Children {
		if c != nil {
			if err := c.validate(ds); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e OrExpr) evalMask(ds *Dataset, mask []bool) error {
	if len(e.Children) == 0 {
		clear(mask)
		return nil
	}
	acc := make([]bool, len(mask))
	sub := make([]bool, len(mask))
	for _, c := range e.Children {
		if c == nil {
			continue
		}
		copy(sub, mask)
		if err := c.evalMask(ds, sub); err != nil {
			return err
		}
		for i, v := range sub {
			if v {
				acc[i] = true
			}
		}
	}
	for i := range mask {
		mask[i] = mask[i] && acc[i]
	}
	return nil
}

// NotExpr negates an inner predicate against the active rows in mask.
type NotExpr struct{ Inner Expr }

func (e NotExpr) validate(ds *Dataset) error {
	if e.Inner == nil {
		return nil
	}
	return e.Inner.validate(ds)
}

func (e NotExpr) evalMask(ds *Dataset, mask []bool) error {
	if e.Inner == nil {
		clear(mask)
		return nil
	}
	sub := make([]bool, len(mask))
	copy(sub, mask)
	if err := e.Inner.evalMask(ds, sub); err != nil {
		return err
	}
	for i := range mask {
		if sub[i] {
			mask[i] = false
		}
	}
	return nil
}

// ColInExpr matches rows where Column equals any string in Values.
// Supports UUID, BOUNDED, ENUM (dict or presence_bit), BIJECTIVE, TEXT_RESIDUAL, and NUMERIC.
type ColInExpr struct {
	Column string
	Values []string
}

func (e ColInExpr) validate(ds *Dataset) error {
	if _, ok := ds.Columns[e.Column]; !ok {
		return fmt.Errorf("field %q is not present in projection profile %q (ignored or unknown)", e.Column, ds.Profile)
	}
	return nil
}

func (e ColInExpr) evalMask(ds *Dataset, mask []bool) error {
	if len(e.Values) == 0 {
		clear(mask)
		return nil
	}
	col := ds.Columns[e.Column]
	switch col.Strategy {
	case StrategyUUID:
		return evalUUIDIn(col, e.Values, mask)
	case StrategyBounded:
		return evalDictIn(col.Dict, e.Values, mask)
	case StrategyEnum:
		if len(col.Bools) > 0 && col.Dict == nil {
			return evalBoolStringIn(col.Bools, e.Values, mask)
		}
		return evalDictIn(col.Dict, e.Values, mask)
	case StrategyBijective:
		return evalUint32In(col.Uint32s, e.Values, mask)
	case StrategyTextResidual:
		return evalTextIn(col.Strings, e.Values, mask)
	case StrategyNumeric:
		return evalNumericIn(col, e.Values, mask)
	default:
		return fmt.Errorf("column %q strategy %q does not support equality/IN", e.Column, col.Strategy)
	}
}

// BoolEqExpr matches rows where a boolean/presence_bit column equals Value.
type BoolEqExpr struct {
	Column string
	Value  bool
}

func (e BoolEqExpr) validate(ds *Dataset) error {
	col, ok := ds.Columns[e.Column]
	if !ok {
		return fmt.Errorf("field %q is not present in projection profile %q (ignored or unknown)", e.Column, ds.Profile)
	}
	if len(col.Bools) == 0 && ds.RowCount > 0 {
		return fmt.Errorf("field %q is not a boolean/presence_bit column", e.Column)
	}
	return nil
}

func (e BoolEqExpr) evalMask(ds *Dataset, mask []bool) error {
	bools := ds.Columns[e.Column].Bools
	for i := range mask {
		if mask[i] && bools[i] != e.Value {
			mask[i] = false
		}
	}
	return nil
}

// DictPartInExpr matches rows where splitting a dictionary string on Sep yields a part in Values.
// Part == 0 matches the prefix before Sep; Part == 1 matches the suffix after Sep.
type DictPartInExpr struct {
	Column string
	Sep    string
	Part   int
	Values []string
}

func (e DictPartInExpr) validate(ds *Dataset) error {
	col, ok := ds.Columns[e.Column]
	if !ok {
		return fmt.Errorf("field %q is not present in projection profile %q (ignored or unknown)", e.Column, ds.Profile)
	}
	if col.Strategy != StrategyBounded && col.Strategy != StrategyEnum {
		return fmt.Errorf("field %q strategy %q does not support dictionary part lookup", e.Column, col.Strategy)
	}
	return nil
}

func (e DictPartInExpr) evalMask(ds *Dataset, mask []bool) error {
	col := ds.Columns[e.Column]
	if col.Dict == nil {
		clear(mask)
		return nil
	}
	want := make(map[string]struct{}, len(e.Values))
	for _, v := range e.Values {
		want[v] = struct{}{}
	}
	validCodes := make(map[uint32]struct{})
	for idx, entry := range col.Dict.Rev {
		sepIdx := strings.Index(entry, e.Sep)
		if sepIdx < 0 {
			continue
		}
		var part string
		if e.Part == 0 {
			part = entry[:sepIdx]
		} else {
			part = entry[sepIdx+len(e.Sep):]
		}
		if _, ok := want[part]; ok {
			validCodes[uint32(idx+1)] = struct{}{}
		}
	}
	if len(validCodes) == 0 {
		clear(mask)
		return nil
	}
	ids := col.Dict.IDs
	for i := range mask {
		if mask[i] {
			if _, ok := validCodes[ids[i]]; !ok {
				mask[i] = false
			}
		}
	}
	return nil
}

// RangeExpr filters an int64 timestamp (microseconds) or uint32 bijective column by optional lower/upper bounds.
// For TIMESTAMP columns, 0 is treated as a null sentinel and excluded when any bound is active.
type RangeExpr struct {
	Column         string
	Lower          *int64
	LowerInclusive bool
	Upper          *int64
	UpperInclusive bool
}

func (e RangeExpr) validate(ds *Dataset) error {
	col, ok := ds.Columns[e.Column]
	if !ok {
		return fmt.Errorf("field %q is not present in projection profile %q (ignored or unknown)", e.Column, ds.Profile)
	}
	if col.Strategy != StrategyTimestamp && col.Strategy != StrategyBijective {
		return fmt.Errorf("field %q strategy %q does not support integer range", e.Column, col.Strategy)
	}
	return nil
}

func (e RangeExpr) evalMask(ds *Dataset, mask []bool) error {
	col := ds.Columns[e.Column]
	if col.Strategy == StrategyTimestamp {
		arr := col.Int64s
		for i := range mask {
			if !mask[i] {
				continue
			}
			v := arr[i]
			if v == 0 {
				mask[i] = false
				continue
			}
			if !inInt64Range(v, e.Lower, e.LowerInclusive, e.Upper, e.UpperInclusive) {
				mask[i] = false
			}
		}
		return nil
	}
	arr := col.Uint32s
	for i := range mask {
		if !mask[i] {
			continue
		}
		if !inInt64Range(int64(arr[i]), e.Lower, e.LowerInclusive, e.Upper, e.UpperInclusive) {
			mask[i] = false
		}
	}
	return nil
}

// FloatRangeExpr filters a NUMERIC column by optional lower/upper float64 bounds.
type FloatRangeExpr struct {
	Column         string
	Lower          *float64
	LowerInclusive bool
	Upper          *float64
	UpperInclusive bool
}

func (e FloatRangeExpr) validate(ds *Dataset) error {
	col, ok := ds.Columns[e.Column]
	if !ok {
		return fmt.Errorf("field %q is not present in projection profile %q (ignored or unknown)", e.Column, ds.Profile)
	}
	if col.Strategy != StrategyNumeric {
		return fmt.Errorf("field %q strategy %q does not support float range", e.Column, col.Strategy)
	}
	return nil
}

func (e FloatRangeExpr) evalMask(ds *Dataset, mask []bool) error {
	col := ds.Columns[e.Column]
	for i := range mask {
		if !mask[i] {
			continue
		}
		var v float64
		if len(col.Float64s) > 0 {
			v = col.Float64s[i]
		} else {
			v = float64(col.Float32s[i])
		}
		if !inFloat64Range(v, e.Lower, e.LowerInclusive, e.Upper, e.UpperInclusive) {
			mask[i] = false
		}
	}
	return nil
}

// MapHasKeyExpr matches rows where a SHREDDED_MAP column contains any key in Keys (OR semantics).
type MapHasKeyExpr struct {
	Column string
	Keys   []string
}

func (e MapHasKeyExpr) validate(ds *Dataset) error {
	col, ok := ds.Columns[e.Column]
	if !ok {
		return fmt.Errorf("field %q is not present in projection profile %q (ignored or unknown)", e.Column, ds.Profile)
	}
	if col.Strategy != StrategyShreddedMap {
		return fmt.Errorf("field %q strategy %q is not SHREDDED_MAP", e.Column, col.Strategy)
	}
	return nil
}

func (e MapHasKeyExpr) evalMask(ds *Dataset, mask []bool) error {
	smap := ds.Columns[e.Column].ShreddedMap
	hit := make([]bool, len(mask))
	for _, k := range e.Keys {
		entry, ok := smap[k]
		if !ok {
			continue
		}
		switch entry.Kind {
		case ShredConstFull:
			for i := range hit {
				hit[i] = true
			}
		case ShredConstMask:
			for i, b := range entry.Mask {
				if b {
					hit[i] = true
				}
			}
		case ShredDenseDict:
			for i, c := range entry.Dict.IDs {
				if c != 0 {
					hit[i] = true
				}
			}
		case ShredSparseCOO:
			for _, r := range entry.Rows {
				hit[r] = true
			}
		}
	}
	for i := range mask {
		mask[i] = mask[i] && hit[i]
	}
	return nil
}

// MapKVExpr matches rows where a SHREDDED_MAP column has Key == Value.
type MapKVExpr struct {
	Column string
	Key    string
	Value  string
}

func (e MapKVExpr) validate(ds *Dataset) error {
	col, ok := ds.Columns[e.Column]
	if !ok {
		return fmt.Errorf("field %q is not present in projection profile %q (ignored or unknown)", e.Column, ds.Profile)
	}
	if col.Strategy != StrategyShreddedMap {
		return fmt.Errorf("field %q strategy %q is not SHREDDED_MAP", e.Column, col.Strategy)
	}
	return nil
}

func (e MapKVExpr) evalMask(ds *Dataset, mask []bool) error {
	smap := ds.Columns[e.Column].ShreddedMap
	entry, ok := smap[e.Key]
	if !ok {
		clear(mask)
		return nil
	}
	switch entry.Kind {
	case ShredConstFull:
		if entry.ConstVal != e.Value {
			clear(mask)
		}
	case ShredConstMask:
		if entry.ConstVal != e.Value {
			clear(mask)
			return nil
		}
		for i := range mask {
			if mask[i] && !entry.Mask[i] {
				mask[i] = false
			}
		}
	case ShredDenseDict:
		code, ok := entry.Dict.Vocab[e.Value]
		if !ok {
			clear(mask)
			return nil
		}
		for i := range mask {
			if mask[i] && entry.Dict.IDs[i] != code {
				mask[i] = false
			}
		}
	case ShredSparseCOO:
		code, ok := entry.Dict.Vocab[e.Value]
		if !ok {
			clear(mask)
			return nil
		}
		hit := make([]bool, len(mask))
		for idx, r := range entry.Rows {
			if entry.Dict.IDs[idx] == code {
				hit[r] = true
			}
		}
		for i := range mask {
			mask[i] = mask[i] && hit[i]
		}
	}
	return nil
}

// ChildOp identifies the comparison operator for a single child-table column clause.
type ChildOp string

const (
	ChildOpEq         ChildOp = "EQ"
	ChildOpIn         ChildOp = "IN"
	ChildOpSubstr     ChildOp = "SUBSTR"
	ChildOpFloatRange ChildOp = "FLOAT_RANGE"
)

// ChildClause defines one column predicate inside a ChildMatchExpr.
type ChildClause struct {
	Column         string
	Op             ChildOp
	Values         []string
	Lower          *float64
	LowerInclusive bool
	Upper          *float64
	UpperInclusive bool
}

// ChildMatchExpr matches parent rows that have at least one child row in Table satisfying all Clauses.
type ChildMatchExpr struct {
	Table   string
	Clauses []ChildClause
}

func (e ChildMatchExpr) validate(ds *Dataset) error {
	tbl, ok := ds.Tables[e.Table]
	if !ok {
		return fmt.Errorf("child table %q is not present in projection profile %q (ignored or unknown)", e.Table, ds.Profile)
	}
	for _, cl := range e.Clauses {
		if _, ok := tbl.Columns[cl.Column]; !ok {
			return fmt.Errorf("child column %q is not present in table %q", cl.Column, e.Table)
		}
	}
	return nil
}

func (e ChildMatchExpr) evalMask(ds *Dataset, mask []bool) error {
	tbl := ds.Tables[e.Table]
	if tbl.Count == 0 {
		clear(mask)
		return nil
	}
	if len(e.Clauses) == 0 {
		hit := make([]bool, len(mask))
		for _, rid := range tbl.RowIDs {
			hit[rid] = true
		}
		for i := range mask {
			mask[i] = mask[i] && hit[i]
		}
		return nil
	}

	// Pre-resolve every clause once before scanning tbl.Count in a single fused pass.
	type compiledClause struct {
		col     ColumnValue
		op      ChildOp
		single  uint32
		hasOne  bool
		codeSet map[uint32]struct{}
		textSet map[string]struct{}
		numSet  map[float64]struct{}
		needle  string
		lower   *float64
		loInc   bool
		upper   *float64
		hiInc   bool
	}
	compiled := make([]compiledClause, 0, len(e.Clauses))
	for _, cl := range e.Clauses {
		col := tbl.Columns[cl.Column]
		cc := compiledClause{
			col: col, op: cl.Op,
			lower: cl.Lower, loInc: cl.LowerInclusive,
			upper: cl.Upper, hiInc: cl.UpperInclusive,
		}
		switch cl.Op {
		case ChildOpEq, ChildOpIn:
			switch col.Strategy {
			case StrategyBounded, StrategyEnum:
				if col.Dict == nil || len(cl.Values) == 0 {
					clear(mask)
					return nil
				}
				if len(cl.Values) == 1 {
					code, ok := col.Dict.Vocab[cl.Values[0]]
					if !ok {
						clear(mask)
						return nil
					}
					cc.single, cc.hasOne = code, true
				} else {
					cc.codeSet = make(map[uint32]struct{}, len(cl.Values))
					for _, v := range cl.Values {
						if code, ok := col.Dict.Vocab[v]; ok {
							cc.codeSet[code] = struct{}{}
						}
					}
					if len(cc.codeSet) == 0 {
						clear(mask)
						return nil
					}
				}
			case StrategyTextResidual:
				cc.textSet = make(map[string]struct{}, len(cl.Values))
				for _, v := range cl.Values {
					cc.textSet[v] = struct{}{}
				}
			case StrategyNumeric:
				cc.numSet = make(map[float64]struct{}, len(cl.Values))
				for _, v := range cl.Values {
					if f, err := strconv.ParseFloat(v, 64); err == nil {
						cc.numSet[f] = struct{}{}
					}
				}
				if len(cc.numSet) == 0 {
					clear(mask)
					return nil
				}
			default:
				return fmt.Errorf("child column %q strategy %q does not support %s", cl.Column, col.Strategy, cl.Op)
			}
		case ChildOpSubstr:
			if col.Strategy != StrategyTextResidual && col.Strategy != StrategyBounded {
				return fmt.Errorf("child column %q strategy %q does not support SUBSTR", cl.Column, col.Strategy)
			}
			if len(cl.Values) == 0 {
				clear(mask)
				return nil
			}
			cc.needle = strings.ToLower(cl.Values[0])
			if col.Strategy == StrategyBounded {
				if col.Dict == nil {
					clear(mask)
					return nil
				}
				cc.codeSet = make(map[uint32]struct{})
				for idx, s := range col.Dict.Rev {
					if strings.Contains(strings.ToLower(s), cc.needle) {
						cc.codeSet[uint32(idx+1)] = struct{}{}
					}
				}
				if len(cc.codeSet) == 0 {
					clear(mask)
					return nil
				}
			}
		case ChildOpFloatRange:
			if col.Strategy != StrategyNumeric {
				return fmt.Errorf("child column %q strategy %q does not support FLOAT_RANGE", cl.Column, col.Strategy)
			}
		default:
			return fmt.Errorf("unsupported child operator %q", cl.Op)
		}
		compiled = append(compiled, cc)
	}

	hit := make([]bool, len(mask))
	rowIDs := tbl.RowIDs
	for j := 0; j < tbl.Count; j++ {
		rid := rowIDs[j]
		if !mask[rid] || hit[rid] {
			continue
		}
		matched := true
		for k := range compiled {
			cc := &compiled[k]
			switch cc.op {
			case ChildOpEq, ChildOpIn:
				switch cc.col.Strategy {
				case StrategyBounded, StrategyEnum:
					id := cc.col.Dict.IDs[j]
					if cc.hasOne {
						if id != cc.single {
							matched = false
						}
					} else if _, ok := cc.codeSet[id]; !ok {
						matched = false
					}
				case StrategyTextResidual:
					if _, ok := cc.textSet[cc.col.Strings[j]]; !ok {
						matched = false
					}
				case StrategyNumeric:
					var v float64
					if len(cc.col.Float64s) > 0 {
						v = cc.col.Float64s[j]
					} else {
						v = float64(cc.col.Float32s[j])
					}
					if _, ok := cc.numSet[v]; !ok {
						matched = false
					}
				}
			case ChildOpSubstr:
				if cc.col.Strategy == StrategyTextResidual {
					if !strings.Contains(strings.ToLower(cc.col.Strings[j]), cc.needle) {
						matched = false
					}
				} else if _, ok := cc.codeSet[cc.col.Dict.IDs[j]]; !ok {
					matched = false
				}
			case ChildOpFloatRange:
				var v float64
				if len(cc.col.Float64s) > 0 {
					v = cc.col.Float64s[j]
				} else {
					v = float64(cc.col.Float32s[j])
				}
				if !inFloat64Range(v, cc.lower, cc.loInc, cc.upper, cc.hiInc) {
					matched = false
				}
			}
			if !matched {
				break
			}
		}
		if matched {
			hit[rid] = true
		}
	}
	copy(mask, hit)
	return nil
}

func evalUUIDIn(col ColumnValue, values []string, mask []bool) error {
	if col.UUIDIndex != nil {
		hits := make([]bool, len(mask))
		matched := false
		for _, s := range values {
			u, err := parseUUID(s)
			if err != nil {
				continue
			}
			if row, ok := col.UUIDIndex[u]; ok && mask[row] {
				hits[row] = true
				matched = true
			}
		}
		if !matched {
			clear(mask)
			return nil
		}
		copy(mask, hits)
		return nil
	}
	want := make(map[[16]byte]struct{}, len(values))
	for _, s := range values {
		u, err := parseUUID(s)
		if err != nil {
			continue
		}
		want[u] = struct{}{}
	}
	if len(want) == 0 {
		clear(mask)
		return nil
	}
	for i := range mask {
		if mask[i] {
			if _, ok := want[col.UUIDs[i]]; !ok {
				mask[i] = false
			}
		}
	}
	return nil
}

func evalDictIn(dc *DictColumn, values []string, mask []bool) error {
	if dc == nil {
		clear(mask)
		return nil
	}
	if len(values) == 1 {
		code, ok := dc.Vocab[values[0]]
		if !ok {
			clear(mask)
			return nil
		}
		ids := dc.IDs
		for i := range mask {
			if mask[i] && ids[i] != code {
				mask[i] = false
			}
		}
		return nil
	}
	if len(values) <= 8 {
		var codes [8]uint32
		n := 0
		for _, v := range values {
			if code, ok := dc.Vocab[v]; ok {
				codes[n] = code
				n++
			}
		}
		if n == 0 {
			clear(mask)
			return nil
		}
		ids := dc.IDs
		for i := range mask {
			if !mask[i] {
				continue
			}
			id := ids[i]
			found := false
			for j := 0; j < n; j++ {
				if id == codes[j] {
					found = true
					break
				}
			}
			if !found {
				mask[i] = false
			}
		}
		return nil
	}
	validCodes := make(map[uint32]struct{}, len(values))
	for _, v := range values {
		if code, ok := dc.Vocab[v]; ok {
			validCodes[code] = struct{}{}
		}
	}
	if len(validCodes) == 0 {
		clear(mask)
		return nil
	}
	ids := dc.IDs
	for i := range mask {
		if mask[i] {
			if _, ok := validCodes[ids[i]]; !ok {
				mask[i] = false
			}
		}
	}
	return nil
}

func evalBoolStringIn(bools []bool, values []string, mask []bool) error {
	var wantTrue, wantFalse bool
	for _, v := range values {
		switch strings.ToLower(v) {
		case "true", "1":
			wantTrue = true
		case "false", "0":
			wantFalse = true
		}
	}
	if !wantTrue && !wantFalse {
		clear(mask)
		return nil
	}
	if wantTrue && wantFalse {
		return nil
	}
	target := wantTrue
	for i := range mask {
		if mask[i] && bools[i] != target {
			mask[i] = false
		}
	}
	return nil
}

func evalUint32In(arr []uint32, values []string, mask []bool) error {
	want := make(map[uint32]struct{}, len(values))
	for _, v := range values {
		u, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			continue
		}
		want[uint32(u)] = struct{}{}
	}
	if len(want) == 0 {
		clear(mask)
		return nil
	}
	for i := range mask {
		if mask[i] {
			if _, ok := want[arr[i]]; !ok {
				mask[i] = false
			}
		}
	}
	return nil
}

func evalTextIn(arr []string, values []string, mask []bool) error {
	want := make(map[string]struct{}, len(values))
	for _, v := range values {
		want[v] = struct{}{}
	}
	for i := range mask {
		if mask[i] {
			if _, ok := want[arr[i]]; !ok {
				mask[i] = false
			}
		}
	}
	return nil
}

func evalNumericIn(col ColumnValue, values []string, mask []bool) error {
	want := make(map[float64]struct{}, len(values))
	for _, v := range values {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			continue
		}
		want[f] = struct{}{}
	}
	if len(want) == 0 {
		clear(mask)
		return nil
	}
	for i := range mask {
		if !mask[i] {
			continue
		}
		var v float64
		if len(col.Float64s) > 0 {
			v = col.Float64s[i]
		} else {
			v = float64(col.Float32s[i])
		}
		if _, ok := want[v]; !ok {
			mask[i] = false
		}
	}
	return nil
}

func inInt64Range(v int64, lo *int64, loInc bool, hi *int64, hiInc bool) bool {
	if lo != nil {
		if loInc && v < *lo {
			return false
		}
		if !loInc && v <= *lo {
			return false
		}
	}
	if hi != nil {
		if hiInc && v > *hi {
			return false
		}
		if !hiInc && v >= *hi {
			return false
		}
	}
	return true
}

func inFloat64Range(v float64, lo *float64, loInc bool, hi *float64, hiInc bool) bool {
	if lo != nil {
		if loInc && v < *lo {
			return false
		}
		if !loInc && v <= *lo {
			return false
		}
	}
	if hi != nil {
		if hiInc && v > *hi {
			return false
		}
		if !hiInc && v >= *hi {
			return false
		}
	}
	return true
}
