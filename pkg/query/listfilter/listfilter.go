package listfilter

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/projection"
)

// Sentinel errors for listfilter compilation and execution.
var (
	ErrNilDataset         = projection.ErrNilDataset
	ErrFieldUnresolved    = projection.ErrFieldUnresolved
	ErrTableUnresolved    = projection.ErrTableUnresolved
	ErrInvalidExpression  = errors.New("invalid expression for SQL compilation")
	ErrUnsupportedDialect = errors.New("unsupported SQL dialect")
)

// Dialect specifies the target SQL syntax dialect.
type Dialect string

const (
	DialectSQLite Dialect = "sqlite"
)

// SQLQuery encapsulates a parameterized SQL statement and bound positional arguments.
type SQLQuery struct {
	Query string
	Args  []any
}

// TableMapping configures table names, primary keys, and column translations for SQL compilation.
type TableMapping struct {
	Dialect       Dialect
	RootTable     string
	PrimaryKeyCol string
	RowOrderCol   string
	ColumnAliases map[string]string
	ChildTables   map[string]ChildTableMapping
	ShreddedMaps  map[string]ShreddedMapMapping
}

// ChildTableMapping configures child table relations and column translations.
type ChildTableMapping struct {
	TableName            string
	ForeignKeyCol        string
	KindDiscriminatorCol string
	KindValue            string
	ColumnAliases        map[string]string
}

// ShreddedMapMapping configures key-value map tables.
type ShreddedMapMapping struct {
	TableName     string
	ForeignKeyCol string
	KeyCol        string
	ValCol        string
}

// Compiler compiles pure projection.Expr ASTs into parameterized SQL queries.
type Compiler struct {
	mapping TableMapping
}

// NewCompiler constructs and validates a listfilter Compiler.
func NewCompiler(mapping TableMapping) (*Compiler, error) {
	if mapping.RootTable == "" {
		return nil, errors.New("root table is required")
	}
	if mapping.PrimaryKeyCol == "" {
		return nil, errors.New("primary key column is required")
	}
	if mapping.Dialect == "" {
		mapping.Dialect = DialectSQLite
	}
	return &Compiler{mapping: mapping}, nil
}

// Compile translates an AST expression into a parameterized SQL SELECT statement.
func (c *Compiler) Compile(expr projection.Expr) (SQLQuery, error) {
	rootAlias := "e"
	pkCol := c.mapping.PrimaryKeyCol
	orderCol := c.mapping.RowOrderCol
	if orderCol == "" {
		orderCol = pkCol
	}

	selectClause := fmt.Sprintf("SELECT %s.%s FROM %s %s", rootAlias, pkCol, c.mapping.RootTable, rootAlias)
	orderClause := fmt.Sprintf("ORDER BY %s.%s", rootAlias, orderCol)

	if expr == nil {
		return SQLQuery{
			Query: fmt.Sprintf("%s %s", selectClause, orderClause),
			Args:  nil,
		}, nil
	}

	if constExpr, ok := expr.(projection.ConstExpr); ok && constExpr.Match {
		return SQLQuery{
			Query: fmt.Sprintf("%s %s", selectClause, orderClause),
			Args:  nil,
		}, nil
	}

	whereClause, args, err := c.compileExpr(expr)
	if err != nil {
		return SQLQuery{}, err
	}

	return SQLQuery{
		Query: fmt.Sprintf("%s WHERE %s %s", selectClause, whereClause, orderClause),
		Args:  args,
	}, nil
}

// Execute executes the compiled SQL query against db and scans primary key string IDs.
func Execute(ctx context.Context, db *sql.DB, query SQLQuery) ([]string, error) {
	rows, err := db.QueryContext(ctx, query.Query, query.Args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return ids, nil
}

func (c *Compiler) compileExpr(expr projection.Expr) (string, []any, error) {
	switch e := expr.(type) {
	case projection.ConstExpr:
		if e.Match {
			return "1 = 1", nil, nil
		}
		return "1 = 0", nil, nil
	case projection.ColInExpr:
		return c.compileColIn(e)
	case projection.BoolEqExpr:
		return c.compileBoolEq(e)
	case projection.RangeExpr:
		return c.compileRange(e)
	case projection.FloatRangeExpr:
		return c.compileFloatRange(e)
	case projection.MapHasKeyExpr:
		return c.compileMapHasKey(e)
	case projection.MapKVExpr:
		return c.compileMapKV(e)
	case projection.ChildMatchExpr:
		return c.compileChildMatch(e)
	case projection.AndExpr:
		return c.compileAnd(e)
	case projection.OrExpr:
		return c.compileOr(e)
	case projection.NotExpr:
		return c.compileNot(e)
	default:
		return "", nil, fmt.Errorf("%w: unsupported expression type %T", ErrInvalidExpression, expr)
	}
}

func (c *Compiler) compileColIn(e projection.ColInExpr) (string, []any, error) {
	col, ok := c.mapping.ColumnAliases[e.Column]
	if !ok {
		return "", nil, fmt.Errorf("%w: column %q", ErrFieldUnresolved, e.Column)
	}
	if len(e.Values) == 0 {
		return "1 = 0", nil, nil
	}
	placeholders := make([]string, len(e.Values))
	args := make([]any, len(e.Values))
	for i, v := range e.Values {
		placeholders[i] = "?"
		args[i] = v
	}
	return fmt.Sprintf("%s IN (%s)", col, strings.Join(placeholders, ", ")), args, nil
}

func (c *Compiler) compileBoolEq(e projection.BoolEqExpr) (string, []any, error) {
	col, ok := c.mapping.ColumnAliases[e.Column]
	if !ok {
		return "", nil, fmt.Errorf("%w: column %q", ErrFieldUnresolved, e.Column)
	}
	val := 0
	if e.Value {
		val = 1
	}
	return fmt.Sprintf("%s = %d", col, val), nil, nil
}

func (c *Compiler) compileRange(e projection.RangeExpr) (string, []any, error) {
	col, ok := c.mapping.ColumnAliases[e.Column]
	if !ok {
		return "", nil, fmt.Errorf("%w: column %q", ErrFieldUnresolved, e.Column)
	}
	var clauses []string
	var args []any
	if e.Lower != nil {
		op := ">"
		if e.LowerInclusive {
			op = ">="
		}
		clauses = append(clauses, fmt.Sprintf("%s %s ?", col, op))
		args = append(args, *e.Lower)
	}
	if e.Upper != nil {
		op := "<"
		if e.UpperInclusive {
			op = "<="
		}
		clauses = append(clauses, fmt.Sprintf("%s %s ?", col, op))
		args = append(args, *e.Upper)
	}
	if len(clauses) == 0 {
		return "1 = 1", nil, nil
	}
	return strings.Join(clauses, " AND "), args, nil
}

func (c *Compiler) compileFloatRange(e projection.FloatRangeExpr) (string, []any, error) {
	col, ok := c.mapping.ColumnAliases[e.Column]
	if !ok {
		return "", nil, fmt.Errorf("%w: column %q", ErrFieldUnresolved, e.Column)
	}
	var clauses []string
	var args []any
	if e.Lower != nil {
		op := ">"
		if e.LowerInclusive {
			op = ">="
		}
		clauses = append(clauses, fmt.Sprintf("%s %s ?", col, op))
		args = append(args, *e.Lower)
	}
	if e.Upper != nil {
		op := "<"
		if e.UpperInclusive {
			op = "<="
		}
		clauses = append(clauses, fmt.Sprintf("%s %s ?", col, op))
		args = append(args, *e.Upper)
	}
	if len(clauses) == 0 {
		return "1 = 1", nil, nil
	}
	return strings.Join(clauses, " AND "), args, nil
}

func (c *Compiler) compileMapHasKey(e projection.MapHasKeyExpr) (string, []any, error) {
	m, ok := c.mapping.ShreddedMaps[e.Column]
	if !ok {
		return "", nil, fmt.Errorf("%w: shredded map %q", ErrFieldUnresolved, e.Column)
	}
	placeholders := make([]string, len(e.Keys))
	args := make([]any, len(e.Keys))
	for i, k := range e.Keys {
		placeholders[i] = "?"
		args[i] = k
	}
	query := fmt.Sprintf("EXISTS (SELECT 1 FROM %s m WHERE m.%s = e.%s AND m.%s IN (%s))",
		m.TableName, m.ForeignKeyCol, c.mapping.PrimaryKeyCol, m.KeyCol, strings.Join(placeholders, ", "))
	return query, args, nil
}

func (c *Compiler) compileMapKV(e projection.MapKVExpr) (string, []any, error) {
	m, ok := c.mapping.ShreddedMaps[e.Column]
	if !ok {
		return "", nil, fmt.Errorf("%w: shredded map %q", ErrFieldUnresolved, e.Column)
	}
	query := fmt.Sprintf("EXISTS (SELECT 1 FROM %s m WHERE m.%s = e.%s AND m.%s = ? AND m.%s = ?)",
		m.TableName, m.ForeignKeyCol, c.mapping.PrimaryKeyCol, m.KeyCol, m.ValCol)
	return query, []any{e.Key, e.Value}, nil
}

func (c *Compiler) compileChildMatch(e projection.ChildMatchExpr) (string, []any, error) {
	mapping, ok := c.mapping.ChildTables[e.Table]
	if !ok {
		return "", nil, fmt.Errorf("%w: child table %q", ErrTableUnresolved, e.Table)
	}

	whereParts := []string{fmt.Sprintf("c.%s = e.%s", mapping.ForeignKeyCol, c.mapping.PrimaryKeyCol)}
	var args []any

	if mapping.KindDiscriminatorCol != "" && mapping.KindValue != "" {
		whereParts = append(whereParts, fmt.Sprintf("c.%s = '%s'", mapping.KindDiscriminatorCol, mapping.KindValue))
	}

	for _, cl := range e.Clauses {
		part, clArgs, err := compileChildClause(mapping, cl)
		if err != nil {
			return "", nil, err
		}
		whereParts = append(whereParts, part)
		args = append(args, clArgs...)
	}

	query := fmt.Sprintf("EXISTS (SELECT 1 FROM %s c WHERE %s)", mapping.TableName, strings.Join(whereParts, " AND "))
	return query, args, nil
}

func compileChildClause(mapping ChildTableMapping, cl projection.ChildClause) (string, []any, error) {
	col, ok := mapping.ColumnAliases[cl.Column]
	if !ok {
		return "", nil, fmt.Errorf("%w: child column %q", ErrFieldUnresolved, cl.Column)
	}

	switch cl.Op {
	case projection.ChildOpEq:
		placeholders := make([]string, len(cl.Values))
		args := make([]any, len(cl.Values))
		for i, v := range cl.Values {
			placeholders[i] = "?"
			args[i] = v
		}
		return fmt.Sprintf("c.%s IN (%s)", col, strings.Join(placeholders, ", ")), args, nil
	case projection.ChildOpSubstr:
		if len(cl.Values) == 0 {
			return "1 = 1", nil, nil
		}
		return fmt.Sprintf("instr(c.%s, ?) > 0", col), []any{cl.Values[0]}, nil
	case projection.ChildOpFloatRange:
		return compileChildFloatRange(col, cl)
	default:
		return "", nil, fmt.Errorf("%w: child op %v", ErrInvalidExpression, cl.Op)
	}
}

func compileChildFloatRange(col string, cl projection.ChildClause) (string, []any, error) {
	var parts []string
	var args []any
	if cl.Lower != nil {
		op := ">"
		if cl.LowerInclusive {
			op = ">="
		}
		parts = append(parts, fmt.Sprintf("c.%s %s ?", col, op))
		args = append(args, *cl.Lower)
	}
	if cl.Upper != nil {
		op := "<"
		if cl.UpperInclusive {
			op = "<="
		}
		parts = append(parts, fmt.Sprintf("c.%s %s ?", col, op))
		args = append(args, *cl.Upper)
	}
	return strings.Join(parts, " AND "), args, nil
}

func (c *Compiler) compileAnd(e projection.AndExpr) (string, []any, error) {
	var parts []string
	var args []any
	for _, child := range e.Children {
		part, childArgs, err := c.compileExpr(child)
		if err != nil {
			return "", nil, err
		}
		parts = append(parts, part)
		args = append(args, childArgs...)
	}
	if len(parts) == 0 {
		return "1 = 1", nil, nil
	}
	return fmt.Sprintf("(%s)", strings.Join(parts, " AND ")), args, nil
}

func (c *Compiler) compileOr(e projection.OrExpr) (string, []any, error) {
	var parts []string
	var args []any
	for _, child := range e.Children {
		part, childArgs, err := c.compileExpr(child)
		if err != nil {
			return "", nil, err
		}
		parts = append(parts, part)
		args = append(args, childArgs...)
	}
	if len(parts) == 0 {
		return "1 = 0", nil, nil
	}
	return fmt.Sprintf("(%s)", strings.Join(parts, " OR ")), args, nil
}

func (c *Compiler) compileNot(e projection.NotExpr) (string, []any, error) {
	inner, args, err := c.compileExpr(e.Inner)
	if err != nil {
		return "", nil, err
	}
	return fmt.Sprintf("NOT (%s)", inner), args, nil
}
