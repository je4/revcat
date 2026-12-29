# Architecture & Data Flows

This document describes the architecture, runtime components, authentication mechanisms, and search/storage pipelines of **RevCat**.

## System Context

RevCat acts as a secure query and synchronization facade between catalog consumers (frontends, scripts, sync jobs) and the underlying metadata stores.

```mermaid
flowchart TB
    subgraph Consumers["External Consumers"]
        Web[Web Frontend / Portal]
        Sync[Data Ingestion / Sync Pipeline]
        Ops[Operator / QA Engineer]
    end

    subgraph RevCat["RevCat Service (cmd/revcat)"]
        Gin[Gin Router & TLS Server\npkg/server]
        GQLMW[graphqlAuthMiddleware]
        RESTMW[restAuthMiddleware]
        GQLSchema[gqlgen Schema\ntools/graph]
        Eval[searchMarkdown Evaluator\npkg/server/search_markdown.go]
        ResIf[resolver.Resolver Interface\npkg/resolver]
        ESRes[ElasticResolver\n+ LRU gcache]
        BadgerRes[badgerResolver\nBrotli JSON]
    end

    subgraph Storage["Storage & External Services"]
        ES[(Elasticsearch 8)]
        BDB[(BadgerDB v4)]
        MS[Mediaserver HTTP API]
    end

    Web -->|POST /graphql/| Gin
    Sync -->|GET/POST/DELETE /rest/item/:sig| Gin
    Ops -->|GET /rest/search/:query\nGET /swagger/*| Gin

    Gin --> GQLMW --> GQLSchema --> ResIf
    Gin --> RESTMW --> ResIf
    Gin --> RESTMW --> Eval --> ResIf

    ResIf --> ESRes --> ES
    ResIf --> BadgerRes --> BDB

    Zoom[cmd/zoomimage] --> ES
    Zoom --> MS
    Builder[cmd/revcatbuildlocal] --> ES
    Builder --> BDB
```

## Component Responsibilities

| Layer | Package | Responsibility |
| :--- | :--- | :--- |
| Entrypoint | `cmd/revcat` | Parses flags, loads TOML config, initializes `zerolog`, Elasticsearch typed client or BadgerDB, TLS certificate, and starts `server.Controller` with graceful signal shutdown (`SIGINT`/`SIGTERM`). |
| Transport | `pkg/server` | Configures Gin routes, CORS, Swagger UI, GraphQL Playground, Bearer/API-key auth middleware, REST CRUD handlers, and the search-ranking Markdown comparator. |
| GraphQL Adapter | `tools/graph` | Implements `gqlgen` generated interfaces by delegating directly to `pkg/resolver.Resolver`. |
| Domain & Search | `pkg/resolver` | Defines `Resolver`, builds Elasticsearch queries/filters/aggregations/function-scores, enforces ACL group filtering, manages LRU caching, and handles Brotli-compressed BadgerDB persistence. |
| Data Model | `pkg/sourcetype` | Defines `SourceData`, the `Source` getter/setter interface, `Metalist`/`Varlist` JSON codecs, and helper types (`Person`, `Media`, `Note`, `Reference`, `Query`). |
| Schema Adapter | `pkg/ubcat` | Adapts `ubschema.UBSchema001` documents from `gitlab.switch.ch/ub-unibas/rdv2/ubcat/v2` to `sourcetype.Source`. |
| Client SDK | `pkg/client` | Go client for the REST API with functional options, HS256 JWT generation/caching, and `HTTPError` sentinel matching. |
| Configuration | `config` | Generic TOML loader (`LoadConfig[T]`) supporting embedded fallback FS and `%%ENV_VAR%%` placeholders via `je4/utils`. |

## Authentication Flows

RevCat uses **two distinct authentication schemes** depending on the route group.

### GraphQL Authentication (`/graphql/`)

Clients send an `Authorization: Bearer <token>` header in one of two formats:

1. **API key only**: `Bearer <apikey>` — Grants the client's configured default `groups` from `revcat.toml`.
2. **API key + JWT**: `Bearer <apikey>.<jwt>` — Validates the JWT using the client's `jwtkey`, allowed HMAC algorithms (`HS256`, `HS384`, `HS512`), and `jwtmaxage`. The semicolon-separated `groups` claim overrides the default groups.

```mermaid
sequenceDiagram
    participant C as GraphQL Client
    participant MW as graphqlAuthMiddleware
    participant R as ElasticResolver
    participant ES as Elasticsearch

    C->>MW: POST /graphql/ (Authorization: Bearer <apikey>[.<jwt>])
    MW->>MW: Extract bearer token & split on first "."
    alt Invalid API key
        MW->>MW: Store error in request context (resolver.ContextKeyError)
        MW-->>C: Return (middleware does not call c.Next())
    else API key only
        MW->>MW: Set ContextKeyClient and default client.Groups
    else API key + JWT
        MW->>MW: validateJWT (HS256/384/512, exp, iat, jwtmaxage)
        MW->>MW: Split claims.groups on semicolon to ContextKeyGroups & ContextKeyClient
    end
    MW->>R: Execute GraphQL query
    R->>R: BuildBaseFilter(client, groups...)
    R->>ES: Search / Mget (filtered by acl.meta.keyword)
    ES-->>R: Hits & Aggregations
    R->>R: Compute per-hit access["meta"] / access["content"]
    R-->>C: JSON GraphQL response
```

> **Note:** On `graphqlAuthMiddleware` failure, the middleware stores a generic error message (without echoing rejected API keys) under `resolver.ContextKeyError` and returns without calling `c.Next()`, preventing the GraphQL handler from running. The interactive Playground (`GET /graphql/`) is mounted outside `graphqlAuthMiddleware`, while `POST /graphql/` requires authentication and only accepts HTTP `POST`.

### REST API Authentication (`/rest/`)

All `/rest/*` routes require a Bearer JWT signed with the global `syncjwtkey` (HS256/HS384/HS512) with required `exp` and `iat` claims and a maximum allowed lifetime of **4 hours**.

```mermaid
sequenceDiagram
    participant C as REST Client / pkg/client
    participant MW as restAuthMiddleware
    participant H as REST Handler (rest.go)
    participant R as Resolver

    C->>MW: GET/POST/DELETE /rest/item/:signature\nAuthorization: Bearer <sync-jwt>
    MW->>MW: extractBearerToken()
    alt Missing or malformed header
        MW-->>C: 401 Unauthorized
    else Token present
        MW->>MW: validateJWT(token, syncJWTKey, 4h maxAge)
        alt Invalid / expired / lifetime > 4h
            MW-->>C: 401 Unauthorized ("invalid bearer token")
        else Valid
            MW->>H: c.Next()
            H->>R: LoadEntries / StoreEntry / DeleteEntry
            R-->>H: Result or error
            H-->>C: 200 OK / 404 Not Found / 500 Internal Error
        end
    end
```

## Elasticsearch Search & Scoring Pipeline

When `ElasticResolver.Search` is called, it constructs a layered Elasticsearch query combining mandatory filters, full-text scoring, role/type boosting, and recency decay.

```mermaid
flowchart TD
    In[Search Request\ninput: type, query, facets, filter, sort\npage: offset, size, cursor] --> Ctx[Read client & groups from context]
    Ctx --> Cursor[Resolve pagination\ncursor overrides offset/size\nmax size 500, window <= 10000]
    Cursor --> Base[BuildBaseFilter\nClient AND/OR filters + ACL terms on acl.meta.keyword\nfail-closed if no groups]
    Base --> UserFilter[Append explicit InFilter clauses\n& AND / Exists facet filters]
    UserFilter --> PostFilter[Collect OR facet filters into PostFilter\n& build self-excluding Term Aggregations]
    PostFilter --> QuerySplit{query != "" ?}

    QuerySplit -->|Yes| FieldMap[Select fields by SearchType\nALL / AUTHOR / ESTATE / TITLE / FULLTEXT / COLLECTION / SIGNATURE\nApply weight precedence:\nclient > global > defaultSearchWeights]
    FieldMap --> GroupNested[Group fields by nested path\npersons, notes, extra, meta, queries, references, media.*]
    GroupNested --> BoolMust[Build SimpleQueryString queries\nWrap nested paths in NestedQuery -> esMust]
    BoolMust --> BoostShould[If SearchType is ALL:\nadd title^10 & nested persons.name^5 -> esShould]
    QuerySplit -->|No| RoleBoost

    BoostShould --> RoleBoost{fieldWeights present & query != "" ?}
    RoleBoost -->|Yes| FnMult[Wrap query in FunctionScore\nScoreMode: Max, BoostMode: Multiply\nType & nested role weights]
    RoleBoost -->|No| RecencyCheck

    FnMult --> RecencyCheck{client.AddedBoost ?}
    RecencyCheck -->|Yes| FnSum[Wrap query in FunctionScore\nScoreMode: Sum, BoostMode: Sum\nTiered Gauss decay on dateadded\nFallback weight 0 if dateadded missing]
    RecencyCheck -->|No| Exec

    FnSum --> Exec[Execute ES Search\nexclude title_vector & content_vector\napply sort & pagination]
    Exec --> ACLCheck[Case-insensitive evaluateACL\nmeta -> return entry\ncontent -> mediaVisible\nglobal/guest -> !mediaProtected]
    ACLCheck --> Out[Return model.SearchResult\nTotalCount, PageInfo cursors, Edges, Facets]
```

### Weight Resolution Precedence

For text search fields (`defaultSearchFields`), weights are resolved in order:

1. `client.SearchWeights[field]` (per-client override in `revcat.toml`)
2. `ElasticResolver.searchWeights[field]` (global `[elasticsearch.searchweights]`)
3. `defaultSearchWeights[field]` (compiled defaults in `pkg/resolver/elasticResolver.go`)
4. Fallback `1.0`

### Recency Boost Tiers (`DefaultRecencyBoostTiers`)

When a client has `addedboost = true`, two Gaussian decay functions are summed on top of the score:

| Tier | `OffsetDays` | `ScaleDays` | `Decay` | `Weight` |
| :--- | :--- | :--- | :--- | :--- |
| Short-term | `0` | `30` | `0.5` | `0.15` |
| Long-term | `30` | `335` | `0.1` | `0.10` |

A fallback function with `Weight: 0` prevents Elasticsearch from defaulting to `1.0` when `dateadded` is absent.

## Local BadgerDB Snapshot Mode

RevCat can operate without Elasticsearch by passing `-local` to `cmd/revcat`. Snapshots are created by `cmd/revcatbuildlocal`:

```mermaid
flowchart LR
    ES[(Elasticsearch Index)] -->|search_after\nsorted by _score desc,\nsignature.keyword asc| Sync[cmd/revcatbuildlocal]
    Filter[resolver.BuildBaseFilter\nfor -client] --> Sync
    Sync -->|Brotli compress raw _source JSON| BDB[(BadgerDB v4)]
    BDB -->|Read-only on non-Windows\nRead-write on Windows| BR[badgerResolver\npkg/resolver/badgerResolver.go]
    BR --> API[REST /item/:sig &\nGraphQL mediathekEntries]
```

> **Limitation:** `badgerResolver` implements `LoadEntries`, `StoreEntry`, `DeleteEntry`, `MediathekEntries`, and `ReferencesFull`. `Search` returns a not-implemented error.

## Search Evaluation Flow (`/rest/search/*query`)

The Markdown evaluation endpoint runs two concurrent searches and compares their rankings:

1. Target client (default: `performance`)
2. Baseline client (default: `default_baseline`)

It computes per-hit type boosts, top person-role boosts, Gaussian `dateadded` recency boosts, rank deltas (`baseRank - targetRank`), tier distributions (Tier 1 `4.0x+`, Tier 2 `1.5-3.9x`, Tier 3 `1.0-1.4x`), and verifies category filter invariants, returning a GitHub-Flavored Markdown report.
