package aip160

import (
	"fmt"
	"strings"
	"unicode"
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

type lexer struct {
	input string
	pos   int
}

func newLexer(input string) *lexer {
	return &lexer{input: input, pos: 0}
}

// Tokenize scans the input string and produces a slice of AIP-160 tokens ending in tokEOF.
func (l *lexer) Tokenize() ([]token, error) {
	var toks []token
	for l.pos < len(l.input) {
		if unicode.IsSpace(rune(l.input[l.pos])) {
			l.pos++
			continue
		}
		tok, err := l.scanNext()
		if err != nil {
			return nil, err
		}
		toks = append(toks, tok)
	}
	toks = append(toks, token{kind: tokEOF, pos: len(l.input)})
	return toks, nil
}

func (l *lexer) scanNext() (token, error) {
	ch := l.input[l.pos]
	if tok, ok := scanSingleChar(ch, l.pos); ok {
		l.pos++
		return tok, nil
	}
	switch ch {
	case '!':
		return l.scanNotEquals()
	case '<', '>':
		return l.scanComparisonOp(), nil
	case '"', '\'':
		return l.scanQuotedString()
	case '-':
		return l.scanMinusOrNumber(), nil
	default:
		return l.scanIdent()
	}
}

func scanSingleChar(ch byte, pos int) (token, bool) {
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

func (l *lexer) scanNotEquals() (token, error) {
	pos := l.pos
	if l.pos+1 < len(l.input) && l.input[l.pos+1] == '=' {
		l.pos += 2
		return token{kind: tokOp, val: "!=", pos: pos}, nil
	}
	return token{}, fmt.Errorf("%w: unexpected '!' at position %d (expected '!=')", ErrSyntax, pos)
}

func (l *lexer) scanComparisonOp() token {
	pos := l.pos
	if l.pos+1 < len(l.input) && l.input[l.pos+1] == '=' {
		op := l.input[l.pos : l.pos+2]
		l.pos += 2
		return token{kind: tokOp, val: op, pos: pos}
	}
	op := l.input[l.pos : l.pos+1]
	l.pos++
	return token{kind: tokOp, val: op, pos: pos}
}

func (l *lexer) scanQuotedString() (token, error) {
	start := l.pos
	q := l.input[start]
	l.pos++
	var sb strings.Builder
	for l.pos < len(l.input) {
		if l.input[l.pos] == '\\' && l.pos+1 < len(l.input) {
			sb.WriteByte(l.input[l.pos+1])
			l.pos += 2
			continue
		}
		if l.input[l.pos] == q {
			l.pos++
			return token{kind: tokString, val: sb.String(), pos: start}, nil
		}
		sb.WriteByte(l.input[l.pos])
		l.pos++
	}
	return token{}, fmt.Errorf("%w: unterminated string literal starting at position %d", ErrSyntax, start)
}

func (l *lexer) scanMinusOrNumber() token {
	start := l.pos
	if l.pos+1 >= len(l.input) || !unicode.IsDigit(rune(l.input[l.pos+1])) {
		l.pos++
		return token{kind: tokMinus, val: "-", pos: start}
	}
	l.pos++
	for l.pos < len(l.input) && (unicode.IsDigit(rune(l.input[l.pos])) || l.input[l.pos] == '.') {
		l.pos++
	}
	return token{kind: tokIdent, val: l.input[start:l.pos], pos: start}
}

func (l *lexer) scanIdent() (token, error) {
	start := l.pos
	for l.pos < len(l.input) && isIdentChar(l.input[l.pos]) {
		l.pos++
	}
	if l.pos == start {
		return token{}, fmt.Errorf("%w: unexpected character %q at position %d", ErrSyntax, l.input[start], start)
	}
	return token{kind: tokIdent, val: l.input[start:l.pos], pos: start}, nil
}

func isIdentChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') || b == '_' || b == '.' || b == '/' || b == '-'
}
