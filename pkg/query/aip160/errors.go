package aip160

import "errors"

var (
	// ErrSyntax is returned when an AIP-160 filter expression violates lexical or grammar rules.
	ErrSyntax = errors.New("AIP-160 syntax error")

	// ErrUnsupportedOperator is returned when a field's data type or strategy does not support the requested comparison operator.
	ErrUnsupportedOperator = errors.New("unsupported comparison operator for field type")

	// ErrInvalidLiteral is returned when a filter literal cannot be parsed into the field's target type (e.g. invalid timestamp or float).
	ErrInvalidLiteral = errors.New("invalid filter literal for field type")
)
