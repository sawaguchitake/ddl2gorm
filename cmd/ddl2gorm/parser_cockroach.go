package main

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/auxten/postgresql-parser/pkg/sql/parser"
	"github.com/auxten/postgresql-parser/pkg/sql/sem/tree"
)

// parseDDLWithCockroach parses PostgreSQL DDL using the pure Go CockroachDB-based parser.
// No cgo required.
func parseDDLWithPgQuery(ddl string) (*SchemaModel, error) {
	schema := NewSchemaModel()

	stmts := splitSQLStatementsBySemicolon(ddl)
	for i, stmtSQL := range stmts {
		if !shouldAttemptParseStatement(stmtSQL) {
			continue
		}
		normalized := normalizeStatementForCockroachParser(stmtSQL)
		parsed, err := parser.Parse(normalized)
		if err != nil {
			return nil, fmt.Errorf("parse DDL statement %d: %w", i+1, err)
		}
		for _, stmt := range parsed {
			switch s := stmt.AST.(type) {
			case *tree.CreateTable:
				schema.ConsumeCreateTable(s)
			case *tree.AlterTable:
				schema.ConsumeAlterTable(s)
			case *tree.CreateIndex:
				schema.ConsumeCreateIndex(s)
			case *tree.CommentOnTable:
				schema.ConsumeCommentOnTable(s)
			case *tree.CommentOnColumn:
				schema.ConsumeCommentOnColumn(s)
			}
		}
	}

	return schema, nil
}

var identityClauseRe = regexp.MustCompile(`(?i)\s+generated\s+(?:always|by\s+default)\s+as\s+identity\s*(?:\([^)]*\))?`)

var (
	pgBigintKeywordRe  = regexp.MustCompile(`(?i)\bbigint\b`)
	pgIntegerKeywordRe = regexp.MustCompile(`(?i)\binteger\b`)
	pgIntKeywordRe     = regexp.MustCompile(`(?i)\bint\b`)
)

func normalizeStatementForCockroachParser(stmtSQL string) string {
	// The CockroachDB-based parser used here does not accept some PostgreSQL syntax.
	// We only normalize patterns that are safe for our use-case (DDL -> model extraction).
	//
	// Example:
	//   tenant_id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY
	// -> tenant_id BIGINT PRIMARY KEY
	stmtSQL = identityClauseRe.ReplaceAllString(stmtSQL, " ")

	// Make PostgreSQL integer widths explicit so the Cockroach-based parser preserves them.
	// Cockroach treats INT/INTEGER as INT8 (bigint), but PostgreSQL INTEGER is INT4.
	// We normalize:
	//   BIGINT  -> INT8
	//   INTEGER -> INT4
	//   INT     -> INT4
	stmtSQL = pgBigintKeywordRe.ReplaceAllString(stmtSQL, "INT8")
	stmtSQL = pgIntegerKeywordRe.ReplaceAllString(stmtSQL, "INT4")
	stmtSQL = pgIntKeywordRe.ReplaceAllString(stmtSQL, "INT4")
	return stmtSQL
}

func splitSQLStatementsBySemicolon(sql string) []string {
	var out []string
	var buf strings.Builder

	inSingleQuote := false
	inDoubleQuote := false
	inLineComment := false
	inBlockComment := false
	inDollarQuote := false
	dollarTag := ""

	for i := 0; i < len(sql); i++ {
		ch := sql[i]
		next := byte(0)
		if i+1 < len(sql) {
			next = sql[i+1]
		}

		if inLineComment {
			buf.WriteByte(ch)
			if ch == '\n' {
				inLineComment = false
			}
			continue
		}
		if inBlockComment {
			buf.WriteByte(ch)
			if ch == '*' && next == '/' {
				buf.WriteByte(next)
				i++
				inBlockComment = false
			}
			continue
		}
		if inDollarQuote {
			if ch == '$' && dollarTag != "" && strings.HasPrefix(sql[i:], dollarTag) {
				buf.WriteString(dollarTag)
				i += len(dollarTag) - 1
				inDollarQuote = false
				dollarTag = ""
				continue
			}
			buf.WriteByte(ch)
			continue
		}
		if inSingleQuote {
			buf.WriteByte(ch)
			if ch == '\'' {
				if next == '\'' {
					buf.WriteByte(next)
					i++
				} else {
					inSingleQuote = false
				}
			}
			continue
		}
		if inDoubleQuote {
			buf.WriteByte(ch)
			if ch == '"' {
				inDoubleQuote = false
			}
			continue
		}

		// Outside of quotes/comments
		if ch == '-' && next == '-' {
			buf.WriteByte(ch)
			buf.WriteByte(next)
			i++
			inLineComment = true
			continue
		}
		if ch == '/' && next == '*' {
			buf.WriteByte(ch)
			buf.WriteByte(next)
			i++
			inBlockComment = true
			continue
		}
		if ch == '\'' {
			buf.WriteByte(ch)
			inSingleQuote = true
			continue
		}
		if ch == '"' {
			buf.WriteByte(ch)
			inDoubleQuote = true
			continue
		}
		if ch == '$' {
			if tag, ok := readDollarQuoteTag(sql[i:]); ok {
				buf.WriteString(tag)
				i += len(tag) - 1
				inDollarQuote = true
				dollarTag = tag
				continue
			}
		}

		if ch == ';' {
			stmt := strings.TrimSpace(buf.String())
			if stmt != "" {
				out = append(out, stmt)
			}
			buf.Reset()
			continue
		}

		buf.WriteByte(ch)
	}

	last := strings.TrimSpace(buf.String())
	if last != "" {
		out = append(out, last)
	}
	return out
}

func readDollarQuoteTag(s string) (string, bool) {
	// s starts with '$'
	if len(s) < 2 || s[0] != '$' {
		return "", false
	}
	for i := 1; i < len(s); i++ {
		if s[i] == '$' {
			// $tag$ (tag may be empty)
			return s[:i+1], true
		}
		if !isDollarTagChar(s[i]) {
			return "", false
		}
	}
	return "", false
}

func isDollarTagChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

func shouldAttemptParseStatement(stmtSQL string) bool {
	// Remove leading whitespace and comments, then look at the first few keywords.
	s := strings.TrimSpace(stmtSQL)
	for {
		s = strings.TrimLeft(s, " \t\r\n")
		if strings.HasPrefix(s, "--") {
			if idx := strings.IndexByte(s, '\n'); idx >= 0 {
				s = s[idx+1:]
				continue
			}
			return false
		}
		if strings.HasPrefix(s, "/*") {
			if idx := strings.Index(s, "*/"); idx >= 0 {
				s = s[idx+2:]
				continue
			}
			return false
		}
		break
	}

	kw := leadingKeywordsUpper(s, 3)
	if len(kw) == 0 {
		return false
	}
	if kw[0] == "CREATE" {
		if len(kw) >= 2 && kw[1] == "TABLE" {
			return true
		}
		if len(kw) >= 3 && (kw[1] == "TEMP" || kw[1] == "TEMPORARY" || kw[1] == "UNLOGGED") && kw[2] == "TABLE" {
			return true
		}
		if len(kw) >= 2 && kw[1] == "INDEX" {
			return true
		}
		if len(kw) >= 3 && kw[1] == "UNIQUE" && kw[2] == "INDEX" {
			return true
		}
	}
	if kw[0] == "ALTER" && len(kw) >= 2 && kw[1] == "TABLE" {
		upper := strings.ToUpper(s)
		// We only consume ALTER TABLE ... ADD CONSTRAINT (and related) in ConsumeAlterTable.
		// Skip unrelated ALTER TABLE variants (e.g. ENABLE ROW LEVEL SECURITY) that may not parse.
		if !strings.Contains(upper, " ADD ") {
			return false
		}
		if strings.Contains(upper, " ADD COLUMN") {
			return false
		}
		if strings.Contains(upper, " CONSTRAINT ") || strings.Contains(upper, " FOREIGN KEY") || strings.Contains(upper, " PRIMARY KEY") || strings.Contains(upper, " UNIQUE") || strings.Contains(upper, " CHECK") {
			return true
		}
		return false
	}
	if kw[0] == "COMMENT" && len(kw) >= 2 && kw[1] == "ON" {
		return true
	}
	return false
}

func leadingKeywordsUpper(s string, max int) []string {
	if max <= 0 {
		return nil
	}
	var out []string
	i := 0
	for i < len(s) && len(out) < max {
		for i < len(s) {
			b := s[i]
			if b == ' ' || b == '\t' || b == '\r' || b == '\n' {
				i++
				continue
			}
			break
		}
		start := i
		for i < len(s) {
			b := s[i]
			isLetter := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
			if isLetter || b == '_' {
				i++
				continue
			}
			break
		}
		if start == i {
			// Skip non-keyword characters (e.g., parentheses, quotes)
			i++
			continue
		}
		out = append(out, strings.ToUpper(s[start:i]))
	}
	return out
}

// ConsumeCreateTable extracts table, columns, and inline constraints from CREATE TABLE.
func (sm *SchemaModel) ConsumeCreateTable(ct *tree.CreateTable) {
	tableName := normalizeTableName(ct.Table.TableName.String())
	t := sm.table(tableName)

	for _, def := range ct.Defs {
		switch d := def.(type) {
		case *tree.ColumnTableDef:
			col := &Column{
				Name:    string(d.Name),
				PgType:  parseCockroachType(d.Type),
				NotNull: d.Nullable.Nullability == tree.NotNull,
			}
			// Default expression
			if d.DefaultExpr.Expr != nil {
				col.DefaultRaw = tree.AsStringWithFlags(d.DefaultExpr.Expr, tree.FmtSimple)
			}
			// Primary key at column level
			if d.PrimaryKey.IsPrimaryKey {
				col.NotNull = true // PRIMARY KEY implies NOT NULL
				t.Constraints = append(t.Constraints, &Constraint{
					Kind: "PRIMARY KEY",
					Cols: []string{col.Name},
				})
			}
			// Unique at column level
			if d.Unique {
				t.Constraints = append(t.Constraints, &Constraint{
					Kind: "UNIQUE",
					Cols: []string{col.Name},
				})
			}
			// Inline REFERENCES (column-level FK)
			if d.HasFKConstraint() {
				refTable := normalizeTableName(d.References.Table.TableName.String())
				var refCols []string
				if d.References.Col != "" {
					refCols = append(refCols, string(d.References.Col))
				}
				fk := &Constraint{
					Kind:     "FOREIGN KEY",
					Cols:     []string{col.Name},
					RefTable: refTable,
					RefCols:  refCols,
				}
				t.Constraints = append(t.Constraints, fk)
			}
			t.Columns = append(t.Columns, col)

		case *tree.UniqueConstraintTableDef:
			ct := &Constraint{
				Kind: "UNIQUE",
				Name: string(d.Name),
			}
			if d.PrimaryKey {
				ct.Kind = "PRIMARY KEY"
			}
			for _, col := range d.Columns {
				ct.Cols = append(ct.Cols, string(col.Column))
			}
			t.Constraints = append(t.Constraints, ct)

		case *tree.ForeignKeyConstraintTableDef:
			fk := &Constraint{
				Kind:     "FOREIGN KEY",
				Name:     string(d.Name),
				RefTable: d.Table.TableName.String(),
			}
			for _, col := range d.FromCols {
				fk.Cols = append(fk.Cols, string(col))
			}
			for _, col := range d.ToCols {
				fk.RefCols = append(fk.RefCols, string(col))
			}
			t.Constraints = append(t.Constraints, fk)

		case *tree.CheckConstraintTableDef:
			chk := &Constraint{
				Kind:    "CHECK",
				Name:    string(d.Name),
				ExprRaw: tree.AsStringWithFlags(d.Expr, tree.FmtSimple),
			}
			t.Constraints = append(t.Constraints, chk)
		}
	}
}

// ConsumeAlterTable processes ALTER TABLE ... ADD CONSTRAINT.
func (sm *SchemaModel) ConsumeAlterTable(at *tree.AlterTable) {
	tn := at.Table.ToTableName()
	tableName := normalizeTableName(tn.String())
	t := sm.table(tableName)

	for _, cmd := range at.Cmds {
		switch c := cmd.(type) {
		case *tree.AlterTableAddConstraint:
			switch con := c.ConstraintDef.(type) {
			case *tree.UniqueConstraintTableDef:
				ct := &Constraint{
					Kind: "UNIQUE",
					Name: string(con.Name),
				}
				if con.PrimaryKey {
					ct.Kind = "PRIMARY KEY"
				}
				for _, col := range con.Columns {
					ct.Cols = append(ct.Cols, string(col.Column))
				}
				t.Constraints = append(t.Constraints, ct)

			case *tree.ForeignKeyConstraintTableDef:
				fk := &Constraint{
					Kind:     "FOREIGN KEY",
					Name:     string(con.Name),
					RefTable: normalizeTableName(con.Table.TableName.String()),
				}
				for _, col := range con.FromCols {
					fk.Cols = append(fk.Cols, string(col))
				}
				for _, col := range con.ToCols {
					fk.RefCols = append(fk.RefCols, string(col))
				}
				t.Constraints = append(t.Constraints, fk)

			case *tree.CheckConstraintTableDef:
				chk := &Constraint{
					Kind:    "CHECK",
					Name:    string(con.Name),
					ExprRaw: tree.AsStringWithFlags(con.Expr, tree.FmtSimple),
				}
				t.Constraints = append(t.Constraints, chk)
			}
		}
	}
}

// ConsumeCreateIndex extracts index definitions.
func (sm *SchemaModel) ConsumeCreateIndex(ci *tree.CreateIndex) {
	tableName := normalizeTableName(ci.Table.TableName.String())
	t := sm.table(tableName)

	idx := &Index{
		Name:   string(ci.Name),
		Unique: ci.Unique,
	}
	for _, col := range ci.Columns {
		idx.Columns = append(idx.Columns, string(col.Column))
	}
	t.Indexes = append(t.Indexes, idx)
}

// ConsumeCommentOnTable sets table comment.
func (sm *SchemaModel) ConsumeCommentOnTable(ct *tree.CommentOnTable) {
	tn := ct.Table.ToTableName()
	tableName := normalizeTableName(tn.String())
	t := sm.table(tableName)
	if ct.Comment != nil {
		t.Comment = string(*ct.Comment)
	}
}

// ConsumeCommentOnColumn sets column comment.
func (sm *SchemaModel) ConsumeCommentOnColumn(cc *tree.CommentOnColumn) {
	// Extract table.column from ColumnItem (may include schema-qualified names)
	parts := strings.Split(cc.ColumnItem.String(), ".")
	if len(parts) < 2 {
		return
	}
	colName := unquoteIdentifier(parts[len(parts)-1])
	tableName := unquoteIdentifier(parts[len(parts)-2])

	t := sm.table(tableName)
	for _, col := range t.Columns {
		if col.Name == colName {
			if cc.Comment != nil {
				col.Comment = string(*cc.Comment)
			}
			break
		}
	}
}

func normalizeTableName(s string) string {
	// Prefer the last identifier for schema-qualified names.
	// e.g. public."user" -> user
	parts := strings.Split(strings.TrimSpace(s), ".")
	if len(parts) == 0 {
		return strings.TrimSpace(s)
	}
	return unquoteIdentifier(parts[len(parts)-1])
}

func unquoteIdentifier(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = s[1 : len(s)-1]
		s = strings.ReplaceAll(s, `""`, `"`)
	}
	return s
}

// parseCockroachType converts CockroachDB AST type to our PgType.
func parseCockroachType(ct interface{}) PgType {
	pt := PgType{}

	// Extract base type name from type reference by converting to string
	var typeName string
	if t, ok := ct.(fmt.Stringer); ok {
		typeName = strings.ToLower(t.String())
	} else {
		typeName = fmt.Sprintf("%v", ct)
		typeName = strings.ToLower(typeName)
	}

	// Debug: uncomment to see raw type names
	// fmt.Printf("DEBUG parseCockroachType: raw=%q\n", typeName)

	// Detect arrays (e.g., "text[]", "integer[]")
	if strings.HasSuffix(typeName, "[]") {
		pt.Array = true
		typeName = strings.TrimSuffix(typeName, "[]")
	}

	// Remove size specifications for base type detection
	if idx := strings.Index(typeName, "("); idx >= 0 {
		pt.Base = typeName[:idx]

		// Extract length/precision from parentheses (e.g., "varchar(100)", "numeric(10,2)")
		sizeStr := typeName[idx+1 : len(typeName)-1]
		parts := strings.Split(sizeStr, ",")
		if len(parts) >= 1 {
			if n, err := parseInt(strings.TrimSpace(parts[0])); err == nil {
				pt.Length = n
			}
		}
		if len(parts) >= 2 {
			if n, err := parseInt(strings.TrimSpace(parts[1])); err == nil {
				pt.Scale = n
			}
		}
	} else {
		pt.Base = typeName
	}

	// Normalize PostgreSQL type aliases
	pt.Base = normalizePostgreSQLType(pt.Base)

	// Debug: uncomment to see normalized type
	// fmt.Printf("DEBUG parseCockroachType: normalized base=%q array=%v\n", pt.Base, pt.Array)

	return pt
}

// normalizePostgreSQLType converts type aliases to canonical PostgreSQL type names.
func normalizePostgreSQLType(typeName string) string {
	typeName = strings.ToLower(strings.TrimSpace(typeName))
	// Common aliases and CockroachDB internal types
	switch typeName {
	case "int":
		// Cockroach treats INT/INTEGER as INT8; keep it as bigint.
		// We make PostgreSQL's INTEGER explicit (INT4) before parsing.
		return "bigint"
	case "int8":
		return "bigint"
	case "int4":
		return "integer"
	case "int2":
		return "smallint"
	case "float8":
		return "double precision"
	case "float4", "float":
		return "real"
	case "bool":
		return "boolean"
	case "char":
		return "bpchar"
	case "string":
		return "text"
	case "decimal":
		return "numeric"
	case "timestamptz":
		return "timestamp with time zone"
	case "bytes":
		return "bytea"
	default:
		return typeName
	}
}

// parseInt safely parses an integer from a string.
func parseInt(s string) (int, error) {
	var n int
	_, err := fmt.Sscanf(s, "%d", &n)
	return n, err
}
