# CLI Tools & Configuration

## CLI Binaries (`cmd/`)

### `cmd/revcat` — Main Server

Starts the HTTPS/TLS (or HTTP if no cert) server exposing GraphQL, REST, and Swagger UI.

| Flag | Default | Description |
| :--- | :--- | :--- |
| `-config` | `""` (embedded `config/revcat.toml`) | Path to TOML configuration file |
| `-local` | `false` | Use local BadgerDB snapshot instead of Elasticsearch |

Notes:
- On non-Windows platforms, `-local` opens BadgerDB in **read-only** mode.
- If `tlscert` is empty, the embedded localhost certificate from `data/certs` is used.
- Graceful shutdown listens for `SIGINT` and `SIGTERM` with a 10-second timeout.

### `cmd/revcatbuildlocal` — Snapshot Builder

Exports all Elasticsearch documents matching a client's `BuildBaseFilter` into a local BadgerDB database using `search_after` pagination and Brotli compression.

| Flag | Default | Description |
| :--- | :--- | :--- |
| `-config` | `""` (embedded `config/revcat.toml`) | Path to TOML configuration file |
| `-client` | `test` | Client name whose base filter & ACL groups determine exported documents |

### `cmd/create_rest_token` — JWT Generator

Generates a signed **HS256** Bearer JWT for authenticating against the `/rest/*` API.

| Flag / Alias | Env Fallback | Default | Description |
| :--- | :--- | :--- | :--- |
| `-jwtkey`, `-key`, `-k`, or positional arg | `REVCAT_JWT_KEY`, `JWT_KEY` | *(required)* | HMAC secret key |
| `-duration`, `-lifetime`, `-d` | — | `1h` | Token lifetime (must be `> 0` and `<= 4h`) |
| `-subject`, `-sub` | — | `""` | Optional JWT `sub` claim |

Example:

```bash
go run ./cmd/create_rest_token -k "$SYNC_JWT_KEY" -d 2h -sub nightly-sync
```

### `cmd/stats` — Collection Statistics

Scans all Elasticsearch documents matching a client's base filter and aggregates document counts, media item counts (`image`, `audio`, `video`, `pdf`), and total audio/video durations per collection.

| Flag | Default | Description |
| :--- | :--- | :--- |
| `-config` | `""` (embedded `config/revcat.toml`) | Path to TOML configuration file |
| `-client` | `performance` | Client name used for `BuildBaseFilter` |
| `-csv` | `""` | Optional output path for CSV report (durations in minutes) |

### `cmd/zoomimage` — Collage Generator

Fetches resized thumbnails from a configured Mediaserver for every media item matching a client's base filter, shuffles them, and renders a PNG collage along with coordinate index files in `collagepath`:

- `collage.png` — Combined RGBA image collage
- `collage.json` — Map of signature → list of `image.Rectangle`
- `collage.jsonl` — One JSON object per line (`{"signature": ..., "rects": [...]}`)
- `signatures.txt` — List of included signatures

| Flag | Default | Description |
| :--- | :--- | :--- |
| `-config` | `""` (embedded `config/revcat.toml`) | Path to TOML configuration file |
| `-client` | `test` | Client name used for `BuildBaseFilter` |

### `cmd/scripter` — SQL Helper Script

Queries Elasticsearch for public (`acl.content.keyword = "global/guest"`) records matching `signature.keyword` wildcard `zotero2-2486551*`, parses `mediaserver:<collection>/<signature>` URIs, and prints PostgreSQL `UPDATE master SET public=true ...` statements to stdout.

| Flag | Default | Description |
| :--- | :--- | :--- |
| `-config` | `""` (embedded `config/revcat.toml`) | Path to TOML configuration file |
| `-local` | `false` | Unused flag kept for parity with `cmd/revcat` |

### `cmd/csv2json` — Theme Hierarchy Converter

Reads `data/thema_label.csv` (`class,label_de,label_en`), groups rows by `<parent>-<code>` (`00` marks root categories), and writes a hierarchical JSON file to `data/thema_label.json`.

---

## TOML Configuration Reference (`config/revcat.toml`)

Values of type `config.EnvString` support `%%ENV_VAR%%` placeholders resolved from environment variables by `github.com/je4/utils/v2/pkg/config`.

### Top-Level Keys (`RevCatConfig` / `ZoomConfig`)

| Key | Type | Description |
| :--- | :--- | :--- |
| `logfile` | `string` | Optional log file path (empty writes to stdout) |
| `loglevel` | `string` | `DEBUG`, `INFO`, `WARN`, `ERROR`, `FATAL`, `PANIC` |
| `localaddr` | `string` | Bind address for HTTP/TLS server (e.g. `localhost:8441`) |
| `externaladdr` | `string` | Externally advertised GraphQL URL |
| `tlscert` / `tlskey` | `string` | Paths to PEM certificate and key (empty uses embedded localhost cert) |
| `badger` | `string` | Directory path for BadgerDB database |
| `syncjwtkey` | `EnvString` | Shared HMAC secret protecting `/rest/*` endpoints |
| `zoomimageheight` | `int` | Thumbnail height in pixels (`ZoomConfig` / `cmd/zoomimage`) |
| `aspectratio` | `float64` | Target collage width/height ratio (`ZoomConfig`) |
| `mediaserver` | `string` | Base URL of the Mediaserver (`ZoomConfig`) |
| `collagepath` | `string` | Output directory for collage artifacts (`ZoomConfig`) |

### `[elasticsearch]`

| Key | Type | Description |
| :--- | :--- | :--- |
| `endpoint` | `[]string` | List of Elasticsearch node URLs |
| `index` | `string` | Target Elasticsearch index name |
| `apikey` | `EnvString` | Elasticsearch API key |
| `debug` | `bool` | Dumps raw HTTP requests to stdout and disables TLS verification |
| `searchweights` | `map[string]float64` | Global default weights for full-text search fields |
| `fieldweights` | `map[string]map[string]float64` | Global `function_score` weights keyed by field (supports `[nested].field`) and value |

### `[[client]]`

| Key | Type | Description |
| :--- | :--- | :--- |
| `name` | `string` | Unique client identifier |
| `apikey` | `EnvString` | API key used in `Authorization: Bearer <apikey>[.<jwt>]` |
| `groups` | `[]string` | Default ACL groups granted when authenticating with API key only |
| `jwtkey` | `EnvString` | Secret key used to validate optional client JWTs |
| `jwtalg` | `[]string` | Allowed JWT signing algorithms (e.g. `["HS256","HS384","HS512"]`) |
| `jwtmaxage` | `Duration` | Maximum allowed JWT lifetime (e.g. `"10m"`) |
| `addedboost` | `bool` | Enables tiered Gaussian recency boost on `dateadded` |
| `searchweights` | `map[string]float64` | Per-client overrides for full-text search field weights |
| `fieldweights` | `map[string]map[string]float64` | Per-client `function_score` boosts (e.g. `type`, `[persons].role`) |
| `contentweights` | `map[string]float64` | Reserved content weight map |
| `and` / `or` | `[]ClientANDQuery` | Mandatory base filter clauses (`AND` of `OR` `terms` queries) |

---

## Code Generation

```bash
# Regenerate GraphQL server code (from tools/)
go run github.com/99designs/gqlgen generate

# Regenerate GraphQL Go client code (from tools/)
go run github.com/gqlgo/gqlgenc

# Regenerate Swagger / OpenAPI docs (from repo root)
go run github.com/swaggo/swag/cmd/swag init -g cmd/revcat/main.go -o docs --instanceName revcat --parseDependency
```

## Docker Deployment

The `Dockerfile` uses a two-stage build:

1. **Builder (`golang:1.27.3`)**: builds a static binary (`CGO_ENABLED=0`) from `./cmd/revcat` to `/out/revcat`.
2. **Runner (`alpine`)**: copies the binary, `data/`, and `tools/`, creates `./cache`, exposes port `8441`, and launches `./revcat -config /config/revcat.toml`.
