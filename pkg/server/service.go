// Package server hosts the Gin HTTP/TLS controller exposing the RevCat GraphQL
// API, REST CRUD API, Markdown search-ranking evaluator, and Swagger UI.
package server

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"strings"
	"time"

	"emperror.dev/errors"
	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/je4/revcat/v2/config"
	_ "github.com/je4/revcat/v2/docs"
	"github.com/je4/revcat/v2/pkg/resolver"
	"github.com/je4/utils/v2/pkg/zLogger"
	swaggerFiles "github.com/swaggo/files"
	ginSwagger "github.com/swaggo/gin-swagger"
)

func setContextValue(c *gin.Context, key resolver.ContextKey, val any) {
	ctx := context.WithValue(c.Request.Context(), key, val)
	c.Request = c.Request.WithContext(ctx)
}

// extractBearerToken parses the token portion of an "Authorization: Bearer <token>"
// header value.
func extractBearerToken(authString string, logger zLogger.ZLogger) (string, error) {
	if authString == "" {
		logger.Info().Msg("no authorization header")
		return "", errors.New("no authorization header")
	}
	if !strings.HasPrefix(authString, "Bearer ") {
		logger.Info().Msgf("authorization '%s' header has wrong type", authString)
		return "", fmt.Errorf("authorization '%s' header has wrong type", authString)
	}
	return authString[7:], nil
}

// validateJWT verifies an HMAC-signed JWT (HS256/HS384/HS512) with required exp
// and iat claims, a 5-second clock leeway, and an optional maximum lifetime.
func validateJWT[T jwt.Claims](tokenString, key string, claims T, maxAge time.Duration, logger zLogger.ZLogger) (T, error) {
	token, err := jwt.ParseWithClaims(tokenString, claims, func(token *jwt.Token) (any, error) {
		return []byte(key), nil
	}, jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg(), jwt.SigningMethodHS384.Alg(), jwt.SigningMethodHS512.Alg()}), jwt.WithLeeway(5*time.Second), jwt.WithExpirationRequired(), jwt.WithIssuedAt())
	if err != nil {
		logger.Info().Err(err).Msg("cannot parse token")
		return claims, fmt.Errorf("cannot parse token: %w", err)
	}
	if !token.Valid {
		logger.Info().Msg("invalid token")
		return claims, errors.New("invalid token")
	}
	c, ok := token.Claims.(T)
	if !ok {
		logger.Info().Msg("invalid claims")
		return claims, errors.New("invalid claims")
	}
	exp, err := c.GetExpirationTime()
	if err != nil || exp == nil {
		logger.Info().Err(err).Msg("cannot get expiration time")
		return claims, fmt.Errorf("cannot get expiration time: %w", err)
	}
	iat, err := c.GetIssuedAt()
	if err != nil || iat == nil {
		logger.Info().Err(err).Msg("cannot get issued at time")
		return claims, fmt.Errorf("cannot get issued at time: %w", err)
	}
	if maxAge > 0 && iat.Time.Add(maxAge).Before(exp.Time) {
		logger.Info().Msgf("token has more lifetime than allowed (%s)", maxAge.String())
		return claims, fmt.Errorf("token has more lifetime than allowed (%s)", maxAge.String())
	}
	return c, nil
}

// NewController builds a Gin-based HTTP/TLS Controller wired with Swagger UI
// (/swagger/*any), JWT-protected REST routes (/rest/*), and API-key/JWT
// protected GraphQL routes (/graphql/).
func NewController(localAddr, externalAddr string, cert *tls.Certificate, serverResolver resolver.Resolver, clients map[string]*config.Client, syncJWTKey string, logger zLogger.ZLogger) *Controller {
	// for faster access
	clientByApiKey := make(map[string]*config.Client, len(clients))
	clientByName := make(map[string]*config.Client, len(clients))
	for name, client := range clients {
		if client == nil {
			continue
		}
		if client.Name == "" {
			client.Name = name
		}
		logger.Debug().Msgf("adding client %s with apikey '%s'", name, client.Apikey.String())
		clientByApiKey[string(client.Apikey)] = client
		clientByName[name] = client
	}

	ctrl := &Controller{
		localAddr:    localAddr,
		externalAddr: externalAddr,
		srv:          nil,
		cert:         cert,
		logger:       logger,
		resolver:     serverResolver,
		clientByName: clientByName,
	}
	router := gin.Default()
	router.GET("/swagger/*any", ginSwagger.WrapHandler(swaggerFiles.Handler, ginSwagger.InstanceName("revcat")))

	restRouter := router.Group("/rest")
	restRouter.Use(cors.Default())
	restRouter.Use(restAuthMiddleware(syncJWTKey, logger))
	restRouter.GET("/item/:signature", ctrl.getSignature)
	restRouter.POST("/item/:signature", ctrl.updateSignature)
	restRouter.DELETE("/item/:signature", ctrl.deleteSignature)
	restRouter.GET("/search/*query", ctrl.searchMarkdown)

	router.GET("/graphql/", playgroundHandler())

	subRouter := router.Group("/graphql")
	subRouter.Use(cors.Default())
	subRouter.Use(graphqlAuthMiddleware(clientByApiKey, logger))

	subRouter.POST("/", graphqlHandler(serverResolver, logger))

	var tlsConfig *tls.Config
	if ctrl.cert != nil {
		tlsConfig = &tls.Config{
			Certificates: []tls.Certificate{*ctrl.cert},
		}
	}
	ctrl.srv = &http.Server{
		Addr:      ctrl.localAddr,
		Handler:   router,
		TLSConfig: tlsConfig,
	}
	return ctrl
}

// Controller manages the lifecycle and HTTP handler of the RevCat server.
type Controller struct {
	localAddr    string
	externalAddr string
	srv          *http.Server
	cert         *tls.Certificate
	logger       zLogger.ZLogger
	resolver     resolver.Resolver
	clientByName map[string]*config.Client
}

// Handler returns the underlying http.Handler configured on the server, or nil
// if the server has not been initialized.
func (ctrl *Controller) Handler() http.Handler {
	if ctrl.srv != nil {
		return ctrl.srv.Handler
	}
	return nil
}

// Start launches the HTTP or HTTPS listener in a background goroutine.
func (ctrl *Controller) Start() error {
	go func() {
		if ctrl.srv.TLSConfig == nil {
			fmt.Printf("starting server at http://%s\n", ctrl.localAddr)
			fmt.Printf("starting server at http://%s/swagger/index.html\n", ctrl.localAddr)
			if err := ctrl.srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
				// unexpected error. port in use?
				ctrl.logger.Error().Err(err).Msgf("server on '%s' ended", ctrl.localAddr)
			}
		} else {
			fmt.Printf("starting server at https://%s\n", ctrl.localAddr)
			fmt.Printf("starting server at https://%s/swagger/index.html\n", ctrl.localAddr)
			if err := ctrl.srv.ListenAndServeTLS("", ""); !errors.Is(err, http.ErrServerClosed) {
				// unexpected error. port in use?
				ctrl.logger.Error().Err(err).Msgf("server on '%s' ended", ctrl.localAddr)
			}
		}
		// always returns error. ErrServerClosed on graceful close
	}()

	return nil
}

// Stop gracefully shuts down the HTTP server with a 10-second timeout.
func (ctrl *Controller) Stop() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return ctrl.srv.Shutdown(ctx)
}
