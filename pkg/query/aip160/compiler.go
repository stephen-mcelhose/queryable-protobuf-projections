package aip160

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/projection"
)

type predicateCompiler struct {
	ds *projection.Dataset
}

func newPredicateCompiler(ds *projection.Dataset) *predicateCompiler {
	return &predicateCompiler{ds: ds}
}

// Compile maps an AIP-160 field path, comparison operator, and value token to a validated projection.Expr.
func (c *predicateCompiler) Compile(field string, op string, valTok token) (projection.Expr, error) {
	if expr, ok, err := c.tryRootColumn(field, op, valTok); ok || err != nil {
		return expr, err
	}
	if expr, ok, err := c.tryShreddedMapKey(field, op, valTok); ok || err != nil {
		return expr, err
	}
	if expr, ok, err := c.tryChildTableColumn(field, op, valTok); ok || err != nil {
		return expr, err
	}
	return nil, fmt.Errorf("%w: field %q is not present in projection profile %q", projection.ErrFieldUnresolved, field, c.ds.Profile)
}

func (c *predicateCompiler) tryRootColumn(field, op string, valTok token) (projection.Expr, bool, error) {
	col, ok := c.ds.Columns[field]
	if !ok {
		return nil, false, nil
	}
	expr, err := compileRootColumnPredicate(field, col, op, valTok)
	return expr, true, err
}

func (c *predicateCompiler) tryShreddedMapKey(field, op string, valTok token) (projection.Expr, bool, error) {
	dot := strings.IndexByte(field, '.')
	if dot <= 0 {
		return nil, false, nil
	}
	prefix := field[:dot]
	key := field[dot+1:]
	col, ok := c.ds.Columns[prefix]
	if !ok || col.Strategy != projection.StrategyShreddedMap {
		return nil, false, nil
	}
	expr, err := compileMapKeyPredicate(prefix, key, op, valTok)
	return expr, true, err
}

func (c *predicateCompiler) tryChildTableColumn(field, op string, valTok token) (projection.Expr, bool, error) {
	for tblName, tbl := range c.ds.Tables {
		if col, ok := tbl.Columns[field]; ok {
			expr, err := compileChildTablePredicate(tblName, field, col, op, valTok)
			return expr, true, err
		}
	}
	return nil, false, nil
}

func compileRootColumnPredicate(field string, col projection.ColumnValue, op string, valTok token) (projection.Expr, error) {
	switch col.Strategy {
	case projection.StrategyShreddedMap:
		return compileMapHasKey(field, op, valTok.val)
	case projection.StrategyTimestamp:
		return compileTimestampPredicate(field, op, valTok.val)
	case projection.StrategyNumeric:
		return compileNumericPredicate(field, op, valTok.val)
	case projection.StrategyEnum:
		return compileEnumPredicate(field, col, op, valTok.val)
	default:
		return compileEquality(field, op, valTok.val)
	}
}

func compileMapHasKey(field, op, key string) (projection.Expr, error) {
	if op != ":" {
		return nil, fmt.Errorf("%w: shredded map field %q requires ':' operator (got %q)", ErrUnsupportedOperator, field, op)
	}
	return projection.MapHasKeyExpr{Column: field, Keys: []string{key}}, nil
}

func compileTimestampPredicate(field, op, raw string) (projection.Expr, error) {
	us, err := projection.ParseISO8601Micros(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: field %q invalid timestamp %q: %w", ErrInvalidLiteral, field, raw, err)
	}
	return compileTimestampRange(field, op, us)
}

func compileNumericPredicate(field, op, raw string) (projection.Expr, error) {
	f, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return nil, fmt.Errorf("%w: field %q invalid number %q: %w", ErrInvalidLiteral, field, raw, err)
	}
	return compileNumericRange(field, op, f)
}

func compileEnumPredicate(field string, col projection.ColumnValue, op, raw string) (projection.Expr, error) {
	if len(col.Bools) > 0 && col.Dict == nil {
		return compileBoolPredicate(field, op, raw)
	}
	return compileEquality(field, op, raw)
}

func compileMapKeyPredicate(mapCol string, key string, op string, valTok token) (projection.Expr, error) {
	switch op {
	case ":":
		if valTok.kind == tokStar {
			return projection.MapHasKeyExpr{Column: mapCol, Keys: []string{key}}, nil
		}
		return projection.MapKVExpr{Column: mapCol, Key: key, Value: valTok.val}, nil
	case "=":
		return projection.MapKVExpr{Column: mapCol, Key: key, Value: valTok.val}, nil
	case "!=":
		return projection.NotExpr{Inner: projection.MapKVExpr{Column: mapCol, Key: key, Value: valTok.val}}, nil
	default:
		return nil, fmt.Errorf("%w: map key %q.%q does not support operator %q", ErrUnsupportedOperator, mapCol, key, op)
	}
}

func compileChildTablePredicate(tblName string, field string, col projection.ColumnValue, op string, valTok token) (projection.Expr, error) {
	if col.Strategy == projection.StrategyNumeric {
		return compileChildNumericPredicate(tblName, field, op, valTok.val)
	}
	switch op {
	case "=":
		return matchChildRowEq(tblName, field, valTok.val), nil
	case "!=":
		return projection.NotExpr{Inner: matchChildRowEq(tblName, field, valTok.val)}, nil
	case ":":
		return matchChildRowSubstr(tblName, field, valTok.val), nil
	default:
		return nil, fmt.Errorf("%w: child field %q does not support operator %q", ErrUnsupportedOperator, field, op)
	}
}

func matchChildRowEq(tblName, field, val string) projection.Expr {
	return projection.ChildMatchExpr{
		Table:   tblName,
		Clauses: []projection.ChildClause{{Column: field, Op: projection.ChildOpEq, Values: []string{val}}},
	}
}

func matchChildRowSubstr(tblName, field, val string) projection.Expr {
	return projection.ChildMatchExpr{
		Table:   tblName,
		Clauses: []projection.ChildClause{{Column: field, Op: projection.ChildOpSubstr, Values: []string{val}}},
	}
}

func compileChildNumericPredicate(tblName, field, op, rawVal string) (projection.Expr, error) {
	f, err := strconv.ParseFloat(rawVal, 64)
	if err != nil {
		return nil, fmt.Errorf("%w: child field %q invalid number %q: %w", ErrInvalidLiteral, field, rawVal, err)
	}
	switch op {
	case "=":
		return matchChildRowEq(tblName, field, rawVal), nil
	case "!=":
		return projection.NotExpr{Inner: matchChildRowEq(tblName, field, rawVal)}, nil
	default:
		cl, err := buildChildFloatRangeClause(field, op, f)
		if err != nil {
			return nil, err
		}
		return projection.ChildMatchExpr{Table: tblName, Clauses: []projection.ChildClause{cl}}, nil
	}
}

func buildChildFloatRangeClause(field, op string, f float64) (projection.ChildClause, error) {
	var cl projection.ChildClause
	cl.Column = field
	cl.Op = projection.ChildOpFloatRange
	switch op {
	case ">=":
		cl.Lower, cl.LowerInclusive = &f, true
	case ">":
		cl.Lower, cl.LowerInclusive = &f, false
	case "<=":
		cl.Upper, cl.UpperInclusive = &f, true
	case "<":
		cl.Upper, cl.UpperInclusive = &f, false
	default:
		return projection.ChildClause{}, fmt.Errorf("%w: child numeric field %q does not support operator %q", ErrUnsupportedOperator, field, op)
	}
	return cl, nil
}

func compileBoolPredicate(field, op, raw string) (projection.Expr, error) {
	b, err := strconv.ParseBool(strings.ToLower(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: field %q expects boolean value, got %q", ErrInvalidLiteral, field, raw)
	}
	switch op {
	case "=":
		return projection.BoolEqExpr{Column: field, Value: b}, nil
	case "!=":
		return projection.BoolEqExpr{Column: field, Value: !b}, nil
	default:
		return nil, fmt.Errorf("%w: boolean field %q does not support operator %q", ErrUnsupportedOperator, field, op)
	}
}

func compileEquality(field string, op string, val string) (projection.Expr, error) {
	switch op {
	case "=":
		return projection.ColInExpr{Column: field, Values: []string{val}}, nil
	case "!=":
		return projection.NotExpr{Inner: projection.ColInExpr{Column: field, Values: []string{val}}}, nil
	default:
		return nil, fmt.Errorf("%w: field %q does not support operator %q", ErrUnsupportedOperator, field, op)
	}
}

func compileTimestampRange(field string, op string, v int64) (projection.Expr, error) {
	switch op {
	case "=":
		return projection.RangeExpr{Column: field, Lower: &v, LowerInclusive: true, Upper: &v, UpperInclusive: true}, nil
	case "!=":
		return projection.NotExpr{Inner: projection.RangeExpr{Column: field, Lower: &v, LowerInclusive: true, Upper: &v, UpperInclusive: true}}, nil
	case ">=":
		return projection.RangeExpr{Column: field, Lower: &v, LowerInclusive: true}, nil
	case ">":
		return projection.RangeExpr{Column: field, Lower: &v, LowerInclusive: false}, nil
	case "<=":
		return projection.RangeExpr{Column: field, Upper: &v, UpperInclusive: true}, nil
	case "<":
		return projection.RangeExpr{Column: field, Upper: &v, UpperInclusive: false}, nil
	default:
		return nil, fmt.Errorf("%w: timestamp field %q does not support operator %q", ErrUnsupportedOperator, field, op)
	}
}

func compileNumericRange(field string, op string, v float64) (projection.Expr, error) {
	switch op {
	case "=":
		return projection.FloatRangeExpr{Column: field, Lower: &v, LowerInclusive: true, Upper: &v, UpperInclusive: true}, nil
	case "!=":
		return projection.NotExpr{Inner: projection.FloatRangeExpr{Column: field, Lower: &v, LowerInclusive: true, Upper: &v, UpperInclusive: true}}, nil
	case ">=":
		return projection.FloatRangeExpr{Column: field, Lower: &v, LowerInclusive: true}, nil
	case ">":
		return projection.FloatRangeExpr{Column: field, Lower: &v, LowerInclusive: false}, nil
	case "<=":
		return projection.FloatRangeExpr{Column: field, Upper: &v, UpperInclusive: true}, nil
	case "<":
		return projection.FloatRangeExpr{Column: field, Upper: &v, UpperInclusive: false}, nil
	default:
		return nil, fmt.Errorf("%w: numeric field %q does not support operator %q", ErrUnsupportedOperator, field, op)
	}
}
