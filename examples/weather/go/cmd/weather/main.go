// Command weather serves the weather service, the Go candidate that replaces
// the Python reference in the SPECTRE example migration.
package main //nolint:layout // the example's Procfile entry runs it, not a spectre launcher

import (
	"context"
	"database/sql"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"syscall"

	"github.com/alecthomas/errors"
	"github.com/alecthomas/kong"
	"github.com/go-sql-driver/mysql"

	"github.com/block/spectre/examples/weather/go/internal/weather"
)

func main() {
	var cli struct {
		Listen          string `default:"127.0.0.1:8080" help:"Address to serve HTTP on: host:port or unix:<path>."`
		Database        string `required:"" placeholder:"DSN" help:"MySQL data source name, such as weather@unix(/tmp/mysql.sock)/weather."`
		ForecastsURL    string `name:"forecasts-url" default:"http://forecasts.example" help:"Base URL of the forecast provider."`
		ForecastsSocket string `name:"forecasts-socket" placeholder:"PATH" help:"Unix socket to reach the forecast provider through, such as a SPECTRE egress listener."`
	}
	kctx := kong.Parse(&cli, kong.DefaultEnvars("WEATHER"))
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	database, err := openDatabase(cli.Database)
	kctx.FatalIfErrorf(err)
	defer database.Close()
	forecastsURL, err := url.Parse(cli.ForecastsURL)
	kctx.FatalIfErrorf(errors.Wrap(err, "parse forecast provider URL"))
	forecasts := weather.NewForecasts(forecastsURL, forecastTransport(cli.ForecastsSocket))
	listener, err := weather.Listen(ctx, cli.Listen)
	kctx.FatalIfErrorf(err)
	slog.InfoContext(ctx, "Weather service listening", "address", cli.Listen)
	server := weather.NewServer(forecasts, weather.NewLocations(database))
	kctx.FatalIfErrorf(server.Serve(ctx, listener))
}

// openDatabase opens dsn with the settings SPECTRE's MySQL egress needs.
//
//nolint:architecture // bootstrap helper
func openDatabase(dsn string) (*sql.DB, error) {
	config, err := mysql.ParseDSN(dsn)
	if err != nil {
		return nil, errors.Wrap(err, "parse database DSN")
	}
	// SPECTRE pairs only text statements, so the driver writes values into them.
	config.InterpolateParams = true
	config.ParseTime = true
	// The Python service's connections use the server's default collation, and
	// SPECTRE compares the session each statement runs under.
	config.Collation = "utf8mb4_0900_ai_ci"
	connector, err := mysql.NewConnector(config)
	if err != nil {
		return nil, errors.Wrap(err, "configure database")
	}
	return sql.OpenDB(connector), nil
}

// forecastTransport dials socket, when set, whatever host a request names.
//
//nolint:architecture // bootstrap helper
func forecastTransport(socket string) http.RoundTripper {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if socket != "" {
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", socket)
		}
	}
	return transport
}
