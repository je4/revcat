// Command revcat runs the RevCat HTTPS/TLS server exposing the GraphQL API,
// REST CRUD API, Markdown search-ranking evaluator, and Swagger UI.
//
// @title          RevCat REST API
// @version        2.0
// @description    RevCat Catalog and Item Resolver REST API.
// @BasePath       /rest
// @securityDefinitions.apikey BearerAuth
// @in             header
// @name           Authorization
// @description    Type "Bearer" followed by a space and JWT token.
package main

import (
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/http/httputil"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/dgraph-io/badger/v4"
	elasticsearch "github.com/elastic/go-elasticsearch/v8"
	"github.com/je4/revcat/v2/config"
	"github.com/je4/revcat/v2/data/certs"
	"github.com/je4/revcat/v2/pkg/resolver"
	"github.com/je4/revcat/v2/pkg/server"
	"github.com/je4/utils/v2/pkg/zLogger"
	"github.com/rs/zerolog"
)

var configfile = flag.String("config", "", "location of toml configuration file")
var local = flag.Bool("local", false, "run with local badger database")

type LoggingHttpElasticClient struct {
	rt http.RoundTripper
}

func (l LoggingHttpElasticClient) RoundTrip(request *http.Request) (*http.Response, error) {
	// Log the http request dump
	requestDump, err := httputil.DumpRequest(request, true)
	if err != nil {
		fmt.Println(err)
	}
	fmt.Println("reqDump: " + string(requestDump))
	return l.rt.RoundTrip(request)
}

func main() {

	flag.Parse()

	var cfgFS fs.FS
	var cfgFile string
	if *configfile != "" {
		cfgFS = os.DirFS(filepath.Dir(*configfile))
		cfgFile = filepath.Base(*configfile)
	} else {
		cfgFS = config.ConfigFS
		cfgFile = "revcat.toml"
	}

	conf := &config.RevCatConfig{
		LogFile:      "",
		LogLevel:     "DEBUG",
		LocalAddr:    "localhost:81",
		ExternalAddr: "http://localhost:81/graphql",
		Client:       []*config.Client{},
		ElasticSearch: config.ElasticSearchConfig{
			Debug: false,
		},
	}

	if err := config.LoadRevCatConfig(cfgFS, cfgFile, conf); err != nil {
		log.Fatalf("cannot load toml from [%v] %s: %v", cfgFS, cfgFile, err)
	}

	// create logger instance
	var out io.Writer = os.Stdout
	if conf.LogFile != "" {
		fp, err := os.OpenFile(conf.LogFile, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0644)
		if err != nil {
			log.Fatalf("cannot open logfile %s: %v", conf.LogFile, err)
		}
		defer func() { _ = fp.Close() }()
		out = fp
	}

	output := zerolog.ConsoleWriter{Out: out, TimeFormat: time.RFC3339}
	_logger := zerolog.New(out).With().Timestamp().Logger().Output(output)
	_logger = _logger.Level(zLogger.LogLevel(conf.LogLevel))
	var logger zLogger.ZLogger = &_logger

	elasticConfig := elasticsearch.Config{
		APIKey:    string(conf.ElasticSearch.ApiKey),
		Addresses: conf.ElasticSearch.Endpoint,

		// Retry on 429 TooManyRequests statuses
		//
		RetryOnStatus: []int{502, 503, 504, 429},

		// Retry up to 5 attempts
		//
		MaxRetries: 5,

		//Logger: &elastictransport.ColorLogger{Output: os.Stdout},
		//		Transport: doer,
	}
	if conf.ElasticSearch.Debug {
		elasticConfig.Transport = LoggingHttpElasticClient{
			rt: &http.Transport{
				TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
			},
		}
	}
	elastic, err := elasticsearch.NewTypedClient(elasticConfig)
	if err != nil {
		logger.Fatal().Err(err).Msg("cannot create elasticsearch client")
	}

	var cert *tls.Certificate
	if conf.TLSCert != "" {
		c, err := tls.LoadX509KeyPair(conf.TLSCert, conf.TLSKey)
		if err != nil {
			logger.Fatal().Msgf("cannot load tls certificate: %v", err)
		}
		cert = &c
	} else {
		certBytes, err := fs.ReadFile(certs.CertFS, "localhost.cert.pem")
		if err != nil {
			logger.Fatal().Msgf("cannot read internal cert")
		}
		keyBytes, err := fs.ReadFile(certs.CertFS, "localhost.key.pem")
		if err != nil {
			logger.Fatal().Msgf("cannot read internal key")
		}
		c, err := tls.X509KeyPair(certBytes, keyBytes)
		if err != nil {
			logger.Fatal().Msgf("cannot create internal cert")
		}
		cert = &c
	}

	var serverResolver resolver.Resolver
	if !*local {
		serverResolver = resolver.NewElasticResolver(elastic, conf.ElasticSearch.Index, conf.Client, conf.ElasticSearch.SearchWeights, conf.ElasticSearch.FieldWeights, logger)
	} else {
		options := badger.DefaultOptions(conf.Badger)
		if runtime.GOOS != "windows" {
			options.ReadOnly = true
		}
		db, err := badger.Open(options)
		if err != nil {
			logger.Panic().Err(err).Msg("cannot open badger database")
		}
		defer func() { _ = db.Close() }()
		serverResolver = resolver.NewBadgerResolver(logger, db)
	}

	ctrl := server.NewController(conf.LocalAddr, conf.ExternalAddr, cert, serverResolver, conf.Client, conf.SyncJWTKey.String(), logger)
	if err := ctrl.Start(); err != nil {
		logger.Fatal().Err(err).Msg("cannot start server")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	fmt.Println("press ctrl+c to stop server")
	<-ctx.Done()
	fmt.Println("shutting down server...")

	if err := ctrl.Stop(); err != nil {
		logger.Fatal().Msgf("cannot stop server: %v", err)
	}
}
