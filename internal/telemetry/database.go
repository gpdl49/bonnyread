package telemetry

import (
	"context"
	"math/rand/v2"
	"strings"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

const databaseSampleRate = 0.01

type queryTracer struct {
	system string
	rate   float64
}

func (tracer queryTracer) start(ctx context.Context, statement string) (context.Context, trace.Span) {
	if rand.Float64() >= tracer.rate {
		return ctx, nil
	}
	ctx, span := Start(ctx, "db.query", trace.WithSpanKind(trace.SpanKindClient))
	if span.IsRecording() {
		span.SetAttributes(
			attribute.String("db.system.name", tracer.system),
			attribute.String("db.query.text", statementShape(statement, tracer.system == "postgresql")),
		)
	}
	return ctx, span
}

type dbQueryKey struct{}

type postgresQueries struct{ queryTracer }

// PostgresQueries provides a pgx query tracer for an enabled provider.
func PostgresQueries() pgx.QueryTracer {
	return postgresQueries{queryTracer{system: "postgresql", rate: databaseSampleRate}}
}

func (tracer postgresQueries) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ctx, span := tracer.start(ctx, data.SQL)
	if span == nil && ctx.Value(dbQueryKey{}) == nil {
		return ctx
	}
	// Shadow any enclosing query's marker, including when this query was
	// skipped. End must never finish an enclosing span.
	return context.WithValue(ctx, dbQueryKey{}, span)
}

func (postgresQueries) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if span, ok := ctx.Value(dbQueryKey{}).(trace.Span); ok {
		End(span, data.Err)
	}
}

// statementShape projects SQL onto a bounded set of structural tokens. It
// discards names, literals and comments, even when a query embeds them.
func statementShape(sql string, postgres bool) string {
	const limit = 160
	var shape strings.Builder
	for len(sql) > 0 && shape.Len() < limit {
		var token string
		switch c := sql[0]; {
		case c <= ' ':
			sql = sql[1:]
		case strings.HasPrefix(sql, "--"):
			_, sql, _ = strings.Cut(sql, "\n")
		case strings.HasPrefix(sql, "/*"):
			sql = sql[2:]
			depth := 1
			for len(sql) > 0 && depth > 0 {
				switch {
				case strings.HasPrefix(sql, "*/"):
					depth--
					sql = sql[2:]
				case postgres && strings.HasPrefix(sql, "/*"):
					depth++
					sql = sql[2:]
				default:
					sql = sql[1:]
				}
			}
		case c == '\'' || c == '"' || c == '`' || c == '[' && !postgres:
			sql = skipSQLQuote(sql)
			token = "?"
		case c == '$' && postgres:
			word := sqlWordLength(sql[1:]) + 1
			if word < len(sql) && sql[word] == '$' {
				_, sql, _ = strings.Cut(sql[word+1:], sql[:word+1])
			} else {
				sql = sql[word:]
			}
			token = "?"
		case c == '?' || c == '@' || c == ':' && !postgres || c == '$':
			sql = sql[1+sqlWordLength(sql[1:]):]
			token = "?"
		case strings.ContainsRune("(),.*=<>!+-/%;:|&^~#", rune(c)):
			sql = sql[1:]
			token = string(c)
		default:
			n := max(1, sqlWordLength(sql))
			word := strings.ToUpper(sql[:n])
			sql = sql[n:]
			switch word {
			case "SELECT", "INSERT", "UPDATE", "DELETE", "TRUNCATE", "WITH", "RECURSIVE", "CREATE",
				"ALTER", "DROP", "PRAGMA", "VACUUM", "INTO", "FROM", "JOIN", "LEFT", "RIGHT",
				"INNER", "OUTER", "ON", "WHERE", "AND", "OR", "IS", "IN", "AS", "NOT",
				"VALUES", "SET", "GROUP", "BY", "ORDER", "LIMIT", "OFFSET", "RETURNING",
				"UNION", "ALL", "DISTINCT", "CONFLICT", "DO", "FOR":
				token = word
			default:
				token = "?"
			}
		}
		if token != "" {
			if shape.Len()+len(token)+1 > limit {
				break
			}
			if shape.Len() > 0 {
				shape.WriteByte(' ')
			}
			shape.WriteString(token)
		}
	}
	return shape.String()
}

func sqlWordLength(sql string) int {
	for i := 0; i < len(sql); i++ {
		c := sql[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
			c >= '0' && c <= '9' || c == '_' || c >= 0x80) {
			return i
		}
	}
	return len(sql)
}

func skipSQLQuote(sql string) string {
	end := sql[0]
	if end == '[' {
		end = ']'
	}
	for i := 1; i < len(sql); i++ {
		if sql[i] == '\\' {
			// Stop projecting the statement at a dialect-dependent escape.
			return ""
		}
		if sql[i] != end {
			continue
		}
		if i+1 == len(sql) || sql[i+1] != end || end == ']' {
			return sql[i+1:]
		}
		i++
	}
	return ""
}
