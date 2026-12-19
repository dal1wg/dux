package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"

	"github.com/go-sql-driver/mysql"
)

// DBTX is the subset of *sql.DB, *sql.Conn and *sql.Tx used by repositories.
type DBTX interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Sentinel errors shared by repositories.
var (
	ErrNotFound = errors.New("store: not found")
	ErrConflict = errors.New("store: conflict")
)

// Rebind converts '?' placeholders into PostgreSQL positional placeholders
// ($1, $2, ...) while leaving quoted literals untouched. Queries are written
// once with '?' and rebound per dialect.
func Rebind(driver Driver, query string) string {
	if driver != DriverPostgres {
		return query
	}
	var b strings.Builder
	b.Grow(len(query) + 16)
	arg := 1
	var quote byte
	for i := 0; i < len(query); i++ {
		c := query[i]
		if quote != 0 {
			b.WriteByte(c)
			if c == '\\' && quote == '\'' && i+1 < len(query) {
				i++
				b.WriteByte(query[i])
				continue
			}
			if c == quote {
				if i+1 < len(query) && query[i+1] == quote {
					i++
					b.WriteByte(query[i])
					continue
				}
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"', '`':
			quote = c
			b.WriteByte(c)
		case '?':
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(arg))
			arg++
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func isUniqueViolation(driver Driver, err error) bool {
	if err == nil {
		return false
	}
	switch driver {
	case DriverMySQL:
		var me *mysql.MySQLError
		if errors.As(err, &me) {
			return me.Number == 1062
		}
		return strings.Contains(strings.ToLower(err.Error()), "duplicate entry")
	case DriverPostgres:
		msg := strings.ToLower(err.Error())
		return strings.Contains(msg, "23505") || strings.Contains(msg, "duplicate key value")
	default:
		return false
	}
}

func isNoRows(err error) bool {
	return errors.Is(err, sql.ErrNoRows)
}
