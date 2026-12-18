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
	validCodes := matchDictPartCodes(col.Dict.Rev, e.Sep, e.Part, e.Values)
	if len(validCodes) == 0 {
		clear(mask)
		return nil
	}
	filterMaskByCodeSet(col.Dict.IDs, validCodes, mask)
	return nil
}

func matchDictPartCodes(rev []string, sep string, part int, values []string) map[uint32]struct{} {
	want := make(map[string]struct{}, len(values))
	for _, v := range values {
		want[v] = struct{}{}
	}
	valid := make(map[uint32]struct{})
	for idx, entry := range rev {
		p, ok := splitDictPart(entry, sep, part)
		if !ok {
			continue
		}
		if _, match := want[p]; match {
			valid[uint32(idx+1)] = struct{}{}
		}
	}
	return valid
}

func splitDictPart(entry, sep string, part int) (string, bool) {
	sepIdx := strings.Index(entry, sep)
	if sepIdx < 0 {
		return "", false
	}
	if part == 0 {
		return entry[:sepIdx], true
	}
	return entry[sepIdx+len(sep):], true
}

func filterMaskByCodeSet(ids []uint32, valid map[uint32]struct{}, mask []bool) {
	for i := range mask {
		if !mask[i] {
			continue
		}
		if _, ok := valid[ids[i]]; !ok {
			mask[i] = false
		}
	}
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
		e.evalTimestampRange(col.Int64s, mask)
		return nil
	}
	e.evalUint32Range(col.Uint32s, mask)
	return nil
}

func (e RangeExpr) evalTimestampRange(arr []int64, mask []bool) {
	for i := range mask {
		if !mask[i] {
			continue
		}
		v := arr[i]
		if v == 0 || !inInt64Range(v, e.Lower, e.LowerInclusive, e.Upper, e.UpperInclusive) {
			mask[i] = false
		}
	}
}

func (e RangeExpr) evalUint32Range(arr []uint32, mask []bool) {
	for i := range mask {
		if !mask[i] {
			continue
		}
		if !inInt64Range(int64(arr[i]), e.Lower, e.LowerInclusive, e.Upper, e.UpperInclusive) {
			mask[i] = false
		}
	}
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
		if entry, ok := smap[k]; ok {
			markShreddedKeyPresent(entry, hit)
		}
	}
	intersectMask(mask, hit)
	return nil
}

func markShreddedKeyPresent(entry ShreddedKey, hit []bool) {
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

func intersectMask(mask, hit []bool) {
	for i := range mask {
		mask[i] = mask[i] && hit[i]
	}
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
	entry, ok := ds.Columns[e.Column].ShreddedMap[e.Key]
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
		evalShreddedConstMask(entry, e.Value, mask)
	case ShredDenseDict:
		evalShreddedDenseKV(&entry.Dict, e.Value, mask)
	case ShredSparseCOO:
		evalShreddedSparseKV(entry, e.Value, mask)
	}
	return nil
}

func evalShreddedConstMask(entry ShreddedKey, val string, mask []bool) {
	if entry.ConstVal != val {
		clear(mask)
		return
	}
	intersectMask(mask, entry.Mask)
}

func evalShreddedDenseKV(dc *DictColumn, val string, mask []bool) {
	code, ok := dc.Vocab[val]
	if !ok {
		clear(mask)
		return
	}
	for i := range mask {
		if mask[i] && dc.IDs[i] != code {
			mask[i] = false
		}
	}
}

func evalShreddedSparseKV(entry ShreddedKey, val string, mask []bool) {
	code, ok := entry.Dict.Vocab[val]
	if !ok {
		clear(mask)
		return
	}
	hit := make([]bool, len(mask))
	for idx, r := range entry.Rows {
		if entry.Dict.IDs[idx] == code {
			hit[r] = true
		}
	}
	intersectMask(mask, hit)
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

type compiledChildClause struct {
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

func (e ChildMatchExpr) evalMask(ds *Dataset, mask []bool) error {
	tbl := ds.Tables[e.Table]
	if tbl.Count == 0 {
		clear(mask)
		return nil
	}
	if len(e.Clauses) == 0 {
		markAllChildParents(tbl.RowIDs, mask)
		return nil
	}
	compiled, ok, err := compileChildClauses(&tbl, e.Clauses)
	if err != nil {
		return err
	}
	if !ok {
		clear(mask)
		return nil
	}
	evalCompiledChildClauses(&tbl, compiled, mask)
	return nil
}

func markAllChildParents(rowIDs []uint32, mask []bool) {
	hit := make([]bool, len(mask))
	for _, rid := range rowIDs {
		hit[rid] = true
	}
	intersectMask(mask, hit)
}

func compileChildClauses(tbl *ChildTable, clauses []ChildClause) ([]compiledChildClause, bool, error) {
	compiled := make([]compiledChildClause, 0, len(clauses))
	for _, cl := range clauses {
		cc, ok, err := compileChildClause(tbl.Columns[cl.Column], cl)
		if err != nil || !ok {
			return nil, false, err
		}
		compiled = append(compiled, cc)
	}
	return compiled, true, nil
}

func compileChildClause(col ColumnValue, cl ChildClause) (compiledChildClause, bool, error) {
	cc := compiledChildClause{
		col: col, op: cl.Op,
		lower: cl.Lower, loInc: cl.LowerInclusive,
		upper: cl.Upper, hiInc: cl.UpperInclusive,
	}
	switch cl.Op {
	case ChildOpEq, ChildOpIn:
		return compileChildEqIn(cc, cl)
	case ChildOpSubstr:
		return compileChildSubstr(cc, cl)
	case ChildOpFloatRange:
		if col.Strategy != StrategyNumeric {
			return cc, false, fmt.Errorf("child column %q strategy %q does not support FLOAT_RANGE", cl.Column, col.Strategy)
		}
		return cc, true, nil
	default:
		return cc, false, fmt.Errorf("unsupported child operator %q", cl.Op)
	}
}

func compileChildEqIn(cc compiledChildClause, cl ChildClause) (compiledChildClause, bool, error) {
	switch cc.col.Strategy {
	case StrategyBounded, StrategyEnum:
		return compileChildDictIn(cc, cl.Values)
	case StrategyTextResidual:
		cc.textSet = make(map[string]struct{}, len(cl.Values))
		for _, v := range cl.Values {
			cc.textSet[v] = struct{}{}
		}
		return cc, true, nil
	case StrategyNumeric:
		cc.numSet = parseFloatSet(cl.Values)
		return cc, len(cc.numSet) > 0, nil
	default:
		return cc, false, fmt.Errorf("child column %q strategy %q does not support %s", cl.Column, cc.col.Strategy, cl.Op)
	}
}

func compileChildDictIn(cc compiledChildClause, values []string) (compiledChildClause, bool, error) {
	if cc.col.Dict == nil || len(values) == 0 {
		return cc, false, nil
	}
	if len(values) == 1 {
		code, ok := cc.col.Dict.Vocab[values[0]]
		if !ok {
			return cc, false, nil
		}
		cc.single, cc.hasOne = code, true
		return cc, true, nil
	}
	cc.codeSet = resolveDictCodes(cc.col.Dict.Vocab, values)
	return cc, len(cc.codeSet) > 0, nil
}

func compileChildSubstr(cc compiledChildClause, cl ChildClause) (compiledChildClause, bool, error) {
	if cc.col.Strategy != StrategyTextResidual && cc.col.Strategy != StrategyBounded {
		return cc, false, fmt.Errorf("child column %q strategy %q does not support SUBSTR", cl.Column, cc.col.Strategy)
	}
	if len(cl.Values) == 0 {
		return cc, false, nil
	}
	cc.needle = strings.ToLower(cl.Values[0])
	if cc.col.Strategy == StrategyBounded {
		if cc.col.Dict == nil {
			return cc, false, nil
		}
		cc.codeSet = matchDictSubstrCodes(cc.col.Dict.Rev, cc.needle)
		return cc, len(cc.codeSet) > 0, nil
	}
	return cc, true, nil
}

func resolveDictCodes(vocab map[string]uint32, values []string) map[uint32]struct{} {
	codes := make(map[uint32]struct{}, len(values))
	for _, v := range values {
		if code, ok := vocab[v]; ok {
			codes[code] = struct{}{}
		}
	}
	return codes
}

func parseFloatSet(values []string) map[float64]struct{} {
	out := make(map[float64]struct{}, len(values))
	for _, v := range values {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			out[f] = struct{}{}
		}
	}
	return out
}

func matchDictSubstrCodes(rev []string, needle string) map[uint32]struct{} {
	codes := make(map[uint32]struct{})
	for idx, s := range rev {
		if strings.Contains(strings.ToLower(s), needle) {
			codes[uint32(idx+1)] = struct{}{}
		}
	}
	return codes
}

func evalCompiledChildClauses(tbl *ChildTable, compiled []compiledChildClause, mask []bool) {
	hit := make([]bool, len(mask))
	for j := 0; j < tbl.Count; j++ {
		rid := tbl.RowIDs[j]
		if !mask[rid] || hit[rid] {
			continue
		}
		if childRowMatchesAll(compiled, j) {
			hit[rid] = true
		}
	}
	copy(mask, hit)
}

func childRowMatchesAll(compiled []compiledChildClause, row int) bool {
	for k := range compiled {
		if !compiled[k].matchesRow(row) {
			return false
		}
	}
	return true
}

func (cc *compiledChildClause) matchesRow(j int) bool {
	switch cc.op {
	case ChildOpEq, ChildOpIn:
		return cc.matchesEqIn(j)
	case ChildOpSubstr:
		return cc.matchesSubstr(j)
	case ChildOpFloatRange:
		return inFloat64Range(colFloatAt(cc.col, j), cc.lower, cc.loInc, cc.upper, cc.hiInc)
	default:
		return false
	}
}

func (cc *compiledChildClause) matchesEqIn(j int) bool {
	switch cc.col.Strategy {
	case StrategyBounded, StrategyEnum:
		id := cc.col.Dict.IDs[j]
		if cc.hasOne {
			return id == cc.single
		}
		_, ok := cc.codeSet[id]
		return ok
	case StrategyTextResidual:
		_, ok := cc.textSet[cc.col.Strings[j]]
		return ok
	case StrategyNumeric:
		_, ok := cc.numSet[colFloatAt(cc.col, j)]
		return ok
	default:
		return false
	}
}

func (cc *compiledChildClause) matchesSubstr(j int) bool {
	if cc.col.Strategy == StrategyTextResidual {
		return strings.Contains(strings.ToLower(cc.col.Strings[j]), cc.needle)
	}
	_, ok := cc.codeSet[cc.col.Dict.IDs[j]]
	return ok
}

func colFloatAt(col ColumnValue, j int) float64 {
	if len(col.Float64s) > 0 {
		return col.Float64s[j]
	}
	return float64(col.Float32s[j])
}

func evalUUIDIn(col ColumnValue, values []string, mask []bool) error {
	if col.UUIDIndex != nil {
		evalUUIDIndexed(col.UUIDIndex, values, mask)
		return nil
	}
	evalUUIDScan(col.UUIDs, values, mask)
	return nil
}

func evalUUIDIndexed(idx map[[16]byte]int, values []string, mask []bool) {
	hits := make([]bool, len(mask))
	matched := false
	for _, s := range values {
		u, err := parseUUID(s)
		if err != nil {
			continue
		}
		if row, ok := idx[u]; ok && mask[row] {
			hits[row] = true
			matched = true
		}
	}
	if !matched {
		clear(mask)
		return
	}
	copy(mask, hits)
}

func evalUUIDScan(uuids [][16]byte, values []string, mask []bool) {
	want := make(map[[16]byte]struct{}, len(values))
	for _, s := range values {
		if u, err := parseUUID(s); err == nil {
			want[u] = struct{}{}
		}
	}
	if len(want) == 0 {
		clear(mask)
		return
	}
	for i := range mask {
		if !mask[i] {
			continue
		}
		if _, ok := want[uuids[i]]; !ok {
			mask[i] = false
		}
	}
}

func evalDictIn(dc *DictColumn, values []string, mask []bool) error {
	if dc == nil {
		clear(mask)
		return nil
	}
	if len(values) == 1 {
		evalDictSingle(dc, values[0], mask)
		return nil
	}
	if len(values) <= 8 {
		evalDictSmall(dc, values, mask)
		return nil
	}
	valid := resolveDictCodes(dc.Vocab, values)
	if len(valid) == 0 {
		clear(mask)
		return nil
	}
	filterMaskByCodeSet(dc.IDs, valid, mask)
	return nil
}

func evalDictSingle(dc *DictColumn, val string, mask []bool) {
	code, ok := dc.Vocab[val]
	if !ok {
		clear(mask)
		return
	}
	for i := range mask {
		if mask[i] && dc.IDs[i] != code {
			mask[i] = false
		}
	}
}

func evalDictSmall(dc *DictColumn, values []string, mask []bool) {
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
		return
	}
	for i := range mask {
		if mask[i] && !containsUint32(codes[:n], dc.IDs[i]) {
			mask[i] = false
		}
	}
}

func containsUint32(slice []uint32, target uint32) bool {
	for _, v := range slice {
		if v == target {
			return true
		}
	}
	return false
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
