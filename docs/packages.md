# Packages Guide

This guide summarizes the responsibilities and dependencies of all Go packages in `github.com/je4/revcat/v2`.

## Dependency Graph

```mermaid
flowchart TD
    CmdRevcat[cmd/revcat] --> Config[config]
    CmdRevcat --> Certs[data/certs]
    CmdRevcat --> Server[pkg/server]
    CmdRevcat --> Resolver[pkg/resolver]

    CmdBuild[cmd/revcatbuildlocal] --> Config
    CmdBuild --> Resolver

    CmdStats[cmd/stats] --> Config
    CmdStats --> Resolver
    CmdStats --> SourceType[pkg/sourcetype]

    CmdZoom[cmd/zoomimage] --> Config
    CmdZoom --> Resolver
    CmdZoom --> SourceType

    CmdScripter[cmd/scripter] --> Config
    CmdScripter --> SourceType

    Server --> Config
    Server --> Docs[docs swagger]
    Server --> Resolver
    Server --> SourceType
    Server --> Graph[tools/graph]

    Graph --> Resolver
    Graph --> SourceType
    Graph --> Model[tools/graph/model]

    Resolver --> Config
    Resolver --> SourceType
    Resolver --> Model

    Client[pkg/client] --> SourceType
    UBCat[pkg/ubcat] --> SourceType
```

## Package Summaries

### `config`

- **Files:** `config/config.go`, `config/embed.go`, `config/revcat.toml`
- Defines TOML configuration structures:
  - `RevCatConfig`: server addresses, TLS paths, log settings, Badger path, Elasticsearch settings, `Client` list, and `SyncJWTKey`.
  - `ZoomConfig`: extended config used by `cmd/zoomimage` and `cmd/stats`.
  - `ElasticSearchConfig`: endpoints, index, API key, debug flag, global search/field weights.
  - `Client`, `ClientANDQuery`, `ClientOrQuery`: per-client auth keys, JWT settings, base filters, and ranking weights.
- Provides `LoadConfig[T]`, `LoadRevCatConfig`, and `LoadZoomConfig` with automatic fallback to the current working directory if the requested path is not found in the supplied `fs.FS`.
- Embeds default `revcat.toml` via `ConfigFS`.

### `data/certs`

- **Files:** `data/certs/embed.go`
- Embeds fallback TLS certificates (`ca.cert.pem`, `localhost.cert.pem`, `localhost.key.pem`) via `CertFS`.

### `pkg/sourcetype`

- **Files:** `source.go`, `source_interface.go`, `source_metalist.go`, `source_varlist.go`, `sourceGet.go`, `sourceSet.go`
- Core metadata representation used across ingestion, storage, REST, and GraphQL layers:
  - `SourceData`: JSON-serializable catalog entry struct containing identifiers, multilingual title/abstract (`go.ub.unibas.ch/metastring`), persons, ACL map, media map, notes, references, timestamps, and optional `Meta`/`Extra`/`Vars`.
  - `Source`: full getter/setter/adder interface implemented by `*SourceData` and `*ubcat.medUBCat`.
  - `Metalist` (`map[string]string`) & `Varlist` (`map[string][]string`): custom JSON codecs serializing maps as `[{"key": ..., "value": ...}]` arrays for Elasticsearch compatibility.
  - `GUnzip`: Base64-decodes and gunzips compressed string payloads.
  - `MediaList`: implements `sort.Interface` sorted by `Name`.

### `pkg/ubcat`

- **Files:** `wrapper.go`
- Wraps `gitlab.switch.ch/ub-unibas/rdv2/ubcat/v2/pkg/schema.UBSchema001` as an unexported alias type `medUBCat` implementing `sourcetype.Source`.
- Maps record identifiers (distinguishing `original:` prefixes), persons by role, subjects (`category` / `tag`), media items, poster, general note, related items, and `RawJson` (`meta`, `extra`, `additional`).

### `pkg/resolver`

- **Files:** `resolver.go`, `elasticResolver.go`, `badgerResolver.go`, `helper.go`, `cursor.go`, `user.go`
- Defines the `Resolver` interface (`Search`, `MediathekEntries`, `ReferencesFull`, `LoadEntries`, `StoreEntry`, `DeleteEntry`).
- **`ElasticResolver`**:
  - Full-text search across nested and root fields with per-client weight overrides.
  - Facet term aggregations with field validation and post-filtering only when other facet filters apply.
  - Role/type multiplicative `function_score` boosts and additive tiered Gaussian recency boosts (`DefaultRecencyBoostTiers`).
  - Fail-closed ACL `terms` filtering and case-insensitive `evaluateACL` post-checks across `Search`, `MediathekEntries`, and `ReferencesFull`.
  - LRU `gcache` (800 entries) for `LoadEntries`, updated on `StoreEntry` and invalidated on `DeleteEntry`.
- **`badgerResolver`**:
  - Stores and loads Brotli-compressed JSON `SourceData` records keyed by signature.
  - Supports `LoadEntries`, `StoreEntry`, `DeleteEntry`, `MediathekEntries`, and `ReferencesFull`.
  - `Search` is intentionally unimplemented.
- **`cursor.go`**: Base64/JSON pagination cursor codec (`NewCursor`, `DecodeCursor`, `Encode`).
- **`helper.go`**: `CheckJWTValid`, `ContextKey` constants, `evaluateACL`, `parseFieldKey` (bracket notation for nested fields), `createFilterQuery`, context extractors, `sourceMediaToMedia`, `sourceToMediathekBaseEntry`, `GetClaim`.
- **`user.go`**: `User` struct and `NewGuestUser()` helper.

### `pkg/server`

- **Files:** `service.go`, `graphql.go`, `rest.go`, `search_markdown.go`
- `Controller` wraps a Gin router and `*http.Server` (optional TLS).
- `graphql.go`: API-key / JWT middleware (`graphqlAuthMiddleware`), `POST`-only `gqlgen` handler, and unauthenticated Playground handler at `GET /graphql/`.
- `rest.go`: global sync JWT middleware (`restAuthMiddleware`) and Swagger-annotated CRUD handlers (`getSignature`, `updateSignature`, `deleteSignature`).
- `search_markdown.go`: `searchMarkdown` handler and `renderSearchMarkdown` report generator comparing target vs. baseline client rankings.

### `pkg/client`

- **Files:** `client.go`, `options.go`, `errors.go`
- Go HTTP client implementing the `Client` interface (`GetItem`, `UpdateItem`, `DeleteItem` and `*Signature` aliases).
- Supports automatic HS256 JWT generation with mutex-protected caching, static tokens, or dynamic token providers.
- Maps HTTP error statuses to typed `*HTTPError` matching sentinel errors via `errors.Is`.

### `tools/graph` & `tools/client`

- `tools/graph`: `gqlgen` schema (`schema.graphqls`), dependency-injecting `Resolver` (`resolver.go`), generated server code (`generated.go`, `model/models_gen.go`), and thin delegations (`schema.resolvers.go`).
- `tools/client`: `gqlgenc`-generated GraphQL Go client built from queries in `tools/query/*.graphql`.
