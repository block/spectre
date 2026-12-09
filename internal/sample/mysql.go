package sample

import (
	"context"
	"crypto/rand"
	"database/sql"
	"net/http"
	"strings"

	"connectrpc.com/connect/v2"
	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/go-sql-driver/mysql"
	"go.jetify.com/typeid"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/logger"
	samplepb "github.com/block/spectre/internal/sample/pb"
)

// OpenMySQL opens the sample database at address, host:port or unix:<path>, as
// a service reaches the MySQL listener of a SPECTRE proxy, which accepts any user.
func OpenMySQL(address string) (*sql.DB, error) {
	config := mysql.NewConfig()
	config.User, config.DBName, config.Net, config.Addr = "sample", "sample", "tcp", address
	if path, ok := strings.CutPrefix(address, "unix:"); ok {
		config.Net, config.Addr = "unix", path
	}
	// The proxy pairs only text statements, so values are written into them.
	config.InterpolateParams = true
	connector, err := mysql.NewConnector(config)
	if err != nil {
		return nil, errors.Wrap(err, "configure MySQL")
	}
	return sql.OpenDB(connector), nil
}

// selectUsers reads users from database. Revised, it reads them in UTC and with LIMIT 1
// on a lookup by ID, which the sample scripts normalise.
func selectUsers(ctx context.Context, database *sql.DB, revised bool, id Option[string]) ([]*samplepb.User, error) {
	// One connection runs both statements, because the time zone is a session setting.
	conn, err := database.Conn(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "connect to MySQL")
	}
	defer conn.Close()
	lookup := "SELECT data FROM users WHERE id = ?"
	if revised {
		// The proxy never pairs a SET statement, so it needs no request ID.
		if _, err := conn.ExecContext(ctx, "SET time_zone = '+00:00'"); err != nil {
			return nil, errors.Wrap(err, "set time zone")
		}
		lookup += " LIMIT 1"
	}
	comment := callComment(ctx)
	var rows *sql.Rows
	if want, ok := id.Get(); ok {
		rows, err = conn.QueryContext(ctx, lookup+comment, want)
	} else {
		rows, err = conn.QueryContext(ctx, "SELECT data FROM users ORDER BY position"+comment)
	}
	if err != nil {
		return nil, errors.Wrap(err, "select users")
	}
	defer rows.Close()
	users := []*samplepb.User{}
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return nil, errors.Wrap(err, "read user")
		}
		user := &samplepb.User{}
		if err := protojson.Unmarshal(data, user); err != nil {
			return nil, errors.Wrap(err, "decode user")
		}
		users = append(users, user)
	}
	return users, errors.Wrap(rows.Err(), "read users")
}

// MySQLDiverge serves GET /_diverge/mysql by looking up a random user ID in
// database, so the services send different statements.
func MySQLDiverge(database *sql.DB) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		ctx := request.Context()
		// It reads a table because the proxy answers a SELECT of constants itself, unpaired.
		statement := "SELECT COUNT(*) FROM users WHERE id = ?" + requestComment(request.Header.Values("Baggage"))
		var count int
		if err := database.QueryRowContext(ctx, statement, rand.Text()).Scan(&count); err != nil {
			// The proxy fails a divergent candidate's statement, so its response diverges too.
			logger.FromContext(ctx).WarnContext(ctx, "Diverging statement failed", "error", err)
			writeJSON(writer, http.StatusBadGateway, &GetDivergeMySQLResponse{})
			return
		}
		writeJSON(writer, http.StatusOK, &GetDivergeMySQLResponse{})
	}
}

// callComment names the SPECTRE request of the Connect call ctx serves.
func callComment(ctx context.Context) string {
	call, ok := connect.CallInfoForServerContext(ctx)
	if !ok {
		return ""
	}
	return requestComment(call.RequestHeader().Values("Baggage"))
}

// requestComment names the SPECTRE request in baggage, as services under SPECTRE
// must. Only a valid ID is written into the statement.
func requestComment(baggage []string) string {
	for _, line := range baggage {
		for member := range strings.SplitSeq(line, ",") {
			key, value, _ := strings.Cut(member, "=")
			value, _, _ = strings.Cut(value, ";")
			id, err := typeid.Parse[engine.RequestID](strings.TrimSpace(value))
			if strings.TrimSpace(key) == engine.RequestIDKey && err == nil {
				return " /* " + id.String() + " */"
			}
		}
	}
	return ""
}
