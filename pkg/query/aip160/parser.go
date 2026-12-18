package aip160

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/projection"
)

type tokenKind int

const (
	tokEOF tokenKind = iota
	tokIdent
	tokString
	tokLParen
	tokRParen
	tokOp
	tokMinus
	tokStar
)

type token struct {
	kind tokenKind
	val  string
	pos  int
}

// Compile parses an AIP-160 filter expression (https://google.aip.dev/160) and compiles it
// into a pure projection.Expr validated against ds. Fails fast on IGNORED or unknown fields.
func Compile(ds *projection.Dataset, filter string) (projection.Expr, error) {
	if ds == nil {
		return nil, fmt.Errorf("dataset must not be nil")
	}
	if strings.TrimSpace(filter) == "" {
		return projection.MatchAll(), nil
	}
	toks, err := lex(filter)
	if err != nil {
		return nil, err
	}
	p := &parser{ds: ds, toks: toks}
	expr, err := p.parseOr()
	if err != nil {
		return nil, err
	}
	if p.peek().kind != tokEOF {
		return nil, fmt.Errorf("unexpected token %q at position %d", p.peek().val, p.peek().pos)
	}
	if err := projection.ValidateExpr(ds, expr); err != nil {
		return nil, err
	}
	return expr, nil
}

func lex(input string) ([]token, error) {
	var toks []token
	i := 0
	for i < len(input) {
		if unicode.IsSpace(rune(input[i])) {
			i++
			continue
		}
		tok, next, err := lexNextToken(input, i)
		if err != nil {
			return nil, err
		}
		toks = append(toks, tok)
		i = next
	}
	toks = append(toks, token{kind: tokEOF, pos: len(input)})
	return toks, nil
}

func lexNextToken(input string, i int) (token, int, error) {
	if tok, ok := lexSingleChar(input[i], i); ok {
		return tok, i + 1, nil
	}
	switch input[i] {
	case '!':
		if i+1 < len(input) && input[i+1] == '=' {
			return token{kind: tokOp, val: "!=", pos: i}, i + 2, nil
		}
		return token{}, i, fmt.Errorf("unexpected '!' at position %d (expected '!=')", i)
	case '<', '>':
		if i+1 < len(input) && input[i+1] == '=' {
			return token{kind: tokOp, val: input[i : i+2], pos: i}, i + 2, nil
		}
		return token{kind: tokOp, val: input[i : i+1], pos: i}, i + 1, nil
	case '"', '\'':
		return lexQuotedString(input, i)
	case '-':
		return lexMinusOrNumber(input, i), lexMinusEnd(input, i), nil
	default:
		return lexIdent(input, i)
	}
}

func lexSingleChar(ch byte, pos int) (token, bool) {
	switch ch {
	case '(':
		return token{kind: tokLParen, val: "(", pos: pos}, true
	case ')':
		return token{kind: tokRParen, val: ")", pos: pos}, true
	case '*':
		return token{kind: tokStar, val: "*", pos: pos}, true
	case ':':
		return token{kind: tokOp, val: ":", pos: pos}, true
	case '=':
		return token{kind: tokOp, val: "=", pos: pos}, true
	default:
		return token{}, false
	}
}

func lexQuotedString(input string, start int) (token, int, error) {
	q := input[start]
	i := start + 1
	var sb strings.Builder
	for i < len(input) {
		if input[i] == '\\' && i+1 < len(input) {
			sb.WriteByte(input[i+1])
			i += 2
			continue
		}
		if input[i] == q {
			return token{kind: tokString, val: sb.String(), pos: start}, i + 1, nil
		}
		sb.WriteByte(input[i])
		i++
	}
	return token{}, i, fmt.Errorf("unterminated string literal starting at position %d", start)
}

func lexMinusEnd(input string, start int) int {
	if start+1 >= len(input) || !unicode.IsDigit(rune(input[start+1])) {
		return start + 1
	}
	i := start + 1
	for i < len(input) && (unicode.IsDigit(rune(input[i])) || input[i] == '.') {
		i++
	}
	return i
}

func lexMinusOrNumber(input string, start int) token {
	end := lexMinusEnd(input, start)
	if end == start+1 {
		return token{kind: tokMinus, val: "-", pos: start}
	}
	return token{kind: tokIdent, val: input[start:end], pos: start}
}

func lexIdent(input string, start int) (token, int, error) {
	i := start
	for i < len(input) && isIdentChar(input[i]) {
		i++
	}
	if i == start {
		return token{}, i, fmt.Errorf("unexpected character %q at position %d", input[i], i)
	}
	return token{kind: tokIdent, val: input[start:i], pos: start}, i, nil
}

func isIdentChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') || b == '_' || b == '.' || b == '/' || b == '-'
}

type parser struct {
	ds   *projection.Dataset
	toks []token
	pos  int
}

func (p *parser) peek() token {
	if p.pos >= len(p.toks) {
		return token{kind: tokEOF}
	}
	return p.toks[p.pos]
}

func (p *parser) next() token {
	t := p.peek()
	if p.pos < len(p.toks) {
		p.pos++
	}
	return t
}

func (p *parser) parseOr() (projection.Expr, error) {
	left, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	children := []projection.Expr{left}
	for p.peek().kind == tokIdent && p.peek().val == "OR" {
		p.next()
		right, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		children = append(children, right)
	}
	if len(children) == 1 {
		return children[0], nil
	}
	return projection.OrExpr{Children: children}, nil
}

func (p *parser) parseAnd() (projection.Expr, error) {
	left, err := p.parseUnary()
	if err != nil {
		return nil, err
	}
	children := []projection.Expr{left}
	for {
		t := p.peek()
		if t.kind == tokEOF || t.kind == tokRParen || (t.kind == tokIdent && t.val == "OR") {
			break
		}
		if t.kind == tokIdent && t.val == "AND" {
			p.next()
		}
		right, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		children = append(children, right)
	}
	if len(children) == 1 {
		return children[0], nil
	}
	return projection.AndExpr{Children: children}, nil
}

func (p *parser) parseUnary() (projection.Expr, error) {
	t := p.peek()
	if t.kind == tokMinus || (t.kind == tokIdent && t.val == "NOT") {
		p.next()
		inner, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return projection.NotExpr{Inner: inner}, nil
	}
	if t.kind == tokLParen {
		p.next()
		inner, err := p.parseOr()
		if err != nil {
			return nil, err
		}
		if p.peek().kind != tokRParen {
			return nil, fmt.Errorf("expected ')' at position %d", p.peek().pos)
		}
		p.next()
		return inner, nil
	}
	return p.parseComparison()
}

func (p *parser) parseComparison() (projection.Expr, error) {
	fieldTok := p.next()
	if fieldTok.kind != tokIdent {
		return nil, fmt.Errorf("expected field path at position %d, got %q", fieldTok.pos, fieldTok.val)
	}
	opTok := p.next()
	if opTok.kind != tokOp {
		return nil, fmt.Errorf("expected comparison operator after %q at position %d, got %q", fieldTok.val, opTok.pos, opTok.val)
	}
	valTok := p.next()
	if valTok.kind != tokString && valTok.kind != tokIdent && valTok.kind != tokStar {
		return nil, fmt.Errorf("expected value after %q %s at position %d", fieldTok.val, opTok.val, valTok.pos)
	}
	return p.compilePredicate(fieldTok.val, opTok.val, valTok)
}

func (p *parser) compilePredicate(field string, op string, valTok token) (projection.Expr, error) {
	// 1. Direct root column lookup.
	if col, ok := p.ds.Columns[field]; ok {
		return compileRootPredicate(field, col, op, valTok)
	}

	// 2. Shredded map key lookup: "<mapCol>.<key>".
	if dot := strings.IndexByte(field, '.'); dot > 0 {
		prefix := field[:dot]
		key := field[dot+1:]
		if col, ok := p.ds.Columns[prefix]; ok && col.Strategy == projection.StrategyShreddedMap {
			return compileMapKeyPredicate(prefix, key, op, valTok)
		}
	}

	// 3. Repeated child table column lookup.
	for tblName, tbl := range p.ds.Tables {
		if col, ok := tbl.Columns[field]; ok {
			return compileChildPredicate(tblName, field, col, op, valTok)
		}
	}

	return nil, fmt.Errorf("field %q is not present in projection profile %q (ignored or unknown)", field, p.ds.Profile)
}

func compileRootPredicate(field string, col projection.ColumnValue, op string, valTok token) (projection.Expr, error) {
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
		return compileIntRange(field, op, us)

	case projection.StrategyNumeric:
		f, err := strconv.ParseFloat(valTok.val, 64)
		if err != nil {
			return nil, fmt.Errorf("field %q invalid number %q: %w", field, valTok.val, err)
		}
		return compileFloatRange(field, op, f)

	case projection.StrategyEnum:
		if len(col.Bools) > 0 && col.Dict == nil {
			return compileBoolPredicate(field, op, valTok.val)
		}
		return compileEquality(field, op, valTok.val)

	default:
		return compileEquality(field, op, valTok.val)
	}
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

func compileChildPredicate(tblName string, field string, col projection.ColumnValue, op string, valTok token) (projection.Expr, error) {
	if col.Strategy == projection.StrategyNumeric {
		f, err := strconv.ParseFloat(valTok.val, 64)
		if err != nil {
			return nil, fmt.Errorf("child field %q invalid number %q: %w", field, valTok.val, err)
		}
		var cl projection.ChildClause
		cl.Column = field
		cl.Op = projection.ChildOpFloatRange
		switch op {
		case "=":
			cl.Op = projection.ChildOpEq
			cl.Values = []string{valTok.val}
		case "!=":
			return projection.NotExpr{Inner: projection.ChildMatchExpr{
				Table:   tblName,
				Clauses: []projection.ChildClause{{Column: field, Op: projection.ChildOpEq, Values: []string{valTok.val}}},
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

func compileIntRange(field string, op string, v int64) (projection.Expr, error) {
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

func compileFloatRange(field string, op string, v float64) (projection.Expr, error) {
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
