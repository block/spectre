package main

import (
	"context"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/grpcreflect/v2"
	"github.com/alecthomas/errors"
	"github.com/alecthomas/kong"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal"
	"github.com/block/spectre/internal/httpservice"
	"github.com/block/spectre/internal/logger"
	"github.com/block/spectre/internal/netaddr"
	"github.com/block/spectre/internal/sample"
	"github.com/block/spectre/internal/sample/pb/samplepbconnect"
)

func main() {
	var cli struct {
		Log     logger.Config    `embed:"" prefix:"log-"`
		Version kong.VersionFlag `help:"Print the version and exit."`
		Listen  string           `default:"127.0.0.1:50051" help:"Address for the plaintext Connect server: host:port, or unix:<path|@abstract>."`
		Data    string           `default:"internal/sample/testdata/users.json" type:"existingfile" help:"ProtoJSON sample users, served unless --users-mysql is set."`
		// UsersMySQL usually points at a SPECTRE proxy's MySQL listener.
		UsersMySQL   string `name:"users-mysql" placeholder:"ADDRESS" help:"Read users from the sample database of the MySQL server at this address: host:port or unix:<path>."`
		RevisedMySQL bool   `name:"revised-mysql" help:"With --users-mysql, read users under a UTC session time zone and with LIMIT 1 on a lookup by ID. The sample scripts normalise both."`
		Weather      string `default:"internal/sample/testdata/weather.json" type:"existingfile" help:"Sample weather, keyed by location."`
		Revision     string `default:"${version}" help:"Revision reported by the raw HTTP status endpoint."`
		// Forecasts enables dependency mode, usually pointing at an egress listener.
		Forecasts     string `placeholder:"URL" help:"Fetch forecasts from a forecast provider at this URL: http, https, h2c, http+unix:<socket>, or h2c+unix:<socket>. Unset serves local forecasts."`
		ForecastsHost string `default:"forecasts.example" help:"Host name sent to the forecast provider."`
	}
	cli.Log = logger.NewConfig()
	kctx := kong.Parse(&cli, kong.Vars{"version": internal.Version})
	// The reference and candidate share this binary, so the revision tells their logs apart.
	log := logger.New(cli.Log, os.Stderr).With("revision", cli.Revision)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx = logger.WithLogger(ctx, log)
	var service *sample.Service
	mysqlDiverge := None[http.HandlerFunc]()
	if cli.UsersMySQL != "" {
		database, err := sample.OpenMySQL(cli.UsersMySQL)
		kctx.FatalIfErrorf(err)
		defer database.Close()
		service = sample.NewMySQL(database, cli.RevisedMySQL)
		mysqlDiverge = Some(sample.MySQLDiverge(database))
	} else {
		data, err := os.ReadFile(cli.Data)
		kctx.FatalIfErrorf(errors.Wrap(err, "read sample users"))
		service, err = sample.New(data)
		kctx.FatalIfErrorf(err)
	}
	weatherData, err := os.ReadFile(cli.Weather)
	kctx.FatalIfErrorf(errors.Wrap(err, "read sample weather"))
	forecasts := None[*sample.ForecastClient]()
	if cli.Forecasts != "" {
		provider, err := netaddr.ParseBackend(cli.Forecasts)
		kctx.FatalIfErrorf(errors.Wrap(err, "parse forecast provider"))
		target, ok := provider.URL().Get()
		if !ok {
			kctx.Fatalf("forecast provider %q is not a backend", cli.Forecasts)
		}
		transport := httpservice.NewTransport(httpservice.NewTransportConfig())
		defer transport.CloseIdleConnections()
		forecasts = Some(sample.NewForecastClient(target, cli.ForecastsHost, transport.ForBackend(provider)))
	}
	weather, err := sample.NewWeather(weatherData, cli.Revision, forecasts)
	kctx.FatalIfErrorf(err)
	listener, err := netaddr.ParseListen(cli.Listen).Listen(ctx)
	kctx.FatalIfErrorf(errors.Wrap(err, "listen for Connect requests"))
	mux := http.NewServeMux()
	server := connect.NewServer()
	samplepbconnect.RegisterUserServiceHandler(server, service)
	grpcreflect.Register(server)
	connecthttp.Mount(mux, server)
	mux.HandleFunc("GET /api/v1/forecast", weather.GetForecast)
	mux.HandleFunc("GET /v2/forecast", weather.GetForecastV2)
	mux.HandleFunc("GET /_status", weather.GetStatus)
	mux.HandleFunc("GET /_diverge", weather.GetDiverge)
	if diverge, ok := mysqlDiverge.Get(); ok {
		mux.HandleFunc("GET /_diverge/mysql", diverge)
	}
	sampleServer := sample.NewServer(mux)
	log.InfoContext(ctx, "Sample Connect server listening", "address", listener.Addr().String())
	kctx.FatalIfErrorf(errors.Wrap(sampleServer.Serve(ctx, listener), "serve sample Connect"))
}
