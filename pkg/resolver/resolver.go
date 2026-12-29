// Package resolver defines the catalog Resolver interface and provides
// Elasticsearch and BadgerDB implementations.
package resolver

import (
	"context"

	"github.com/je4/revcat/v2/pkg/sourcetype"
	"github.com/je4/revcat/v2/tools/graph/model"
)

// Resolver abstracts search, entry retrieval, reference expansion, and CRUD
// persistence over catalog metadata backends.
type Resolver interface {
	// Search executes a catalog search with optional facets, filters, vector
	// similarity, pagination, and sorting.
	Search(ctx context.Context, searchType string, query string, facets []*model.InFacet, filter []*model.InFilter, vector []float64, first *int, size *int, cursor *string, sort []*model.SortField) (*model.SearchResult, error)

	// MediathekEntries loads full catalog entries for the given signatures.
	MediathekEntries(ctx context.Context, signatures []string) ([]*model.MediathekFullEntry, error)

	// ReferencesFull resolves referenced entries for the given MediathekFullEntry.
	ReferencesFull(ctx context.Context, obj *model.MediathekFullEntry) ([]*model.MediathekBaseEntry, error)

	// LoadEntries retrieves raw SourceData records by signature/ID.
	LoadEntries(ctx context.Context, signatures []string) ([]sourcetype.SourceData, error)
	// StoreEntry creates or overwrites the catalog entry stored under signature.
	StoreEntry(ctx context.Context, signature string, data *sourcetype.SourceData) error
	// DeleteEntry removes the catalog entry stored under signature.
	DeleteEntry(ctx context.Context, signature string) error
}
