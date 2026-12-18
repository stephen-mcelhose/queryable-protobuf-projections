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

func (c *predicateCompiler) compile(field string, op string, valTok token) (projection.Expr, error) {
	// 1. Direct root column lookup.
	if col, ok := c.ds.Columns[field]; ok {
		return compileRootColumnPredicate(field, col, op, valTok)
	}

	// 2. Shredded map key lookup: "<mapCol>.<key>".
	if dot := strings.IndexByte(field, '.'); dot > 0 {
		prefix := field[:dot]
		key := field[dot+1:]
		if col, ok := c.ds.Columns[prefix]; ok && col.Strategy == projection.StrategyShreddedMap {
			return compileMapKeyPredicate(prefix, key, op, valTok)
		}
	}

	// 3. Repeated child table column lookup.
	for tblName, tbl := range c.ds.Tables {
		if col, ok := tbl.Columns[field]; ok {
			return compileChildTablePredicate(tblName, field, col, op, valTok)
		}
	}

	return nil, fmt.Errorf("field %q is not present in projection profile %q (ignored or unknown)", field, c.ds.Profile)
}

func compileRootColumnPredicate(field string, col projection.ColumnValue, op string, valTok token) (projection.Expr, error) {
	switch col.Strategy {
	case projection.StrategyShreddedMap:
		if op != ":" {
			return nil, fmt.Errorf("shredded map field %q requires ':' operator (got %q)", field, op)
		}
		return projection.MapHasKeyExpr{Column: field, Keys: []string{valTok.val}}, nil

	case projection.StrategyTimestamp:
		us, err := projection.ParseISO8601Micros(valTok.val)
		if err != nil {
			return nil, fmt.Errorf("field %q invalid timestamp %q: %w", field, valTok.val, err)
		}
		return compileTimestampRange(field, op, us)

	case projection.StrategyNumeric:
		f, err := strconv.ParseFloat(valTok.val, 64)
		if err != nil {
			return nil, fmt.Errorf("field %q invalid number %q: %w", field, valTok.val, err)
		}
		return compileNumericRange(field, op, f)

	case projection.StrategyEnum:
		if len(col.Bools) > 0 && col.Dict == nil {
			return compileBoolPredicate(field, op, valTok.val)
		}
		return compileEquality(field, op, valTok.val)

	default:
		return compileEquality(field, op, valTok.val)
	}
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
		return nil, fmt.Errorf("map key %q.%q does not support operator %q", mapCol, key, op)
	}
}

func compileChildTablePredicate(tblName string, field string, col projection.ColumnValue, op string, valTok token) (projection.Expr, error) {
	if col.Strategy == projection.StrategyNumeric {
		return compileChildNumericPredicate(tblName, field, op, valTok.val)
	}
	switch op {
	case "=":
		return projection.ChildMatchExpr{
			Table:   tblName,
			Clauses: []projection.ChildClause{{Column: field, Op: projection.ChildOpEq, Values: []string{valTok.val}}},
		}, nil
	case "!=":
		return projection.NotExpr{Inner: projection.ChildMatchExpr{
			Table:   tblName,
			Clauses: []projection.ChildClause{{Column: field, Op: projection.ChildOpEq, Values: []string{valTok.val}}},
		}}, nil
	case ":":
		return projection.ChildMatchExpr{
			Table:   tblName,
			Clauses: []projection.ChildClause{{Column: field, Op: projection.ChildOpSubstr, Values: []string{valTok.val}}},
		}, nil
	default:
		return nil, fmt.Errorf("child field %q does not support operator %q", field, op)
	}
}

func compileChildNumericPredicate(tblName, field, op, rawVal string) (projection.Expr, error) {
	f, err := strconv.ParseFloat(rawVal, 64)
	if err != nil {
		return nil, fmt.Errorf("child field %q invalid number %q: %w", field, rawVal, err)
	}
	var cl projection.ChildClause
	cl.Column = field
	cl.Op = projection.ChildOpFloatRange
	switch op {
	case "=":
		cl.Op = projection.ChildOpEq
		cl.Values = []string{rawVal}
	case "!=":
		return projection.NotExpr{Inner: projection.ChildMatchExpr{
			Table:   tblName,
			Clauses: []projection.ChildClause{{Column: field, Op: projection.ChildOpEq, Values: []string{rawVal}}},
		}}, nil
	case ">=":
		cl.Lower, cl.LowerInclusive = &f, true
	case ">":
		cl.Lower, cl.LowerInclusive = &f, false
	case "<=":
		cl.Upper, cl.UpperInclusive = &f, true
	case "<":
		cl.Upper, cl.UpperInclusive = &f, false
	default:
		return nil, fmt.Errorf("child numeric field %q does not support operator %q", field, op)
	}
	return projection.ChildMatchExpr{Table: tblName, Clauses: []projection.ChildClause{cl}}, nil
}

func compileBoolPredicate(field, op, raw string) (projection.Expr, error) {
	b, err := strconv.ParseBool(strings.ToLower(raw))
	if err != nil {
		return nil, fmt.Errorf("field %q expects boolean value, got %q", field, raw)
	}
	switch op {
	case "=":
		return projection.BoolEqExpr{Column: field, Value: b}, nil
	case "!=":
		return projection.BoolEqExpr{Column: field, Value: !b}, nil
	default:
		return nil, fmt.Errorf("boolean field %q does not support operator %q", field, op)
	}
}

func compileEquality(field string, op string, val string) (projection.Expr, error) {
	switch op {
	case "=":
		return projection.ColInExpr{Column: field, Values: []string{val}}, nil
	case "!=":
		return projection.NotExpr{Inner: projection.ColInExpr{Column: field, Values: []string{val}}}, nil
	default:
		return nil, fmt.Errorf("field %q does not support operator %q", field, op)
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
		return nil, fmt.Errorf("timestamp field %q does not support operator %q", field, op)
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
		return nil, fmt.Errorf("numeric field %q does not support operator %q", field, op)
	}
}
