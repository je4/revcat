# API Reference

RevCat exposes a **GraphQL API**, a **REST API** (with OpenAPI/Swagger documentation), and a **Go REST Client** library.

## Endpoints Overview

| Path | Method | Auth | Description |
| :--- | :--- | :--- | :--- |
| `/graphql/` | `POST` | `Bearer <apikey>[.<jwt>]` | GraphQL query endpoint |
| `/graphql/` | `GET` | None | Interactive GraphQL Playground |
| `/rest/item/:signature` | `GET` | `Bearer <sync-jwt>` | Fetch a catalog item (`sourcetype.SourceData`) |
| `/rest/item/:signature` | `POST` | `Bearer <sync-jwt>` | Create or overwrite a catalog item |
| `/rest/item/:signature` | `DELETE` | `Bearer <sync-jwt>` | Delete a catalog item |
| `/rest/search/*query` | `GET` | `Bearer <sync-jwt>` | Compare target vs. baseline search rankings as Markdown |
| `/swagger/*any` | `GET` | None | Swagger UI (generated from `cmd/revcat/main.go` and `pkg/server/*.go`) |

---

## GraphQL API (`/graphql/`)

The schema is defined in `tools/graph/schema.graphqls` and served by `gqlgen`.

### Type Overview

```mermaid
classDiagram
    class Query {
        +search(input: SearchInput!, page: PageInput) SearchResult!
        +mediathekEntries(signatures) [MediathekFullEntry!]
    }
    class SearchResult {
        +totalCount Int!
        +pageInfo PageInfo!
        +edges [MediathekFullEntry!]!
        +facets [Facet!]!
    }
    class PageInfo {
        +hasNextPage Boolean!
        +hasPreviousPage Boolean!
        +startCursor String!
        +endCursor String!
    }
    class MediathekFullEntry {
        +id ID!
        +base MediathekBaseEntry!
        +notes [Note!]
        +abstract [MultiLangString!]
        +referencesFull [MediathekBaseEntry!]
        +extra [KeyValue!]
        +media [MediaList!]
        +score Float
    }
    class MediathekBaseEntry {
        +id ID!
        +signature String!
        +signatureOriginal String!
        +source String!
        +title [MultiLangString!]!
        +dateAdded String
        +person [Person!]
        +category [String!]
        +tags [String!]
        +acl [ACL!]
        +mediaCount [MediaCount!]
        +mediaVisible Boolean!
        +mediaProtected Boolean!
    }
    class Facet {
        +name String!
        +values [FacetValue!]
    }
    Query --> SearchResult
    Query --> MediathekFullEntry
    SearchResult --> PageInfo
    SearchResult --> MediathekFullEntry
    SearchResult --> Facet
    MediathekFullEntry --> MediathekBaseEntry
    MediathekFullEntry --> MediathekBaseEntry : referencesFull
```

### Root Queries

#### `search`

```graphql
search(input: SearchInput!, page: PageInput): SearchResult!

enum SearchType {
  ALL
  AUTHOR
  ESTATE
  TITLE
  FULLTEXT
  COLLECTION
  SIGNATURE
}

enum SortOrder {
  ASC
  DESC
}

input SearchInput {
  type: SearchType! = ALL
  query: String! = ""
  facets: [InFacet!]
  filter: [InFilter!]
  sort: [SortField!]
}

input PageInput {
  offset: Int
  size: Int
  cursor: String
}
```

Supported `SearchType` values:

| Value | Target Fields |
| :--- | :--- |
| `ALL` (default) | `defaultSearchFields` (`title`, `persons.name`, `collectiontitle`, `series`, `tags`, `category`, `abstract`, `notes.title`, `notes.note`, `media.*.fulltext`) |
| `AUTHOR` | `persons.name` |
| `ESTATE` | `collectiontitle` |
| `TITLE` | `title` |
| `FULLTEXT` | `abstract`, `notes.title`, `notes.note`, `media.*.fulltext` |
| `COLLECTION` | `collection` |
| `SIGNATURE` | `signature` |

#### `mediathekEntries`

```graphql
mediathekEntries(signatures: [String!]!): [MediathekFullEntry!]
```

Loads entries by signature via `LoadEntries` (uses the in-memory LRU cache in `ElasticResolver`) and filters results by the caller's `meta` ACL group membership.

### Filtering & Nested Fields

Filters use `InFilter`:

- **`boolTerm`**: `{ field: String!, and: Boolean = true, values: [String!] }`
- **`existsTerm`**: `{ field: String! }`

To target an Elasticsearch **nested** field, use bracket notation:

```text
[persons].role.keyword
[references].signature.keyword
```

Fields ending in `.keyword` generate exact `term` queries (or a single `terms` query for OR-semantics); all other fields generate full-text `match` queries.

In `InFacet`, `query` is optional (`InFilter`), and `InFacetTerm.exclude` is forwarded to Elasticsearch's `terms` aggregation `exclude` parameter. Facet field names are validated against `^(\[[a-zA-Z0-9_.]+\]\.)?[a-zA-Z0-9_.]+$`.

### Pagination Cursors

Cursors are Base64-encoded JSON objects (`{"from": 0, "size": 36}`). Passing `page.cursor` overrides `page.offset` and `page.size`. Defaults: `offset = 0`, `size = 36` (negative `size` resets to `25`). Limits: `size` is capped at `500`, and `offset + size` must not exceed `10000`. `endCursor` encodes `from + num` and `startCursor` encodes `max(from - num, 0)`.

### Sorting

`SortField` accepts `{ field: String!, order: SortOrder! = ASC }` (`ASC` | `DESC`). Field names are validated against `^[a-zA-Z0-9_.]*$`.

---

## REST API (`/rest/`)

All REST endpoints require `Authorization: Bearer <sync-jwt>`, where the token is signed with `syncjwtkey` (HS256/HS384/HS512) and has a lifetime ≤ 4 hours.

### `GET /rest/item/:signature`

Loads a single catalog entry by signature.

- **200 OK**: JSON `sourcetype.SourceData`
- **401 Unauthorized**: Missing/invalid Bearer token
- **404 Not Found**: `{"error": "signature not found"}`
- **500 Internal Server Error**: `{"error": "<message>"}`

### `POST /rest/item/:signature`

Creates or updates a catalog entry with a JSON `sourcetype.SourceData` request body.

- **200 OK**: `object <signature> stored` (plain text)
- **400 Bad Request**: Invalid JSON payload
- **401 Unauthorized**: Missing/invalid Bearer token
- **500 Internal Server Error**: Storage error

### `DELETE /rest/item/:signature`

Deletes a catalog entry by signature (idempotent in `badgerResolver` if the key does not exist).

- **200 OK**: `object <signature> deleted` (plain text)
- **401 Unauthorized**: Missing/invalid Bearer token
- **500 Internal Server Error**: Storage error

### `GET /rest/search/*query`

Runs the query concurrently against a target client and a baseline client and returns a GitHub-Flavored Markdown report (`text/markdown; charset=utf-8`).

| Query Parameter | Default | Description |
| :--- | :--- | :--- |
| `query` (path) / `q` / `query` | `""` | Search query string (URL-unescaped) |
| `client` | `performance` | Target client name from `revcat.toml` |
| `baseline` | `default_baseline` | Baseline client name for rank delta comparison |
| `limit` / `size` | `30` | Maximum number of hits evaluated |
| `groups` | `global/guest` | Comma-separated or repeated access groups |

---

## Go REST Client (`pkg/client`)

The `pkg/client` package provides a typed Go client for the REST API.

### Example

```go
package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/je4/revcat/v2/pkg/client"
)

func main() {
	c, err := client.New(
		"https://localhost:8441",
		client.WithJWTKey("my-sync-jwt-secret"),
		client.WithJWTDuration(30*time.Minute),
		client.WithTimeout(15*time.Second),
	)
	if err != nil {
		panic(err)
	}

	item, err := c.GetItem(context.Background(), "my-signature")
	if errors.Is(err, client.ErrNotFound) {
		fmt.Println("item not found")
		return
	}
	if err != nil {
		panic(err)
	}

	fmt.Printf("loaded: %s\n", item.Signature)
}
```

### Client Options

| Option | Description |
| :--- | :--- |
| `WithHTTPClient(*http.Client)` | Uses a custom HTTP client (e.g. custom TLS config or transport) |
| `WithJWTKey(string)` | Enables automatic HS256 JWT generation with thread-safe caching (refreshed 10s before expiry) |
| `WithJWTDuration(time.Duration)` | Validity duration for auto-generated JWTs (default: `1h`) |
| `WithBearerToken(string)` | Sends a static Bearer token |
| `WithTokenProvider(func() (string, error))` | Dynamic callback invoked on every request |
| `WithUserAgent(string)` | Sets the `User-Agent` header |
| `WithHeader(key, value string)` | Adds a custom HTTP header to all requests |
| `WithLogger(zLogger.ZLogger)` | Enables debug request and error logging |
| `WithTimeout(time.Duration)` | Sets the timeout on the client's `http.Client` |

### Sentinel Errors

`HTTPError` implements `Is(target error) bool` for:

- `client.ErrNotFound` (404)
- `client.ErrUnauthorized` (401)
- `client.ErrBadRequest` (400)
- `client.ErrInternalServerError` (500)

Client-side validation errors:

- `client.ErrEmptySignature`
- `client.ErrNilData`
