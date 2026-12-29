// Package graph contains the gqlgen-generated GraphQL schema execution layer
// and thin resolver delegations backed by pkg/resolver.
package graph

import (
	"github.com/je4/revcat/v2/pkg/resolver"
	"github.com/je4/utils/v2/pkg/zLogger"
)

// This file will not be regenerated automatically.
//
// It serves as dependency injection for your app, add any dependencies you require here.

// NewResolver constructs the root GraphQL Resolver delegating to serverResolver.
func NewResolver(serverResolver resolver.Resolver, logger zLogger.ZLogger) *Resolver {
	r := &Resolver{
		logger:         logger,
		serverResolver: serverResolver,
	}
	return r
}

// Resolver holds dependencies injected into generated GraphQL field resolvers.
type Resolver struct {
	serverResolver resolver.Resolver
	//	elastic     *elasticsearch.TypedClient
	logger zLogger.ZLogger
	//	index       string
	//	objectCache gcache.Cache
	//	client      map[string]*config.Client
}
