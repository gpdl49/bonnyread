package store

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"ariga.io/atlas/sql/migrate"
)

const prereleaseException = "-- bonnyread: D25 "

// A D25 header names every table the migration may contract, then why:
//
//	-- bonnyread: D25 tables=downloads,movies: movie_id becomes item_id
//
// Before the first release such a file may, on the named tables only, drop
// them, drop or rename columns, rebuild them (SQLite's new_<table> copy),
// copy or backfill rows, and change their indexes. Every other statement
// must still pass the expand-only allowlist. From the first release on, a
// D25 header is an error (decisions.md D25).
var prereleaseHeader = regexp.MustCompile(`^-- bonnyread: D25 tables=([a-z_][a-z_0-9]*(?:,[a-z_][a-z_0-9]*)*): (\S.*)$`)

// LintCatalogMigration checks a new SQLite or PostgreSQL Atlas file.
func LintCatalogMigration(name string, data []byte, prerelease bool) error {
	header, _, _ := strings.Cut(strings.TrimSpace(string(data)), "\n")
	if !strings.HasPrefix(header, prereleaseException) {
		return checkMigration(migrate.NewLocalFile(name, data), nil)
	}
	if !prerelease {
		return fmt.Errorf("%s: D25 exceptions ended with the first release", name)
	}
	match := prereleaseHeader.FindStringSubmatch(strings.TrimSpace(header))
	if match == nil {
		return fmt.Errorf("%s: a D25 header must read \"-- bonnyread: D25 tables=<table>[,<table>...]: <reason>\"", name)
	}
	tables := map[string]bool{}
	for _, table := range strings.Split(match[1], ",") {
		tables[table] = true
	}
	return checkMigration(migrate.NewLocalFile(name, data), tables)
}

// PrereleaseException returns the tables and reason of a well-formed D25
// header.
func PrereleaseException(data []byte) (tables, reason string, ok bool) {
	header, _, _ := strings.Cut(strings.TrimSpace(string(data)), "\n")
	match := prereleaseHeader.FindStringSubmatch(strings.TrimSpace(header))
	if match == nil {
		return "", "", false
	}
	return match[1], match[2], true
}

// hasPrereleaseException reports any D25 header, well-formed or not: such a
// file is never N-1 compatible.
func hasPrereleaseException(data []byte) bool {
	header, _, _ := strings.Cut(strings.TrimSpace(string(data)), "\n")
	return strings.HasPrefix(header, prereleaseException)
}

// Atlas splits statements. Keep identifiers and literals intact so quoted
// words and comments cannot be mistaken for SQL keywords or column clauses.
var migrationToken = regexp.MustCompile(`(?s)--[^\n]*|/\*.*?\*/|'(?:''|[^'])*'|"(?:\"\"|[^"])*"|` + "`[^`]*`" + `|\[[^\]]*\]|[a-zA-Z_][a-zA-Z_0-9$]*|\d+(?:\.\d+)?|[^\s]`)

func checkExpandOnly(file migrate.File) error { return checkMigration(file, nil) }

// checkMigration applies the expand-only allowlist, and the D25 contract
// statements on the declared tables when contract is not nil.
func checkMigration(file migrate.File, contract map[string]bool) error {
	statements, err := file.StmtDecls()
	if err != nil {
		return fmt.Errorf("%s: %w", file.Name(), err)
	}
	newTables := make(map[string]bool)
	for i, statement := range statements {
		var tokens []string
		for _, token := range migrationToken.FindAllString(statement.Text, -1) {
			if !strings.HasPrefix(token, "--") && !strings.HasPrefix(token, "/*") {
				if token[0] != '"' && token[0] != '\'' && token[0] != '`' && token[0] != '[' {
					token = strings.ToLower(token)
				}
				tokens = append(tokens, token)
			}
		}
		if len(tokens) > 0 && tokens[len(tokens)-1] == ";" {
			tokens = tokens[:len(tokens)-1]
		}
		if slices.Contains(tokens, ";") {
			return fmt.Errorf("%s: statement %d is outside the expand-only SQL allowlist", file.Name(), i+1)
		}
		if expandStatement(tokens, newTables) {
			continue
		}
		if contract == nil {
			return fmt.Errorf("%s: statement %d is outside the expand-only SQL allowlist", file.Name(), i+1)
		}
		if table, ok := contractStatement(tokens); !ok || (table != "" && !contract[table] && !contract[strings.TrimPrefix(table, "new_")]) {
			return fmt.Errorf("%s: statement %d contracts a table its D25 header does not name", file.Name(), i+1)
		}
	}
	return nil
}

func expandStatement(tokens []string, newTables map[string]bool) bool {
	switch {
	case startsSQL(tokens, "create", "table"):
		name, rest := sqlName(skipSQL(tokens[2:], "if", "not", "exists"))
		if name == "" || len(rest) < 2 || rest[0] != "(" || rest[len(rest)-1] != ")" {
			return false
		}
		// IF NOT EXISTS may refer to an existing table. Never treat it as
		// proof that a following unique index cannot affect old writes.
		if !startsSQL(tokens[2:], "if", "not", "exists") {
			newTables[name] = true
		}
		return slices.Index(topLevel(rest), ")") == len(rest)-1
	case startsSQL(tokens, "alter", "table"):
		_, rest := sqlName(skipSQL(tokens[2:], "only"))
		for len(rest) > 0 {
			end := slices.Index(topLevel(rest), ",")
			if end == -1 {
				end = len(rest)
			}
			if !addColumn(rest[:end]) {
				return false
			}
			if end == len(rest) {
				return true
			}
			rest = rest[end+1:]
		}
	case startsSQL(tokens, "create", "index"), startsSQL(tokens, "create", "unique", "index"):
		unique := tokens[1] == "unique"
		rest := skipSQL(skipSQL(tokens[2:], "index"), "concurrently")
		_, rest = sqlName(skipSQL(rest, "if", "not", "exists"))
		if startsSQL(rest, "on") {
			table, columns := sqlName(rest[1:])
			if table != "" && startsSQL(columns, "(") && (!unique || newTables[table]) {
				// Simple column indexes cannot make an old write fail through
				// a predicate or an expression evaluation.
				for i := 1; i+1 < len(columns); i += 2 {
					column, _ := sqlName(columns[i : i+1])
					if column == "" || (columns[i+1] != "," && i+1 != len(columns)-1) {
						return false
					}
				}
				return len(columns) >= 3 && len(columns)%2 == 1 && columns[len(columns)-1] == ")"
			}
		}
	}
	return false
}

// contractStatement recognises the statements a D25 file may run on a
// declared table and returns that table. Table-less statements (SQLite
// foreign key pragmas, DROP INDEX) return "".
func contractStatement(tokens []string) (string, bool) {
	switch {
	case startsSQL(tokens, "pragma", "foreign_keys"):
		return "", true
	case startsSQL(tokens, "drop", "index"):
		name, rest := sqlName(skipSQL(tokens[2:], "if", "exists"))
		return "", name != "" && len(rest) == 0
	case startsSQL(tokens, "drop", "table"):
		name, rest := sqlName(skipSQL(tokens[2:], "if", "exists"))
		return name, name != "" && (len(rest) == 0 || startsSQL(rest, "cascade") && len(rest) == 1)
	case startsSQL(tokens, "create", "table"):
		name, _ := sqlName(skipSQL(tokens[2:], "if", "not", "exists"))
		return name, name != ""
	case startsSQL(tokens, "alter", "table"):
		name, _ := sqlName(skipSQL(skipSQL(tokens[2:], "if", "exists"), "only"))
		return name, name != ""
	case startsSQL(tokens, "insert", "into"), startsSQL(tokens, "delete", "from"):
		name, _ := sqlName(tokens[2:])
		return name, name != ""
	case startsSQL(tokens, "update"):
		name, _ := sqlName(tokens[1:])
		return name, name != ""
	case startsSQL(tokens, "select", "setval", "(", "pg_get_serial_sequence", "("):
		// A PostgreSQL rebuild that renumbers rows moves the table's own
		// sequence: SELECT setval(pg_get_serial_sequence('<table>', ...
		if len(tokens) > 5 && len(tokens[5]) > 2 && tokens[5][0] == '\'' {
			name := strings.Trim(tokens[5], "'")
			return name, sqlIdentifier.MatchString(name)
		}
	case startsSQL(tokens, "create", "index"), startsSQL(tokens, "create", "unique", "index"):
		rest := skipSQL(skipSQL(tokens[2:], "index"), "concurrently")
		_, rest = sqlName(skipSQL(rest, "if", "not", "exists"))
		if startsSQL(rest, "on") {
			name, _ := sqlName(skipSQL(rest[1:], "only"))
			return name, name != ""
		}
	}
	return "", false
}

func addColumn(tokens []string) bool {
	if !startsSQL(tokens, "add") {
		return false
	}
	name, rest := sqlName(skipSQL(skipSQL(tokens[1:], "column"), "if", "not", "exists"))
	if name == "" || len(rest) == 0 || slices.Contains([]string{"constraint", "check", "unique", "primary", "foreign", "exclude"}, name) {
		return false
	}
	words := topLevel(rest)
	if i := slices.Index(words, "constraint"); i >= 0 && nullableReference(rest[:i], rest[i+1:]) {
		rest, words = rest[:i], words[:i]
	}
	for _, word := range []string{"check", "unique", "references", "primary", "constraint", "generated", "identity", "as", "autoincrement", "collate"} {
		if slices.Contains(words, word) {
			return false
		}
	}
	if i := slices.Index(words, "default"); i >= 0 && !literalDefault(rest[i+1:]) {
		return false
	}
	for i := range words {
		if startsSQL(words[i:], "not", "null") {
			i := slices.Index(words, "default")
			return i >= 0 && rest[i+1] != "null" && !startsSQL(rest[i+1:], "(", "null")
		}
	}
	return true
}

// A new explicitly nullable column with no default leaves all old writes
// valid. SET NULL also preserves referencing rows when the parent is deleted.
func nullableReference(column, constraint []string) bool {
	if len(column) < 2 || column[len(column)-1] != "null" ||
		slices.Contains(topLevel(column), "not") || slices.Contains(topLevel(column), "default") {
		return false
	}
	name, rest := sqlName(constraint)
	if name == "" || !startsSQL(rest, "references") {
		return false
	}
	table, rest := sqlName(rest[1:])
	if table == "" || !startsSQL(rest, "(") {
		return false
	}
	key, rest := sqlName(rest[1:])
	return key != "" && slices.Equal(rest, []string{")", "on", "delete", "set", "null"})
}

var sqlIdentifier = regexp.MustCompile(`^[a-z_][a-z_0-9$]*$`)
var sqlNumber = regexp.MustCompile(`^\d+(\.\d+)?$`)

func literalDefault(tokens []string) bool {
	// Atlas writes SQLite defaults as a parenthesised literal: DEFAULT ('').
	if len(tokens) >= 3 && tokens[0] == "(" {
		end := slices.Index(tokens, ")")
		if end < 2 || !literalDefault(tokens[1:end]) {
			return false
		}
		return end == len(tokens)-1 || startsSQL(tokens[end+1:], "not", "null") || startsSQL(tokens[end+1:], "null")
	}
	tokens = skipSQL(skipSQL(tokens, "+"), "-")
	if len(tokens) == 0 {
		return false
	}
	literal := tokens[0]
	return (sqlNumber.MatchString(literal) || strings.HasPrefix(literal, "'") ||
		literal == "null" || literal == "true" || literal == "false") &&
		(len(tokens) == 1 || startsSQL(tokens[1:], "not", "null") || startsSQL(tokens[1:], "null"))
}

func startsSQL(tokens []string, prefix ...string) bool {
	return len(tokens) >= len(prefix) && slices.Equal(tokens[:len(prefix)], prefix)
}

func skipSQL(tokens []string, prefix ...string) []string {
	if startsSQL(tokens, prefix...) {
		return tokens[len(prefix):]
	}
	return tokens
}

func sqlName(tokens []string) (string, []string) {
	if len(tokens) == 0 {
		return "", tokens
	}
	name := tokens[0]
	switch {
	case len(name) > 2 && (name[0] == '"' || name[0] == '`' || name[0] == '['):
		name = name[1 : len(name)-1]
	case !sqlIdentifier.MatchString(name):
		return "", tokens
	}
	if startsSQL(tokens[1:], ".") {
		next, rest := sqlName(tokens[2:])
		if next == "" {
			return "", tokens
		}
		return name + "." + next, rest
	}
	return name, tokens[1:]
}

// Keep positions aligned while masking expressions and type parameters.
func topLevel(tokens []string) []string {
	level := 0
	result := make([]string, len(tokens))
	for i, token := range tokens {
		if token == ")" {
			level--
		}
		if level == 0 {
			result[i] = token
		}
		if token == "(" {
			level++
		}
	}
	return result
}
