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
		return ErrNilDataset
	}
	if expr == nil {
		return nil
	}
	return expr.validate(ds)
}

// Eval validates and evaluates a QueryAST expression against ds, returning matched 0-based row indices.
func Eval(ds *Dataset, expr Expr) (EvalResult, error) {
	if ds == nil {
		return EvalResult{}, ErrNilDataset
	}
	if err := ValidateExpr(ds, expr); err != nil {
		return EvalResult{}, err
	}
	exec := newQueryExecutor(ds)
	return exec.execute(expr)
}

type queryExecutor struct {
	ds   *Dataset
	mask []bool
}

func newQueryExecutor(ds *Dataset) *queryExecutor {
	mask := make([]bool, ds.RowCount)
	for i := range mask {
		mask[i] = true
	}
	return &queryExecutor{ds: ds, mask: mask}
}

func (qe *queryExecutor) execute(expr Expr) (EvalResult, error) {
	t0 := time.Now()
	if expr != nil {
		if err := expr.evalMask(qe.ds, qe.mask); err != nil {
			return EvalResult{}, err
		}
	}
	rows := make([]int, 0, 64)
	for i, keep := range qe.mask {
		if keep {
			rows = append(rows, i)
		}
	}
	elapsed := float64(time.Since(t0).Nanoseconds()) / 1000.0
	return EvalResult{RowIndices: rows, ElapsedMicros: elapsed}, nil
}

// ExtractUUIDs resolves matched row indices into canonical lowercase UUID strings from idCol.
func ExtractUUIDs(ds *Dataset, idCol string, rows []int) ([]string, error) {
	if ds == nil {
		return nil, ErrNilDataset
	}
	col, ok := ds.Columns[idCol]
	if !ok {
		return nil, fmt.Errorf("%w: id column %q is not present in projection profile %q", ErrFieldUnresolved, idCol, ds.Profile)
	}
	if col.Strategy != StrategyUUID {
		return nil, fmt.Errorf("%w: id column %q has strategy %q (expected UUID)", ErrIncompatibleStrategy, idCol, col.Strategy)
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

// OrExpr evaluates each branch against the full candidate set and unions surviving rows into mask.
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
	union := make([]bool, len(mask))
	for _, c := range e.Children {
		if c == nil {
			continue
		}
		branch := make([]bool, len(mask))
		for i, v := range mask {
			branch[i] = v
		}
		if err := c.evalMask(ds, branch); err != nil {
			return err
		}
		for i, v := range branch {
			if v {
				union[i] = true
			}
		}
	}
	intersectMask(mask, union)
	return nil
}

// NotExpr inverts the inner predicate within the current surviving mask.
type NotExpr struct{ Inner Expr }

func (e NotExpr) validate(ds *Dataset) error {
	if e.Inner == nil {
		return nil
	}
	return e.Inner.validate(ds)
}

func (e NotExpr) evalMask(ds *Dataset, mask []bool) error {
	if e.Inner == nil {
		return nil
	}
	innerMask := make([]bool, len(mask))
	for i := range innerMask {
		innerMask[i] = true
	}
	if err := e.Inner.evalMask(ds, innerMask); err != nil {
		return err
	}
	for i := range mask {
		if mask[i] && innerMask[i] {
			mask[i] = false
		}
	}
	return nil
}

// ColInExpr filters a single root column for membership in Values.
type ColInExpr struct {
	Column string
	Values []string
}

func (e ColInExpr) validate(ds *Dataset) error {
	col, ok := ds.Columns[e.Column]
	if !ok {
		return fmt.Errorf("%w: field %q is not present in projection profile %q", ErrFieldUnresolved, e.Column, ds.Profile)
	}
	switch col.Strategy {
	case StrategyDict, StrategyBounded, StrategyEnum, StrategyUUID, StrategyBijective:
		return nil
	default:
		return fmt.Errorf("%w: field %q has strategy %q; IN filter only supported on DICT, ENUM, UUID, and BIJECTIVE", ErrIncompatibleStrategy, e.Column, col.Strategy)
	}
}

func (e ColInExpr) evalMask(ds *Dataset, mask []bool) error {
	col := ds.Columns[e.Column]
	switch col.Strategy {
	case StrategyDict, StrategyBounded, StrategyEnum:
		evalDictIn(col.Dict, e.Values, mask)
	case StrategyUUID:
		evalUUIDIn(col, e.Values, mask)
	case StrategyBijective:
		evalBijectiveIn(col, e.Values, mask)
	}
	return nil
}

func evalDictIn(dc *DictColumn, values []string, mask []bool) {
	if dc == nil {
		clear(mask)
		return
	}
	if len(values) == 1 {
		evalDictSingleVal(dc, values[0], mask)
		return
	}
	evalDictMultiVal(dc, values, mask)
}

func evalDictSingleVal(dc *DictColumn, val string, mask []bool) {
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

func evalDictMultiVal(dc *DictColumn, values []string, mask []bool) {
	codes := make(map[uint32]struct{}, len(values))
	for _, v := range values {
		if c, ok := dc.Vocab[v]; ok {
			codes[c] = struct{}{}
		}
	}
	if len(codes) == 0 {
		clear(mask)
		return
	}
	for i := range mask {
		if mask[i] {
			if _, ok := codes[dc.IDs[i]]; !ok {
				mask[i] = false
			}
		}
	}
}

func evalUUIDIn(col ColumnValue, values []string, mask []bool) {
	if len(col.UUIDIndex) > 0 {
		evalUUIDInIndexed(col, values, mask)
		return
	}
	evalUUIDInScan(col, values, mask)
}

func evalUUIDInIndexed(col ColumnValue, values []string, mask []bool) {
	hit := make([]bool, len(mask))
	for _, v := range values {
		u, err := parseUUID(v)
		if err != nil {
			continue
		}
		if row, ok := col.UUIDIndex[u]; ok {
			hit[row] = true
		}
	}
	intersectMask(mask, hit)
}

func evalUUIDInScan(col ColumnValue, values []string, mask []bool) {
	target := make(map[[16]byte]struct{}, len(values))
	for _, v := range values {
		if u, err := parseUUID(v); err == nil {
			target[u] = struct{}{}
		}
	}
	for i := range mask {
		if mask[i] {
			if _, ok := target[col.UUIDs[i]]; !ok {
				mask[i] = false
			}
		}
	}
}

func evalBijectiveIn(col ColumnValue, values []string, mask []bool) {
	targets := make(map[uint32]struct{}, len(values))
	for _, v := range values {
		if n, err := strconv.ParseUint(v, 10, 32); err == nil {
			targets[uint32(n)] = struct{}{}
		}
	}
	for i := range mask {
		if mask[i] {
			if _, ok := targets[col.Uint32s[i]]; !ok {
				mask[i] = false
			}
		}
	}
}

// DictPartInExpr extracts a substring from a dictionary column, splits by Sep, and checks part index Part.
type DictPartInExpr struct {
	Column string
	Sep    string
	Part   int
	Values []string
}

func (e DictPartInExpr) validate(ds *Dataset) error {
	col, ok := ds.Columns[e.Column]
	if !ok {
		return fmt.Errorf("%w: field %q is not present in projection profile %q", ErrFieldUnresolved, e.Column, ds.Profile)
	}
	if col.Strategy != StrategyDict && col.Strategy != StrategyBounded && col.Strategy != StrategyEnum {
		return fmt.Errorf("%w: field %q strategy %q is not DICT/ENUM", ErrIncompatibleStrategy, e.Column, col.Strategy)
	}
	return nil
}

func (e DictPartInExpr) evalMask(ds *Dataset, mask []bool) error {
	col := ds.Columns[e.Column]
	if col.Dict == nil {
		clear(mask)
		return nil
	}
	valSet := make(map[string]struct{}, len(e.Values))
	for _, v := range e.Values {
		valSet[v] = struct{}{}
	}
	matchingCodes := make(map[uint32]struct{})
	for str, code := range col.Dict.Vocab {
		parts := strings.Split(str, e.Sep)
		if e.Part < len(parts) {
			if _, ok := valSet[parts[e.Part]]; ok {
				matchingCodes[code] = struct{}{}
			}
		}
	}
	if len(matchingCodes) == 0 {
		clear(mask)
		return nil
	}
	for i := range mask {
		if mask[i] {
			if _, ok := matchingCodes[col.Dict.IDs[i]]; !ok {
				mask[i] = false
			}
		}
	}
	return nil
}

// BoolEqExpr matches ENUM mode=presence_bit or boolean-encoded columns against Value.
type BoolEqExpr struct {
	Column string
	Value  bool
}

func (e BoolEqExpr) validate(ds *Dataset) error {
	col, ok := ds.Columns[e.Column]
	if !ok {
		return fmt.Errorf("%w: field %q is not present in projection profile %q", ErrFieldUnresolved, e.Column, ds.Profile)
	}
	if len(col.Bools) == 0 {
		return fmt.Errorf("%w: field %q does not contain presence_bit / boolean data", ErrIncompatibleStrategy, e.Column)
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

// RangeExpr checks Lower <= val <= Upper over numeric/timestamp columns.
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
		return fmt.Errorf("%w: field %q is not present in projection profile %q", ErrFieldUnresolved, e.Column, ds.Profile)
	}
	if col.Strategy != StrategyTimestamp && col.Strategy != StrategyNumeric {
		return fmt.Errorf("%w: field %q strategy %q does not support RangeExpr", ErrIncompatibleStrategy, e.Column, col.Strategy)
	}
	return nil
}

func (e RangeExpr) evalMask(ds *Dataset, mask []bool) error {
	col := ds.Columns[e.Column]
	switch col.Strategy {
	case StrategyTimestamp:
		e.evalTimestampRange(col.Int64s, mask)
	case StrategyNumeric:
		e.evalNumericRange(col, mask)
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
		return fmt.Errorf("%w: field %q is not present in projection profile %q", ErrFieldUnresolved, e.Column, ds.Profile)
	}
	if col.Strategy != StrategyNumeric {
		return fmt.Errorf("%w: field %q strategy %q does not support float range", ErrIncompatibleStrategy, e.Column, col.Strategy)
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
		} else if len(col.Float32s) > 0 {
			v = float64(col.Float32s[i])
		} else {
			v = float64(col.Int64s[i])
		}
		if !isChildFloatLowerSatisfied(v, e.Lower, e.LowerInclusive) || !isChildFloatUpperSatisfied(v, e.Upper, e.UpperInclusive) {
			mask[i] = false
		}
	}
	return nil
}

func (e RangeExpr) evalTimestampRange(vals []int64, mask []bool) {
	for i := range mask {
		if !mask[i] {
			continue
		}
		v := vals[i]
		if v == 0 {
			mask[i] = false
			continue
		}
		if !isLowerSatisfied(v, e.Lower, e.LowerInclusive) || !isUpperSatisfied(v, e.Upper, e.UpperInclusive) {
			mask[i] = false
		}
	}
}

func (e RangeExpr) evalNumericRange(col ColumnValue, mask []bool) {
	for i := range mask {
		if !mask[i] {
			continue
		}
		var f float64
		switch {
		case len(col.Float32s) > 0:
			f = float64(col.Float32s[i])
		case len(col.Float64s) > 0:
			f = col.Float64s[i]
		case len(col.Int64s) > 0:
			f = float64(col.Int64s[i])
		}
		if !isFloatLowerSatisfied(f, e.Lower, e.LowerInclusive) || !isFloatUpperSatisfied(f, e.Upper, e.UpperInclusive) {
			mask[i] = false
		}
	}
}

func isLowerSatisfied(v int64, lower *int64, inc bool) bool {
	if lower == nil {
		return true
	}
	if inc {
		return v >= *lower
	}
	return v > *lower
}

func isUpperSatisfied(v int64, upper *int64, inc bool) bool {
	if upper == nil {
		return true
	}
	if inc {
		return v <= *upper
	}
	return v < *upper
}

func isFloatLowerSatisfied(f float64, lower *int64, inc bool) bool {
	if lower == nil {
		return true
	}
	if inc {
		return f >= float64(*lower)
	}
	return f > float64(*lower)
}

func isFloatUpperSatisfied(f float64, upper *int64, inc bool) bool {
	if upper == nil {
		return true
	}
	if inc {
		return f <= float64(*upper)
	}
	return f < float64(*upper)
}

// MapHasKeyExpr checks that a SHREDDED_MAP column contains at least one of Keys.
type MapHasKeyExpr struct {
	Column string
	Keys   []string
}

func (e MapHasKeyExpr) validate(ds *Dataset) error {
	col, ok := ds.Columns[e.Column]
	if !ok {
		return fmt.Errorf("%w: field %q is not present in projection profile %q", ErrFieldUnresolved, e.Column, ds.Profile)
	}
	if col.Strategy != StrategyShreddedMap {
		return fmt.Errorf("%w: field %q strategy %q is not SHREDDED_MAP", ErrIncompatibleStrategy, e.Column, col.Strategy)
	}
	return nil
}

func (e MapHasKeyExpr) evalMask(ds *Dataset, mask []bool) error {
	sm := ds.Columns[e.Column].ShreddedMap
	unionHit := make([]bool, len(mask))
	for _, k := range e.Keys {
		entry, ok := sm[k]
		if !ok {
			continue
		}
		evalShreddedKeyPresence(entry, unionHit)
	}
	intersectMask(mask, unionHit)
	return nil
}

func evalShreddedKeyPresence(entry ShreddedKey, unionHit []bool) {
	switch entry.Kind {
	case ShredConstFull:
		for i := range unionHit {
			unionHit[i] = true
		}
	case ShredConstMask:
		for i, v := range entry.Mask {
			if v {
				unionHit[i] = true
			}
		}
	case ShredDenseDict:
		for i, id := range entry.Dict.IDs {
			if id != 0 {
				unionHit[i] = true
			}
		}
	case ShredSparseCOO:
		for _, r := range entry.Rows {
			unionHit[r] = true
		}
	}
}

// MapKVExpr checks that a SHREDDED_MAP column contains key Key with exact value Value.
type MapKVExpr struct {
	Column string
	Key    string
	Value  string
}

func (e MapKVExpr) validate(ds *Dataset) error {
	col, ok := ds.Columns[e.Column]
	if !ok {
		return fmt.Errorf("%w: field %q is not present in projection profile %q", ErrFieldUnresolved, e.Column, ds.Profile)
	}
	if col.Strategy != StrategyShreddedMap {
		return fmt.Errorf("%w: field %q strategy %q is not SHREDDED_MAP", ErrIncompatibleStrategy, e.Column, col.Strategy)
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
		return fmt.Errorf("%w: child table %q is not present in projection profile %q", ErrTableUnresolved, e.Table, ds.Profile)
	}
	for _, cl := range e.Clauses {
		if _, ok := tbl.Columns[cl.Column]; !ok {
			return fmt.Errorf("%w: child column %q is not present in table %q", ErrFieldUnresolved, cl.Column, e.Table)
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
	compiled, allMatch := compileChildClauses(&tbl, e.Clauses)
	if !allMatch {
		clear(mask)
		return nil
	}
	activeParents := countActiveParents(mask)
	if activeParents == 0 {
		return nil
	}
	hit := evaluateChildRows(&tbl, compiled, mask)
	intersectMask(mask, hit)
	return nil
}

func countActiveParents(mask []bool) int {
	active := 0
	for _, v := range mask {
		if v {
			active++
		}
	}
	return active
}

func evaluateChildRows(tbl *ChildTable, compiled []compiledChildClause, mask []bool) []bool {
	hit := make([]bool, len(mask))
	for cIdx := 0; cIdx < tbl.Count; cIdx++ {
		pRow := int(tbl.RowIDs[cIdx])
		if !mask[pRow] || hit[pRow] {
			continue
		}
		if matchAllChildClauses(compiled, cIdx) {
			hit[pRow] = true
		}
	}
	return hit
}

func matchAllChildClauses(compiled []compiledChildClause, cIdx int) bool {
	for i := range compiled {
		if !evalOneChildClause(&compiled[i], cIdx) {
			return false
		}
	}
	return true
}

func compileChildClauses(tbl *ChildTable, clauses []ChildClause) ([]compiledChildClause, bool) {
	compiled := make([]compiledChildClause, 0, len(clauses))
	for _, cl := range clauses {
		col := tbl.Columns[cl.Column]
		c := compiledChildClause{
			col:   col,
			op:    cl.Op,
			lower: cl.Lower, loInc: cl.LowerInclusive,
			upper: cl.Upper, hiInc: cl.UpperInclusive,
		}
		if !compileClauseValues(&c, col, cl) {
			return nil, false
		}
		compiled = append(compiled, c)
	}
	return compiled, true
}

func compileClauseValues(c *compiledChildClause, col ColumnValue, cl ChildClause) bool {
	switch cl.Op {
	case ChildOpEq, ChildOpIn:
		return compileEqInClause(c, col, cl.Values)
	case ChildOpSubstr:
		if len(cl.Values) > 0 {
			c.needle = strings.ToLower(cl.Values[0])
		}
		return true
	default:
		return true
	}
}

func compileEqInClause(c *compiledChildClause, col ColumnValue, vals []string) bool {
	if col.Dict != nil {
		return compileDictCodes(c, col.Dict, vals)
	}
	if len(col.Strings) > 0 {
		c.textSet = make(map[string]struct{}, len(vals))
		for _, v := range vals {
			c.textSet[v] = struct{}{}
		}
		return true
	}
	if len(col.Float32s) > 0 || len(col.Float64s) > 0 {
		c.numSet = make(map[float64]struct{}, len(vals))
		for _, v := range vals {
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				c.numSet[f] = struct{}{}
			}
		}
		return len(c.numSet) > 0
	}
	return true
}

func compileDictCodes(c *compiledChildClause, dc *DictColumn, vals []string) bool {
	if len(vals) == 1 {
		code, ok := dc.Vocab[vals[0]]
		if !ok {
			return false
		}
		c.single = code
		c.hasOne = true
		return true
	}
	c.codeSet = make(map[uint32]struct{}, len(vals))
	for _, v := range vals {
		if code, ok := dc.Vocab[v]; ok {
			c.codeSet[code] = struct{}{}
		}
	}
	return len(c.codeSet) > 0
}

func evalOneChildClause(c *compiledChildClause, cIdx int) bool {
	switch c.op {
	case ChildOpEq, ChildOpIn:
		return evalChildEqIn(c, cIdx)
	case ChildOpSubstr:
		return evalChildSubstr(c, cIdx)
	case ChildOpFloatRange:
		return evalChildFloatRange(c, cIdx)
	default:
		return true
	}
}

func evalChildEqIn(c *compiledChildClause, cIdx int) bool {
	if c.col.Dict != nil {
		id := c.col.Dict.IDs[cIdx]
		if c.hasOne {
			return id == c.single
		}
		_, ok := c.codeSet[id]
		return ok
	}
	if len(c.col.Strings) > 0 {
		_, ok := c.textSet[c.col.Strings[cIdx]]
		return ok
	}
	if len(c.col.Float32s) > 0 {
		_, ok := c.numSet[float64(c.col.Float32s[cIdx])]
		return ok
	}
	return true
}

func evalChildSubstr(c *compiledChildClause, cIdx int) bool {
	if len(c.col.Strings) <= cIdx {
		return false
	}
	return strings.Contains(strings.ToLower(c.col.Strings[cIdx]), c.needle)
}

func evalChildFloatRange(c *compiledChildClause, cIdx int) bool {
	var f float64
	if len(c.col.Float32s) > 0 {
		f = float64(c.col.Float32s[cIdx])
	} else if len(c.col.Float64s) > 0 {
		f = c.col.Float64s[cIdx]
	} else {
		return false
	}
	if !isChildFloatLowerSatisfied(f, c.lower, c.loInc) {
		return false
	}
	return isChildFloatUpperSatisfied(f, c.upper, c.hiInc)
}

func isChildFloatLowerSatisfied(f float64, lower *float64, inc bool) bool {
	if lower == nil {
		return true
	}
	if inc {
		return f >= *lower
	}
	return f > *lower
}

func isChildFloatUpperSatisfied(f float64, upper *float64, inc bool) bool {
	if upper == nil {
		return true
	}
	if inc {
		return f <= *upper
	}
	return f < *upper
}

func intersectMask(dst, src []bool) {
	for i := range dst {
		if dst[i] && !src[i] {
			dst[i] = false
		}
	}
}
