package aip160

import (
	"fmt"
	"strings"

	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/projection"
)

// Compile parses an AIP-160 filter expression (https://google.aip.dev/160) and compiles it
// into a pure projection.Expr validated against ds. Fails fast on IGNORED or unknown fields.
func Compile(ds *projection.Dataset, filter string) (projection.Expr, error) {
	if ds == nil {
		return nil, fmt.Errorf("dataset must not be nil")
	}
	if isBlankFilter(filter) {
		return projection.MatchAll(), nil
	}
	filterCompiler := newFilterCompiler(ds)
	return filterCompiler.compileFilter(filter)
}

func isBlankFilter(filter string) bool {
	return strings.TrimSpace(filter) == ""
}

type filterCompiler struct {
	ds *projection.Dataset
}

func newFilterCompiler(ds *projection.Dataset) *filterCompiler {
	return &filterCompiler{ds: ds}
}

func (fc *filterCompiler) compileFilter(filter string) (projection.Expr, error) {
	toks, err := newLexer(filter).tokenize()
	if err != nil {
		return nil, err
	}
	expr, err := newParser(fc.ds, toks).parse()
	if err != nil {
		return nil, err
	}
	if err := projection.ValidateExpr(fc.ds, expr); err != nil {
		return nil, err
	}
	return expr, nil
}

type parser struct {
	compiler *predicateCompiler
	toks     []token
	pos      int
}

func newParser(ds *projection.Dataset, toks []token) *parser {
	return &parser{
		compiler: newPredicateCompiler(ds),
		toks:     toks,
		pos:      0,
	}
}

func (p *parser) parse() (projection.Expr, error) {
	expr, err := p.parseOr()
	if err != nil {
		return nil, err
	}
	if p.peek().kind != tokEOF {
		return nil, fmt.Errorf("unexpected token %q at position %d", p.peek().val, p.peek().pos)
	}
	return expr, nil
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
	return p.compiler.compile(fieldTok.val, opTok.val, valTok)
}
