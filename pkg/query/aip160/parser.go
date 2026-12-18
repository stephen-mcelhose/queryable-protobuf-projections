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
	for p.matchesKeyword("OR") {
		p.next()
		right, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		children = append(children, right)
	}
	return combineOr(children), nil
}

func (p *parser) parseAnd() (projection.Expr, error) {
	left, err := p.parseUnary()
	if err != nil {
		return nil, err
	}
	children := []projection.Expr{left}
	for p.hasMoreAndTerms() {
		if p.matchesKeyword("AND") {
			p.next()
		}
		right, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		children = append(children, right)
	}
	return combineAnd(children), nil
}

func (p *parser) hasMoreAndTerms() bool {
	t := p.peek()
	if t.kind == tokEOF || t.kind == tokRParen {
		return false
	}
	return !(t.kind == tokIdent && t.val == "OR")
}

func (p *parser) matchesKeyword(kw string) bool {
	t := p.peek()
	return t.kind == tokIdent && t.val == kw
}

func combineOr(children []projection.Expr) projection.Expr {
	if len(children) == 1 {
		return children[0]
	}
	return projection.OrExpr{Children: children}
}

func combineAnd(children []projection.Expr) projection.Expr {
	if len(children) == 1 {
		return children[0]
	}
	return projection.AndExpr{Children: children}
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
		return p.parseParenthesized()
	}
	return p.parseComparison()
}

func (p *parser) parseParenthesized() (projection.Expr, error) {
	p.next() // consume '('
	inner, err := p.parseOr()
	if err != nil {
		return nil, err
	}
	if p.peek().kind != tokRParen {
		return nil, fmt.Errorf("expected ')' at position %d", p.peek().pos)
	}
	p.next() // consume ')'
	return inner, nil
}

func (p *parser) parseComparison() (projection.Expr, error) {
	field, err := p.expectIdent("field path")
	if err != nil {
		return nil, err
	}
	op, err := p.expectOperator(field)
	if err != nil {
		return nil, err
	}
	valTok, err := p.expectValue(field, op)
	if err != nil {
		return nil, err
	}
	return p.compiler.compile(field, op, valTok)
}

func (p *parser) expectIdent(desc string) (string, error) {
	tok := p.next()
	if tok.kind != tokIdent {
		return "", fmt.Errorf("expected %s at position %d, got %q", desc, tok.pos, tok.val)
	}
	return tok.val, nil
}

func (p *parser) expectOperator(field string) (string, error) {
	tok := p.next()
	if tok.kind != tokOp {
		return "", fmt.Errorf("expected comparison operator after %q at position %d, got %q", field, tok.pos, tok.val)
	}
	return tok.val, nil
}

func (p *parser) expectValue(field, op string) (token, error) {
	tok := p.next()
	if tok.kind != tokString && tok.kind != tokIdent && tok.kind != tokStar {
		return token{}, fmt.Errorf("expected value after %q %s at position %d", field, op, tok.pos)
	}
	return tok, nil
}
