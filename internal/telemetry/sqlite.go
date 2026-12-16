package telemetry

import (
	"context"
	"database/sql/driver"
)

// SQLiteConnector wraps a modernc SQLite connector when tracing is enabled.
func SQLiteConnector(connector driver.Connector) driver.Connector {
	return sqliteConnector{Connector: connector, queries: queryTracer{system: "sqlite", rate: databaseSampleRate}}
}

type sqliteConnector struct {
	driver.Connector
	queries queryTracer
}

// Preserve the modernc driver's optional connection interfaces through the
// wrapper so database/sql retains session validation, ping and cancellation.
type sqliteDriverConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
	driver.SessionResetter
	driver.Validator
}

func (connector sqliteConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := connector.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return sqliteConn{sqliteDriverConn: conn.(sqliteDriverConn), queries: connector.queries}, nil
}

type sqliteConn struct {
	sqliteDriverConn
	queries queryTracer
}

func (conn sqliteConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (result driver.Result, err error) {
	ctx, span := conn.queries.start(ctx, query)
	if span != nil {
		defer func() { End(span, err) }()
	}
	return conn.sqliteDriverConn.ExecContext(ctx, query, args)
}

func (conn sqliteConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (rows driver.Rows, err error) {
	ctx, span := conn.queries.start(ctx, query)
	if span != nil {
		defer func() { End(span, err) }()
	}
	return conn.sqliteDriverConn.QueryContext(ctx, query, args)
}

func (conn sqliteConn) Prepare(query string) (driver.Stmt, error) {
	return conn.PrepareContext(context.Background(), query)
}

func (conn sqliteConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	stmt, err := conn.sqliteDriverConn.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	return sqliteStmt{sqliteDriverStmt: stmt.(sqliteDriverStmt), query: query, queries: conn.queries}, nil
}

type sqliteDriverStmt interface {
	driver.Stmt
	driver.StmtExecContext
	driver.StmtQueryContext
}

type sqliteStmt struct {
	sqliteDriverStmt
	query   string
	queries queryTracer
}

func (stmt sqliteStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (result driver.Result, err error) {
	ctx, span := stmt.queries.start(ctx, stmt.query)
	if span != nil {
		defer func() { End(span, err) }()
	}
	return stmt.sqliteDriverStmt.ExecContext(ctx, args)
}

func (stmt sqliteStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (rows driver.Rows, err error) {
	ctx, span := stmt.queries.start(ctx, stmt.query)
	if span != nil {
		defer func() { End(span, err) }()
	}
	return stmt.sqliteDriverStmt.QueryContext(ctx, args)
}
