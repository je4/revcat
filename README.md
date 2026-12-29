# RevCat

**Revolving Histories – Catalogue** (`github.com/je4/revcat/v2`)

RevCat is a Go catalog service providing unified access to cultural heritage and media metadata stored in **Elasticsearch** (or a local **BadgerDB** snapshot). It exposes a **GraphQL API** for search, faceting, and entry retrieval, a **REST API** for item CRUD operations and search-ranking evaluation, and a set of CLI utilities for snapshot generation, JWT token creation, statistics, and collage rendering.

## Features

- **GraphQL API (`/graphql/`)** with full-text search, nested field querying, dynamic facet aggregations, cursor-based pagination, ACL enforcement, and an interactive GraphQL Playground.
- **Per-Client Ranking & Filtering** via TOML configuration: mandatory `AND`/`OR` base filters, ACL group scoping, custom search field weights, role/type `function_score` boosts, and tiered Gaussian recency boosts (`dateadded`).
- **REST API (`/rest/`)** with Swagger/OpenAPI UI (`/swagger/index.html`) for creating, reading, updating, and deleting catalog entries, plus a Markdown search-ranking comparison endpoint (`/rest/search/*query`).
- **Dual Storage Backends**:
  - `ElasticResolver` for production search, aggregations, and LRU-cached multi-get reads (`gcache`, 800 items).
  - `badgerResolver` for offline/local read-only or writable key-value access using Brotli-compressed JSON documents.
- **Go REST Client (`pkg/client`)** with functional options, automatic HS256 JWT signing/caching, and typed HTTP errors.
- **UBCat Schema Adapter (`pkg/ubcat`)** mapping `gitlab.switch.ch/ub-unibas/rdv2/ubcat/v2` records to the unified `sourcetype.Source` interface.
- **TLS & Embedded Defaults**: ships with embedded fallback configuration (`config/revcat.toml`) and self-signed localhost TLS certificates (`data/certs/`).

## High-Level Architecture

```mermaid
flowchart LR
    GQLClient[GraphQL Client / Frontend] -->|POST /graphql/ + API key / JWT| Server
    RESTClient[Sync Service / REST Client] -->|GET/POST/DELETE /rest/item/* + Sync JWT| Server
    Admin[Developer / Browser] -->|GET /swagger/* / Playground| Server

    subgraph RevCat["RevCat Server (cmd/revcat)"]
        Server[Gin HTTP/TLS Controller\npkg/server]
        GQL[gqlgen Executable Schema\ntools/graph]
        Resolver[Resolver Interface\npkg/resolver]
        Server --> GQL
        GQL --> Resolver
        Server --> Resolver
    end

    Resolver -->|default mode| ES[(Elasticsearch 8\nIndex)]
    Resolver -->|-local flag| Badger[(BadgerDB v4\nBrotli JSON)]
    BuildLocal[cmd/revcatbuildlocal] -->|search_after sync| ES
    BuildLocal -->|compress & store| Badger
```

## Quick Start

### Prerequisites

- **Go 1.27** (as specified in `go.mod`)
- Access to an **Elasticsearch 8** cluster (or a pre-built **BadgerDB** snapshot for `-local` mode)

### Build and Run

```bash
# Run with Elasticsearch (default embedded config)
go run ./cmd/revcat

# Run with an external TOML configuration file
go run ./cmd/revcat -config /path/to/revcat.toml

# Run in local BadgerDB mode
go run ./cmd/revcat -config /path/to/revcat.toml -local
```

By default, the server listens on `https://localhost:8441`:

- GraphQL Playground: `https://localhost:8441/graphql/`
- Swagger UI: `https://localhost:8441/swagger/index.html`

### Docker

```bash
docker build -t revcat:latest .
docker run --rm -p 8441:8441 -v /path/to/revcat.toml:/config/revcat.toml:ro revcat:latest
```

### Generate a REST Sync JWT

```bash
go run ./cmd/create_rest_token -jwtkey "$SYNC_JWT_KEY" -duration 1h -subject sync-job
```

## Project Layout

```text
revcat/
├── cmd/
│   ├── revcat/            # Main HTTPS/TLS server binary
│   ├── revcatbuildlocal/  # Elasticsearch -> BadgerDB snapshot builder
│   ├── create_rest_token/ # HS256 Bearer JWT generator for REST API
│   ├── stats/             # Collection & media duration statistics (CSV/stdout)
│   ├── zoomimage/         # Mediaserver thumbnail collage generator
│   ├── scripter/          # SQL UPDATE script generator for public media assets
│   └── csv2json/          # thema_label.csv -> thema_label.json converter
├── config/                # TOML config structs, loader, and embedded revcat.toml
├── data/certs/            # Embedded fallback TLS certs (localhost + CA)
├── docs/                  # Markdown documentation & generated Swagger specs
├── pkg/
│   ├── client/            # Go REST API client with JWT caching
│   ├── resolver/          # Resolver interface, Elasticsearch & BadgerDB backends
│   ├── server/            # Gin HTTP/TLS controller, auth middleware, handlers
│   ├── sourcetype/        # Core SourceData model, Source interface, Metalist/Varlist
│   └── ubcat/             # Adapter wrapping ubcat UBSchema001 as sourcetypes
└── tools/
    ├── graph/             # gqlgen schema, generated code, and resolver delegation
    ├── client/            # gqlgenc generated GraphQL Go client
    └── query/             # GraphQL query documents used by gqlgenc
```

## Documentation

- [Architecture & Data Flows](docs/architecture.md) — Component overview, authentication flows, scoring pipeline, and BadgerDB sync diagrams.
- [API Reference](docs/api.md) — GraphQL schema & queries, REST endpoints, search ranking matrix, and Go REST client usage.
- [Elasticsearch Query Builder Guide](docs/elasticsearch-queries.md) — Detailed German help page explaining how `ElasticResolver` builds filters, ACLs, facets, full-text queries, `function_score` boosts, and pagination.
- [Packages Guide](docs/packages.md) — Package dependency graph and detailed description of every Go package.
- [CLI Tools & Configuration](docs/cli-and-config.md) — Command-line tools, TOML configuration reference, code generation, and Docker setup.
- [GraphQL Codegen Notes](tools/graphql.md) and [Swagger Codegen Notes](tools/swagger.md) — Quick command reminders for regenerating API artifacts.
