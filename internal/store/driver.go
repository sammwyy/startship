package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

// pgConnector wraps the pgx connector so queries keep the portable `?`
// placeholder style and arguments match the schema's integer booleans.
type pgConnector struct{ inner driver.Connector }

func (c pgConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &pgConn{Conn: conn}, nil
}

func (c pgConnector) Driver() driver.Driver { return c.inner.Driver() }

// pgConn guards every statement inside a transaction with a savepoint, so a
// failed statement (such as a unique conflict the caller handles) leaves the
// transaction usable as it was before, instead of aborting it.
type pgConn struct {
	driver.Conn
	inTx bool
}

const (
	savepoint         = "SAVEPOINT startship_statement"
	releaseSavepoint  = "RELEASE SAVEPOINT startship_statement"
	rollbackSavepoint = "ROLLBACK TO SAVEPOINT startship_statement"
)

func (c *pgConn) Prepare(query string) (driver.Stmt, error) {
	return c.Conn.Prepare(rebind(query))
}

func (c *pgConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	return c.Conn.(driver.ConnPrepareContext).PrepareContext(ctx, rebind(query))
}

func (c *pgConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	c.inTx = true
	return &pgTx{Tx: tx, conn: c}, nil
}

type pgTx struct {
	driver.Tx
	conn *pgConn
}

func (t *pgTx) Commit() error {
	t.conn.inTx = false
	return t.Tx.Commit()
}

func (t *pgTx) Rollback() error {
	t.conn.inTx = false
	return t.Tx.Rollback()
}

func (c *pgConn) exec(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func (c *pgConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	query = rebind(query)
	if !c.inTx {
		return c.exec(ctx, query, args)
	}
	if _, err := c.exec(ctx, savepoint, nil); err != nil {
		return nil, err
	}
	result, err := c.exec(ctx, query, args)
	if err != nil {
		if _, rollbackErr := c.exec(ctx, rollbackSavepoint, nil); rollbackErr != nil {
			return nil, errors.Join(err, rollbackErr)
		}
		return nil, err
	}
	if _, err := c.exec(ctx, releaseSavepoint, nil); err != nil {
		return nil, err
	}
	return result, nil
}

// QueryContext reads the whole result before returning it. Callers iterate
// rows while issuing other statements on the same transaction, which a
// PostgreSQL connection cannot do with a result still streaming.
func (c *pgConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	query = rebind(query)
	guarded := c.inTx
	if guarded {
		if _, err := c.exec(ctx, savepoint, nil); err != nil {
			return nil, err
		}
	}
	rows, err := c.query(ctx, query, args)
	settle := releaseSavepoint
	if err != nil {
		settle = rollbackSavepoint
	}
	if guarded {
		if _, settleErr := c.exec(ctx, settle, nil); settleErr != nil {
			return nil, errors.Join(err, settleErr)
		}
	}
	return rows, err
}

func (c *pgConn) query(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
	if err != nil {
		return nil, err
	}
	out := &bufferedRows{columns: rows.Columns()}
	for {
		dest := make([]driver.Value, len(out.columns))
		if err := rows.Next(dest); err == io.EOF {
			break
		} else if err != nil {
			rows.Close()
			return nil, err
		}
		for i, v := range dest {
			switch x := v.(type) {
			case bool:
				// Booleans scan as 0/1 like the integer flags they are compared with.
				dest[i] = int64(0)
				if x {
					dest[i] = int64(1)
				}
			case []byte:
				dest[i] = append([]byte(nil), x...)
			}
		}
		out.rows = append(out.rows, dest)
	}
	return out, rows.Close()
}

type bufferedRows struct {
	columns []string
	rows    [][]driver.Value
}

func (r *bufferedRows) Columns() []string { return r.columns }
func (r *bufferedRows) Close() error      { r.rows = nil; return nil }

func (r *bufferedRows) Next(dest []driver.Value) error {
	if len(r.rows) == 0 {
		return io.EOF
	}
	copy(dest, r.rows[0])
	r.rows = r.rows[1:]
	return nil
}

// pgInt binds Go integers to integer, floating point and text parameters,
// mirroring SQLite's type affinity for columns that store numeric text.
type pgInt int64

func (i pgInt) Int64Value() (pgtype.Int8, error) {
	return pgtype.Int8{Int64: int64(i), Valid: true}, nil
}

func (i pgInt) Float64Value() (pgtype.Float8, error) {
	return pgtype.Float8{Float64: float64(i), Valid: true}, nil
}

func (i pgInt) TextValue() (pgtype.Text, error) {
	return pgtype.Text{String: strconv.FormatInt(int64(i), 10), Valid: true}, nil
}

func (c *pgConn) Ping(ctx context.Context) error { return c.Conn.(driver.Pinger).Ping(ctx) }

func (c *pgConn) ResetSession(ctx context.Context) error {
	if r, ok := c.Conn.(driver.SessionResetter); ok {
		return r.ResetSession(ctx)
	}
	return nil
}

func (c *pgConn) IsValid() bool {
	if v, ok := c.Conn.(driver.Validator); ok {
		return v.IsValid()
	}
	return true
}

func (c *pgConn) CheckNamedValue(v *driver.NamedValue) error {
	v.Value = normalizeArg(v.Value)
	return c.Conn.(driver.NamedValueChecker).CheckNamedValue(v)
}

// normalizeArg stores booleans as 0/1 integers and keeps text valid for
// PostgreSQL, which rejects NUL bytes and invalid UTF-8.
func normalizeArg(v any) any {
	switch x := v.(type) {
	case int:
		return pgInt(x)
	case int8:
		return pgInt(x)
	case int16:
		return pgInt(x)
	case int32:
		return pgInt(x)
	case int64:
		return pgInt(x)
	case uint8:
		return pgInt(x)
	case uint16:
		return pgInt(x)
	case uint32:
		return pgInt(x)
	case bool:
		if x {
			return pgInt(1)
		}
		return pgInt(0)
	case *bool:
		if x == nil {
			return nil
		}
		return normalizeArg(*x)
	case string:
		return cleanText(x)
	case *string:
		if x == nil {
			return nil
		}
		return cleanText(*x)
	}
	return v
}

func cleanText(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\uFFFD")
	}
	if strings.IndexByte(s, 0) >= 0 {
		s = strings.ReplaceAll(s, "\x00", "")
	}
	return s
}

var rebound sync.Map

// rebind rewrites `?` placeholders to PostgreSQL's `$n`, leaving quoted
// strings, identifiers, comments and dollar-quoted bodies untouched.
func rebind(query string) string {
	if strings.IndexByte(query, '?') < 0 {
		return query
	}
	if cached, ok := rebound.Load(query); ok {
		return cached.(string)
	}
	var b strings.Builder
	b.Grow(len(query) + 16)
	n := 0
	for i := 0; i < len(query); i++ {
		c := query[i]
		switch {
		case c == '?':
			n++
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(n))
			continue
		case c == '\'' || c == '"':
			end := i + 1
			for end < len(query) {
				if query[end] == c {
					if end+1 < len(query) && query[end+1] == c {
						end += 2
						continue
					}
					break
				}
				end++
			}
			b.WriteString(query[i:min(end+1, len(query))])
			i = end
			continue
		case c == '-' && i+1 < len(query) && query[i+1] == '-':
			end := strings.IndexByte(query[i:], '\n')
			if end < 0 {
				end = len(query) - i
			}
			b.WriteString(query[i : i+end])
			i += end - 1
			continue
		case c == '$':
			if tag, ok := dollarTag(query[i:]); ok {
				end := strings.Index(query[i+len(tag):], tag)
				if end < 0 {
					end = len(query) - i - len(tag)
				} else {
					end += len(tag)
				}
				b.WriteString(query[i : i+len(tag)+end])
				i += len(tag) + end - 1
				continue
			}
		}
		b.WriteByte(c)
	}
	out := b.String()
	rebound.Store(query, out)
	return out
}

func dollarTag(s string) (string, bool) {
	for i := 1; i < len(s); i++ {
		c := s[i]
		if c == '$' {
			return s[:i+1], true
		}
		if !(c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || i > 1 && c >= '0' && c <= '9') {
			return "", false
		}
	}
	return "", false
}

// IsUniqueViolation reports whether err is a primary key or unique constraint conflict.
func IsUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// IsConnectionError reports whether err means the database could not be
// reached yet, as opposed to a rejected login or a failed statement.
func IsConnectionError(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == "57P03"
	}
	var connectErr *pgconn.ConnectError
	return errors.As(err, &connectErr)
}
