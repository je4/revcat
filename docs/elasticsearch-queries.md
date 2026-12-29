# Aufbau der Elasticsearch-Queries in RevCat

Diese Seite erklärt im Detail, wie `ElasticResolver` (`pkg/resolver/elasticResolver.go` und `pkg/resolver/helper.go`) aus einer GraphQL-Anfrage (bzw. einem direkten `Search`-Aufruf) eine vollständige Elasticsearch-8-Query erzeugt und die Ergebnisse nachverarbeitet.

---

## Überblick & Gesamtpipeline

Jede Suchanfrage durchläuft eine feste Pipeline. Aus einem GraphQL-Aufruf `search(input: SearchInput!, page: PageInput)` leitet `tools/graph/schema.resolvers.go` zunächst `input.Type` per `strings.ToLower` an `ElasticResolver.Search` weiter.

```mermaid
flowchart TD
    GQL["GraphQL: search(input, page)"] --> Norm["Enum -> lowercase searchType\npage.cursor / offset / size auflösen\nLimits prüfen (size <= 500, window <= 10000)"]
    Norm --> Base["1. Basisfilter & ACLs (BuildBaseFilter)\nclient.AND + acl.meta.keyword (fail-closed)"]
    Base --> Filter["2. Explizite Filter (input.filter)\ncreateFilterQuery -> bool.filter"]
    Filter --> Facets["3. Facetten (input.facets)\nAND/Exists -> bool.filter\nOR -> post_filter\nAggregationen (ggf. filter-Wrapper)"]
    Facets --> Text["4. Volltextsuche (input.query)\nsimple_query_string nach nested-Pfad\ngruppiert -> bool.must (als should)"]
    Text --> Should["5. Extra-Boost bei ALL\ntitle^10 & nested(persons.name^5)\n-> bool.should"]
    Should --> FW["6. fieldWeights (function_score)\nScoreMode: max, BoostMode: multiply"]
    FW --> Recency["7. AddedBoost (function_score)\nGauss-Decay auf dateadded\nScoreMode: sum, BoostMode: sum"]
    Recency --> Exec["8. ES-Search ausführen\nfrom, size, sort\n_source.excludes: [title_vector, content_vector]"]
    Exec --> Post["9. Nachverarbeitung\nFacetten & Cursor erzeugen\nCase-insensitives evaluateACL pro Hit"]
```

### Top-Level-Struktur des Elasticsearch-Requests

Der fertige Request an Elasticsearch hat folgenden grundsätzlichen Aufbau:

```json
{
  "from": 0,
  "size": 36,
  "_source": {
    "excludes": ["title_vector", "content_vector"]
  },
  "sort": [ ... ],
  "query": { ... },
  "post_filter": { ... },
  "aggs": { ... }
}
```

> **Hinweis:** `title_vector` und `content_vector` werden bei jeder Suche (und bei `Mget` in `LoadEntries`) explizit über `_source.excludes` ausgeschlossen, damit große Vektorfelder nicht unnötig übertragen werden.

---

## 1. Basisfilter & ACLs (`BuildBaseFilter`)

Vor den eigentlichen Suchkriterien werden verbindliche Filter in `query.bool.filter` gesetzt. Sie beeinflussen sowohl die Treffer als auch `TotalCount` und alle Facetten.

### 1.1 Mandantenfilter (`client.AND`)

Jeder Client kann in der TOML-Konfiguration (`config.Client.AND`) eine Liste von `AND`-Blöcken definieren, die jeweils mehrere `OR`-Bedingungen enthalten:

```toml
[[client.and]]
  [[client.and.or]]
    field = "category.keyword"
    values = ["audio", "video"]
  [[client.and.or]]
    field = "source.keyword"
    values = ["mediathek"]
```

Daraus entsteht pro `[[client.and]]`-Eintrag eine `bool`-Query mit `minimum_should_match: 1` und jeweils einer `terms`-Query pro nicht-leerem `field`:

```json
{
  "bool": {
    "must": [
      {
        "bool": {
          "minimum_should_match": 1,
          "should": [
            { "terms": { "category.keyword": ["audio", "video"] } },
            { "terms": { "source.keyword": ["mediathek"] } }
          ]
        }
      }
    ]
  }
}
```

### 1.2 ACL-Gruppenfilter (`acl.meta.keyword`)

Die effektiven Gruppen setzen sich aus `client.Groups` und den Gruppen aus dem Request-Context (`ContextKeyGroups`, z. B. aus dem JWT) zusammen:

1. Alle Gruppennamen werden mit `strings.ToLower` normalisiert.
2. Die Liste wird sortiert und dedupliziert (`slices.Sort` + `slices.Compact`).
3. **Mit Gruppen (`len(grps) > 0`):** Es wird eine einzelne `terms`-Query auf `acl.meta.keyword` angehängt:
   ```json
   {
     "terms": {
       "acl.meta.keyword": ["global/guest", "unibas/member"]
     }
   }
   ```
4. **Ohne Gruppen (`len(grps) == 0`, Fail-Closed):** Damit weder Treffer noch `TotalCount` oder Facetten unberechtigte Daten leaken, wird explizit **kein** Dokument getroffen:
   ```json
   {
     "bool": {
       "must_not": [
         { "match_all": {} }
       ]
     }
   }
   ```

### 1.3 Nachprüfung pro Treffer (`evaluateACL`)

Nach dem ES-Response prüft `evaluateACL` jeden Treffer zusätzlich in Go (ebenfalls **case-insensitive**) gegen die Gruppen aus dem Request-Context:

- `metaOK`: wahr, wenn mindestens eine Gruppe in `source.ACL["meta"]` vorkommt (nur dann wird der Treffer zurückgegeben).
- `contentOK`: wahr, wenn mindestens eine Gruppe in `source.ACL["content"]` vorkommt (setzt `mediaVisible`).
- `mediaProtected`: wahr, wenn `"global/guest"` **nicht** in `source.ACL["content"]` enthalten ist.

---

## 2. Explizite Filter (`input.filter` & `createFilterQuery`)

Alle Einträge aus `input.filter` werden in `createFilterQuery` (`pkg/resolver/helper.go`) in ES-Queries umgewandelt und an `query.bool.filter` angehängt.

### Nested-Syntax in eckigen Klammern

Verschachtelte ES-Felder werden mit dem Regex `^\[([^\[\]]+)\]\.(.*)$` erkannt:

- `[persons].role.keyword` → `nestedPath = "persons"`, `fullFieldName = "persons.role.keyword"`
- `[references].signature.keyword` → `nestedPath = "references"`, `fullFieldName = "references.signature.keyword"`
- `category.keyword` → kein `nested`, `fullFieldName = "category.keyword"`

### Übersetzungsregeln

| Input-Variante | `.keyword`-Endung? | `and` | Erzeugte Elasticsearch-Query |
| :--- | :--- | :--- | :--- |
| `existsTerm: { field }` | egal | – | `{ "exists": { "field": "<field>" } }` |
| `boolTerm: { field, values, and: false }` | **Ja** | `false` | Einzelne **`terms`**-Query (bei Nested in `nested` gewrappt) |
| `boolTerm: { field, values, and: true }` | **Ja** | `true` | `bool.must` mit je einer **`term`**-Query pro Wert (ggf. je in `nested`) |
| `boolTerm: { field, values, and: false }` | Nein | `false` | `bool.should` + `minimum_should_match: 1` mit je einer **`match`**-Query (ggf. je in `nested`) |
| `boolTerm: { field, values, and: true }` | Nein | `true` | `bool.must` mit je einer **`match`**-Query pro Wert (ggf. je in `nested`) |

> **Hinweis:** Ist `values` leer oder sind weder `existsTerm` noch `boolTerm` gesetzt, gibt `createFilterQuery` `nil, nil` zurück und der Filter wird stillschweigend übersprungen.

### Beispiele

**OR-Filter auf Nested-Keyword-Feld** (`[persons].role.keyword`, `and: false`, `values: ["author", "editor"]`):

```json
{
  "nested": {
    "path": "persons",
    "query": {
      "terms": {
        "persons.role.keyword": ["author", "editor"]
      }
    }
  }
}
```

**AND-Filter auf Volltext-Feld** (`tags`, `and: true`, `values: ["musik", "archiv"]`):

```json
{
  "bool": {
    "must": [
      { "match": { "tags": { "query": "musik" } } },
      { "match": { "tags": { "query": "archiv" } } }
    ]
  }
}
```

**Existenz-Filter** (`existsTerm: { field: "poster" }`):

```json
{
  "exists": { "field": "poster" }
}
```

---

## 3. Facetten, `post_filter` & Aggregationen (`input.facets`)

Jedes Element in `input.facets` kombiniert optional einen aktiven Filter (`query: InFilter`) mit einer gewünschten `terms`-Aggregation (`term: InFacetTerm`).

### 3.1 Aufteilung in `bool.filter` vs. `post_filter`

Damit OR-Facetten die Zähler **ihrer eigenen** Facette nicht einschränken (klassische Facettensuche), werden aktive Facettenfilter unterschiedlich platziert:

- **`boolTerm.and == true` oder `existsTerm != nil`** → landen in `query.bool.filter` (schränken Treffer **und** alle Aggregationen ein).
- **Alle übrigen Facettenfilter (insbesondere `boolTerm.and == false`)** → landen in `post_filter.bool.filter` (schränken nur die Treffer ein, nicht die Aggregationen).

### 3.2 Aufbau der Aggregationen (`aggs`)

Für jede Facette mit gesetztem `f.Term`:

1. **Feldvalidierung:** `f.Term.Field` wird gegen `^(\[[a-zA-Z0-9_.]+\]\.)?[a-zA-Z0-9_.]+$` geprüft. Bei ungültigem Feldnamen bricht `Search` mit einem Fehler ab.
2. **`terms`-Parameter:**
   - `field`: `f.Term.Field`
   - `size`: `f.Term.Size`
   - `min_doc_count`: `f.Term.MinDocCount`
   - `include`:
     - Bei genau **1 Eintrag**: als einzelner String (`f.Term.Include[0]`).
     - Bei **mehr als 1 Eintrag**: als String-Array; dabei werden `size = len(include)` und `min_doc_count = 0` automatisch überschrieben.
   - `exclude`: wenn nicht leer, direkt als String-Array an `termAgg.Exclude` übergeben.
3. **Selbst-ausschließender `filter`-Wrapper:**
   - Es werden alle aktiven `f2.Query` der **anderen** Facetten (`f2.Term.Name != f.Term.Name`) gesammelt.
   - **Wenn mindestens ein anderer Facettenfilter aktiv ist**, wird die Aggregation in ein `filter`-Aggregate mit einer Unteraggregation namens `theAggregation` gewrappt.
   - **Wenn kein anderer Facettenfilter aktiv ist**, wird die `terms`-Aggregation direkt unter `aggs.<name>` abgelegt (kein überflüssiger `match_all`-Wrapper).

```json
{
  "aggs": {
    "category": {
      "terms": {
        "field": "category.keyword",
        "size": 20,
        "min_doc_count": 1,
        "exclude": ["internal"]
      }
    },
    "collection": {
      "filter": {
        "bool": {
          "filter": [
            { "terms": { "category.keyword": ["audio"] } }
          ]
        }
      },
      "aggs": {
        "theAggregation": {
          "terms": {
            "field": "collection.keyword",
            "size": 20,
            "min_doc_count": 1
          }
        }
      }
    }
  }
}
```

Beim Einlesen der Antwort akzeptiert `Search` sowohl `*types.FilterAggregate` (mit Unteraggregation `theAggregation`) als auch direkte `*types.StringTermsAggregate`. Bucket-Keys werden als `FacetValueString` (`string`) oder `FacetValueInt` (`int64`) zurückgegeben.

---

## 4. Volltextsuche (`input.query` & `input.type`)

Der Volltextblock wird **nur** erzeugt, wenn `query != ""`.

### 4.1 Zielfelder nach `SearchType`

| GraphQL `SearchType` | Interner `searchType` | Durchsuchte Felder |
| :--- | :--- | :--- |
| `ALL` (Default) | `"all"` (oder `""`) | Alle `defaultSearchFields` (mit Gewichtung) |
| `AUTHOR` | `"author"` | `persons.name` |
| `ESTATE` | `"estate"` | `collectiontitle` |
| `TITLE` | `"title"` | `title` |
| `FULLTEXT` | `"fulltext"` | `abstract`, `notes.title`, `notes.note`, `media.*.fulltext` (mit Gewichtung) |
| `COLLECTION` | `"collection"` | `collection` |
| `SIGNATURE` | `"signature"` | `signature` |

### 4.2 Standardfelder und Gewichtungs-Priorität

Für `ALL` und `FULLTEXT` bestimmt `getWeight(name)` das Feldgewicht (`<feld>^<gewicht>`) in dieser Reihenfolge:

1. `client.SearchWeights[name]` (Mandanten-Konfiguration)
2. `r.searchWeights[name]` (globale `[elasticsearch.searchweights]`)
3. `defaultSearchWeights[name]` (Fallback im Code)
4. `1.0`

| Feld | Standardgewicht |
| :--- | :--- |
| `title` | `4.0` |
| `persons.name` | `4.0` |
| `collectiontitle` | `2.0` |
| `series` | `2.0` |
| `tags` | `2.0` |
| `category` | `1.5` |
| `notes.title` | `1.2` |
| `abstract` | `1.1` |
| `notes.note` | `1.0` |
| `media.*.fulltext` | `1.0` |

### 4.3 Gruppierung nach Nested-Pfad

Elasticsearch erlaubt `nested`-Felder nicht direkt in derselben `simple_query_string`-Query wie Root-Felder. Deshalb gruppiert `Search` alle gewählten Felder anhand dieser `nestedPrefixes`:

- `persons.` → Pfad `persons`
- `notes.` → Pfad `notes`
- `extra.` → Pfad `extra`
- `meta.` → Pfad `meta`
- `queries.` → Pfad `queries`
- `references.` → Pfad `references`
- `media.audio.`, `media.default.`, `media.gpx.`, `media.image.`, `media.office.`, `media.pdf.`, `media.video.`, `media.webrecorder.` → jeweiliger `media.<typ>`-Pfad

> **Hinweis zu `media.*.fulltext`:** Das Wildcard-Muster `media.*.fulltext` passt auf keines der konkreten Präfixe wie `media.audio.` und landet deshalb in der Root-Gruppe (`path == ""`). Im Mapping ist z. B. `media.audio` als `nested` mit `include_in_root: true` angelegt, sodass Treffer trotzdem über den Root-Index gefunden werden.

Für jede Gruppe entsteht eine `simple_query_string`-Query mit `default_operator: "or"`. Gruppen mit nicht-leerem `path` werden zusätzlich in eine `nested`-Query gewrappt. Alle Gruppen werden als `should`-Liste in `esMust` eingehängt:

```json
{
  "bool": {
    "should": [
      {
        "simple_query_string": {
          "query": "basel jazz",
          "fields": ["title^4", "collectiontitle^2", "series^2", "tags^2", "category^1.5", "abstract^1.1", "media.*.fulltext^1"],
          "default_operator": "or"
        }
      },
      {
        "nested": {
          "path": "persons",
          "query": {
            "simple_query_string": {
              "query": "basel jazz",
              "fields": ["persons.name^4"],
              "default_operator": "or"
            }
          }
        }
      },
      {
        "nested": {
          "path": "notes",
          "query": {
            "simple_query_string": {
              "query": "basel jazz",
              "fields": ["notes.title^1.2", "notes.note^1"],
              "default_operator": "or"
            }
          }
        }
      }
    ]
  }
}
```

### 4.4 Zusätzlicher Relevanz-Boost (`esShould`) bei `ALL`

Nur wenn `searchType == ""` oder `searchType == "all"` ist, werden zusätzlich zwei `should`-Klauseln mit `analyze_wildcard: true` ergänzt, um Titel- und Personentreffer stark nach oben zu ziehen:

```json
[
  {
    "simple_query_string": {
      "query": "basel jazz",
      "fields": ["title^10"],
      "analyze_wildcard": true
    }
  },
  {
    "nested": {
      "path": "persons",
      "query": {
        "simple_query_string": {
          "query": "basel jazz",
          "fields": ["persons.name^5"],
          "analyze_wildcard": true
        }
      }
    }
  }
]
```

Bei gezielten Suchen wie `SIGNATURE`, `COLLECTION`, `ESTATE`, `AUTHOR`, `TITLE` oder `FULLTEXT` läuft dieser Extra-Boost **nicht** mit.

---

## 5. Scoring & Boosting (`function_score`)

Nach dem Zusammenbau von `query.bool` können bis zu zwei `function_score`-Schichten um die Query gewrappt werden. Die Reihenfolge ist fest: **zuerst `fieldWeights` (multiplikativ), dann `AddedBoost` (additiv)**.

### 5.1 Rollen- und Typ-Gewichtung (`fieldWeights`)

Aktiv, wenn `len(fieldWeights) > 0 && query != ""`. Mandantenspezifische `client.FieldWeights` **ersetzen** dabei vollständig die globalen `r.fieldWeights` (kein Merge).

Für jeden `(fieldKey, value) -> weight`-Eintrag mit `weight > 0` zerlegt `parseFieldKey(fieldKey)` den Schlüssel:

- `[persons].role` → `nestedPath = "persons"`, `termField = "persons.role.keyword"`
- `type` → `nestedPath = ""`, `termField = "type.keyword"`

`.keyword` wird automatisch angehängt, falls es fehlt.

- **Nested-Feld (`nestedPath != ""`):** Prüft innerhalb desselben Nested-Dokuments, ob sowohl der Suchbegriff passt (`persons.name` bei `persons`, sonst `<nestedPath>.*`) **als auch** `termField == value`.
- **Root-Feld (`nestedPath == ""`):** Einfacher `term`-Filter auf `termField == value`.

Alle Funktionen werden in einem `function_score` mit **`score_mode: "max"`** und **`boost_mode: "multiply"`** kombiniert (nur der höchste zutreffende Faktor wird mit dem Text-Score multipliziert):

```json
{
  "function_score": {
    "query": { "...": "innere bool-Query" },
    "score_mode": "max",
    "boost_mode": "multiply",
    "functions": [
      {
        "filter": {
          "nested": {
            "path": "persons",
            "query": {
              "bool": {
                "must": [
                  { "simple_query_string": { "query": "basel jazz", "fields": ["persons.name"] } },
                  { "term": { "persons.role.keyword": { "value": "composer" } } }
                ]
              }
            }
          }
        },
        "weight": 1.8
      },
      {
        "filter": {
          "term": { "type.keyword": { "value": "video" } }
        },
        "weight": 1.2
      }
    ]
  }
}
```

> **Hinweis:** Die Schlüssel und Werte werden vor dem Aufbau sortiert (`slices.Sorted`), sodass die Reihenfolge im generierten JSON deterministisch ist.

### 5.2 Aktualitäts-Boost (`client.AddedBoost`)

Wenn `client.AddedBoost = true` gesetzt ist, wird um die bisherige Query ein weiterer `function_score`-Block mit **`score_mode: "sum"`** und **`boost_mode: "sum"`** gelegt. Er addiert einen gestuften Gauß-Decay-Bonus auf das Feld `dateadded` (`DefaultRecencyBoostTiers`):

| Stufe | `origin` | `scale` | `offset` | `decay` | `weight` |
| :--- | :--- | :--- | :--- | :--- | :--- |
| Kurzfristig | `now` | `30d` | `0d` | `0.5` | `0.15` |
| Langfristig | `now` | `335d` | `30d` | `0.1` | `0.10` |
| Fallback (kein Match) | – | – | – | – | `0` |

Jede Decay-Funktion ist mit `"filter": { "exists": { "field": "dateadded" } }` geschützt. Die abschließende Fallback-Funktion mit `"weight": 0` verhindert Elasticsearchs Standardverhalten, bei fehlendem Treffer den Bonus `1.0` zu addieren.

```json
{
  "function_score": {
    "query": { "...": "vorherige Query" },
    "score_mode": "sum",
    "boost_mode": "sum",
    "functions": [
      {
        "filter": { "exists": { "field": "dateadded" } },
        "gauss": {
          "dateadded": { "origin": "now", "scale": "30d", "offset": "0d", "decay": 0.5 }
        },
        "weight": 0.15
      },
      {
        "filter": { "exists": { "field": "dateadded" } },
        "gauss": {
          "dateadded": { "origin": "now", "scale": "335d", "offset": "30d", "decay": 0.1 }
        },
        "weight": 0.10
      },
      {
        "weight": 0
      }
    ]
  }
}
```

---

## 6. Pagination, Cursors & Sortierung

### 6.1 Pagination-Regeln & Limits

- **Standardwerte:** `from = 0`, `size = 36`.
- **Cursor-Vorrang:** Ist `page.cursor` gesetzt und nicht leer, überschreibt der decodierte Cursor sowohl `page.offset` als auch `page.size`.
- **Schutzgrenzen:**
  - `from < 0` → `0`
  - `size < 0` → `25`
  - `size > 500` (`maxPageSize`) → `500`
  - `from + size > 10000` (`maxResultWindow`) → Fehler (`pagination window exceeds maximum`)

### 6.2 Cursor-Format (`pkg/resolver/cursor.go`)

Cursors sind Base64-kodierte JSON-Objekte:

```json
{"from": 36, "size": 36}
```

- `hasNextPage` ist `true`, wenn `TotalCount > from + num`. `endCursor` kodiert `from + num`.
- `hasPreviousPage` ist `true`, wenn `from > 0`. `startCursor` kodiert `max(from - num, 0)`.

### 6.3 Sortierung (`input.sort`)

Jeder Eintrag `{ field, order }` wird wie folgt umgesetzt:

- `field` muss dem Regex `^[a-zA-Z0-9_.]*$` entsprechen (sonst Fehler).
- `order`: `DESC` → `"desc"`, sonst (auch als Default) `"asc"`.

```json
"sort": [
  { "dateadded": { "order": "desc" } }
]
```

> **Hinweis:** `sortFieldRegexp` prüft aktuell nur erlaubte Zeichen, nicht ob das Feld im ES-Mapping existiert, sortierbar oder `nested` ist.

---

## 7. Komplettes End-to-End-Beispiel

### GraphQL-Anfrage

```graphql
query {
  search(
    input: {
      type: ALL
      query: "basel"
      filter: [
        { existsTerm: { field: "poster" } }
      ]
      facets: [
        {
          query: {
            boolTerm: {
              field: "category.keyword"
              values: ["audio", "video"]
              and: false
            }
          }
          term: {
            name: "category"
            field: "category.keyword"
            size: 10
            minDocCount: 1
          }
        }
      ]
      sort: [{ field: "dateadded", order: DESC }]
    }
    page: { offset: 0, size: 12 }
  ) {
    totalCount
    pageInfo { hasNextPage endCursor }
    edges { id score base { signature title { value } } }
    facets { name values { ... on FacetValueString { strVal count } } }
  }
}
```

### Resultierender Elasticsearch-Request

```json
{
  "from": 0,
  "size": 12,
  "_source": {
    "excludes": ["title_vector", "content_vector"]
  },
  "sort": [
    { "dateadded": { "order": "desc" } }
  ],
  "query": {
    "bool": {
      "filter": [
        { "terms": { "acl.meta.keyword": ["global/guest"] } },
        { "exists": { "field": "poster" } }
      ],
      "must": [
        {
          "bool": {
            "should": [
              {
                "simple_query_string": {
                  "query": "basel",
                  "fields": ["title^4", "collectiontitle^2", "series^2", "tags^2", "category^1.5", "abstract^1.1", "media.*.fulltext^1"],
                  "default_operator": "or"
                }
              },
              {
                "nested": {
                  "path": "persons",
                  "query": {
                    "simple_query_string": {
                      "query": "basel",
                      "fields": ["persons.name^4"],
                      "default_operator": "or"
                    }
                  }
                }
              },
              {
                "nested": {
                  "path": "notes",
                  "query": {
                    "simple_query_string": {
                      "query": "basel",
                      "fields": ["notes.title^1.2", "notes.note^1"],
                      "default_operator": "or"
                    }
                  }
                }
              }
            ]
          }
        }
      ],
      "should": [
        {
          "simple_query_string": {
            "query": "basel",
            "fields": ["title^10"],
            "analyze_wildcard": true
          }
        },
        {
          "nested": {
            "path": "persons",
            "query": {
              "simple_query_string": {
                "query": "basel",
                "fields": ["persons.name^5"],
                "analyze_wildcard": true
              }
            }
          }
        }
      ]
    }
  },
  "post_filter": {
    "bool": {
      "filter": [
        { "terms": { "category.keyword": ["audio", "video"] } }
      ]
    }
  },
  "aggs": {
    "category": {
      "terms": {
        "field": "category.keyword",
        "size": 10,
        "min_doc_count": 1
      }
    }
  }
}
```

---

## 8. Weitere Elasticsearch-Operationen

Neben `Search` verwendet `ElasticResolver` folgende Elasticsearch-Aufrufe:

| Methode | ES-Operation | Besonderheiten |
| :--- | :--- | :--- |
| `LoadEntries(ctx, signatures)` | `Mget` | Prüft zuerst den LRU-Cache (`gcache`, 800 Einträge); lädt nur fehlende IDs nach mit `_source.excludes: ["title_vector", "content_vector"]`. |
| `MediathekEntries(ctx, signatures)` | `LoadEntries` | Ruft `evaluateACL` pro geladenem Dokument auf und gibt nur Einträge mit `metaOK == true` zurück. |
| `ReferencesFull(ctx, obj)` | `Search` + `LoadEntries` | **Eingehend:** `Search` mit `query: ""` und `boolTerm`-Filter `[references].signature.keyword` (`and: true`, `values: [obj.ID]`). **Ausgehend:** parst `obj.Extra["references"]` (`;` / `:`, Typ `signature`), lädt via `LoadEntries` und prüft `evaluateACL`. |
| `StoreEntry(ctx, signature, data)` | `Index` | Schreibt das Dokument unter `Id(signature)` und aktualisiert den LRU-Cache. |
| `DeleteEntry(ctx, signature)` | `Delete` | Löscht das Dokument und entfernt es aus dem LRU-Cache. |

### Debugging-Tipp

Über den REST-Endpunkt `/rest/search/*query` (siehe [API Reference](api.md)) lassen sich Suchergebnisse zweier Clients direkt im Markdown-Vergleich auswerten – ideal, um Änderungen an `searchweights`, `fieldweights` oder `addedboost` zu testen.
