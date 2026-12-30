package resolver

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"emperror.dev/errors"
	"github.com/bluele/gcache"
	"github.com/elastic/go-elasticsearch/v8"
	"github.com/elastic/go-elasticsearch/v8/typedapi/core/search"
	"github.com/elastic/go-elasticsearch/v8/typedapi/types"
	"github.com/elastic/go-elasticsearch/v8/typedapi/types/enums/functionboostmode"
	"github.com/elastic/go-elasticsearch/v8/typedapi/types/enums/functionscoremode"
	"github.com/elastic/go-elasticsearch/v8/typedapi/types/enums/operator"
	"github.com/elastic/go-elasticsearch/v8/typedapi/types/enums/sortorder"
	"github.com/je4/revcat/v2/config"
	"github.com/je4/revcat/v2/pkg/sourcetype"
	"github.com/je4/revcat/v2/tools/graph/model"
	"github.com/je4/utils/v2/pkg/zLogger"
)

var defaultSearchFields = []string{
	"title",
	"persons.name",
	"collectiontitle",
	"series",
	"tags",
	"category",
	"abstract",
	"notes.title",
	"notes.note",
	"media.*.fulltext",
}

var defaultSearchWeights = map[string]float64{
	"title":            4.0,
	"persons.name":     4.0,
	"collectiontitle":  2.0,
	"series":           2.0,
	"tags":             2.0,
	"category":         1.5,
	"abstract":         1.1,
	"notes.title":      1.2,
	"notes.note":       1.0,
	"media.*.fulltext": 1.0,
}

// NewElasticResolver creates an ElasticResolver targeting index with an
// 800-entry LRU object cache and optional global search and field weights.
func NewElasticResolver(elastic *elasticsearch.TypedClient, index string, clients map[string]*config.Client, searchWeights map[string]float64, fieldWeights map[string]map[string]float64, logger zLogger.ZLogger) *ElasticResolver {
	r := &ElasticResolver{
		elastic:       elastic,
		index:         index,
		searchWeights: searchWeights,
		fieldWeights:  fieldWeights,
		logger:        logger,
		objectCache:   gcache.New(800).LRU().Build(),
		client:        make(map[string]*config.Client, len(clients)),
	}
	for name, client := range clients {
		if client == nil {
			continue
		}
		if client.Name == "" {
			client.Name = name
		}
		r.client[name] = client
	}
	return r
}

// RecencyBoostTier configures a single Gaussian date-decay boost tier applied
// to the Elasticsearch dateadded field.
type RecencyBoostTier struct {
	ScaleDays  float64
	OffsetDays float64
	Decay      float64
	Weight     float64
}

// DefaultRecencyBoostTiers defines the default short-term (30d) and long-term
// (335d) Gaussian recency boost tiers for clients with AddedBoost enabled.
var DefaultRecencyBoostTiers = []RecencyBoostTier{
	{ScaleDays: 30, OffsetDays: 0, Decay: 0.5, Weight: 0.15},
	{ScaleDays: 335, OffsetDays: 30, Decay: 0.1, Weight: 0.10},
}

// ElasticResolver implements Resolver against an Elasticsearch 8 index with
// per-client filtering, ACL enforcement, scoring boosts, and an LRU cache.
type ElasticResolver struct {
	elastic       *elasticsearch.TypedClient
	logger        zLogger.ZLogger
	index         string
	objectCache   gcache.Cache
	client        map[string]*config.Client
	searchWeights map[string]float64
	fieldWeights  map[string]map[string]float64
}

// BuildBaseFilter constructs the mandatory Elasticsearch filter clauses for a
// client: its configured AND/OR category/field filters combined with an
// acl.meta.keyword filter covering client.Groups and any caller groups.
func BuildBaseFilter(client *config.Client, groups ...string) ([]types.Query, error) {
	/*
		client, ok := r.client[clientName]
		if !ok {
			return nil, errors.Errorf("client '%s' not found", clientName)
		}
	*/
	baseQuery := types.BoolQuery{
		Must: []types.Query{},
	}
	for _, and := range client.AND {
		andQuery := types.Query{
			Bool: &types.BoolQuery{
				MinimumShouldMatch: 1,
				Should:             []types.Query{},
			},
		}
		for _, q := range and.OR {
			if q.Field == "" {
				continue
			}
			andQuery.Bool.Should = append(andQuery.Bool.Should, types.Query{
				Terms: &types.TermsQuery{
					TermsQuery: map[string]types.TermsQueryField{
						q.Field: q.Values,
					},
				},
			})
		}
		baseQuery.Must = append(baseQuery.Must, andQuery)

	}
	grps := []string{}
	for _, grp := range client.Groups {
		grps = append(grps, strings.ToLower(grp))
	}
	for _, grp := range groups {
		grps = append(grps, strings.ToLower(grp))
	}
	slices.Sort(grps)
	grps = slices.Compact(grps)

	var esFilter = []types.Query{}
	if len(baseQuery.Must) > 0 || len(baseQuery.Should) > 0 {
		esFilter = append(esFilter, types.Query{Bool: &baseQuery})
	}
	if len(grps) == 0 {
		// Fail closed: without any groups, match no documents in Elasticsearch
		// so TotalCount and facets never leak unfiltered data.
		esFilter = append(esFilter, types.Query{
			Bool: &types.BoolQuery{
				MustNot: []types.Query{
					{MatchAll: types.NewMatchAllQuery()},
				},
			},
		})
	} else {
		esFilter = append(esFilter, types.Query{
			Terms: &types.TermsQuery{
				TermsQuery: map[string]types.TermsQueryField{
					"acl.meta.keyword": grps,
				},
			},
		})
	}

	return esFilter, nil
}

// LoadEntries fetches SourceData entries by ID, serving cache hits from the
// LRU objectCache and batch-loading misses via Elasticsearch Mget (excluding
// dense vector fields).
func (r *ElasticResolver) LoadEntries(ctx context.Context, signatures []string) ([]sourcetype.SourceData, error) {
	var result = make([]sourcetype.SourceData, 0)
	var newSignatures = make([]string, 0)
	for _, signature := range signatures {
		if obj, err := r.objectCache.Get(signature); err == nil {
			if source, ok := obj.(sourcetype.SourceData); ok {
				result = append(result, source)
				continue
			}
		}
		newSignatures = append(newSignatures, signature)
	}
	if len(newSignatures) > 0 {
		mgetResponse, err := r.elastic.Mget().Index(r.index).Ids(newSignatures...).SourceExcludes_("title_vector", "content_vector").Do(ctx)
		if err != nil {
			return nil, errors.Wrapf(err, "cannot load '%s' entries %v", r.index, signatures)
		}
		for _, docInt := range mgetResponse.Docs {
			doc, ok := docInt.(*types.GetResult)
			if !ok {
				return nil, errors.Errorf("cannot convert doc %v to map", docInt)
			}
			if !doc.Found || doc.Source_ == nil {
				continue
			}
			jsonBytes := doc.Source_
			source := sourcetype.SourceData{ID: doc.Id_}
			if err := json.Unmarshal(jsonBytes, &source); err != nil {
				return nil, errors.Wrapf(err, "cannot unmarshal source %v", source)
			}
			result = append(result, source)
			if err := r.objectCache.Set(doc.Id_, source); err != nil {
				r.logger.Error().Err(err).Msgf("cannot cache item '%s'", doc.Id_)
			}
		}
	}
	return result, nil
}

const (
	maxPageSize     = 500
	maxResultWindow = 10000
)

var sortFieldRegexp = regexp.MustCompile(`^[a-zA-Z0-9_.]*$`)

type _sortField struct {
	a any
}

func (s *_sortField) SortCombinationsCaster() *types.SortCombinations {
	var sortCombinations types.SortCombinations = any(s.a)
	return &sortCombinations
}

var _ types.SortCombinations = (*_sortField)(nil)

// Search executes a full-text search against the Elasticsearch index,
// applying client base filters, ACL scoping, facet aggregations with
// post-filtering, role/type function_score weights, and optional Gaussian
// recency boosts.
func (r *ElasticResolver) Search(
	ctx context.Context,
	searchType string,
	query string,
	facets []*model.InFacet,
	filter []*model.InFilter,
	first *int, size *int, cursor *string,
	sort []*model.SortField) (*model.SearchResult, error) {
	if err := authErrorFromContext(ctx); err != nil {
		return nil, err
	}
	var from = 0
	var num = 36

	if first != nil {
		from = *first
	}
	if size != nil {
		num = *size
	}
	if cursor != nil && *cursor != "" {
		crs, err := DecodeCursor(*cursor)
		if err != nil {
			return nil, errors.Wrapf(err, "cannot decode cursor '%s'", *cursor)
		}
		from = crs.From
		num = crs.Size
	}

	if from < 0 {
		from = 0
	}
	if num < 0 {
		num = 25
	}
	if num > maxPageSize {
		num = maxPageSize
	}
	if from+num > maxResultWindow {
		return nil, errors.Errorf("pagination window exceeds maximum (%d): from=%d, size=%d", maxResultWindow, from, num)
	}
	groups, err := stringsFromContext(ctx, ContextKeyGroups)
	if err != nil {
		return nil, errors.Wrap(err, "cannot get groups from context")
	}
	clientName, err := stringFromContext(ctx, ContextKeyClient)
	if err != nil || clientName == "" {
		return nil, errors.Wrap(err, "cannot get client from context")
	}

	client, ok := r.client[clientName]
	if !ok {
		return nil, errors.Errorf("client '%s' not found", clientName)
	}
	esFilter, err := BuildBaseFilter(client, groups...)
	if err != nil {
		return nil, errors.Wrap(err, "cannot build base filter")
	}
	var esPostFilter = []*types.Query{
		//		types.Query{Bool: &baseQuery},
		//		types.Query{Bool: &aclQuery},
	}
	var esAggs = map[string]types.Aggregations{}

	seenExists := map[string]struct{}{}
	for _, f := range filter {
		if f.ExistsTerm != nil {
			if _, ok := seenExists[f.ExistsTerm.Field]; ok {
				continue
			}
			seenExists[f.ExistsTerm.Field] = struct{}{}
		}
		newFilter, err := createFilterQuery(f)
		if err != nil {
			return nil, errors.Wrapf(err, "cannot create filter query for %v", f)
		}
		if newFilter != nil {
			esFilter = append(esFilter, *newFilter)
		}
	}

	for _, f := range facets {
		if f.Query == nil {
			continue
		}
		if f.Query.ExistsTerm != nil {
			if _, ok := seenExists[f.Query.ExistsTerm.Field]; ok {
				continue
			}
			seenExists[f.Query.ExistsTerm.Field] = struct{}{}
		}
		newFilter, err := createFilterQuery(f.Query)
		if err != nil {
			return nil, errors.Wrapf(err, "cannot create facet filter query for %v", f)
		}
		if newFilter != nil {
			if f.Query.ExistsTerm != nil {
				esFilter = append(esFilter, *newFilter)
			} else if f.Query.BoolTerm != nil && f.Query.BoolTerm.And {
				esFilter = append(esFilter, *newFilter)
			} else {
				esPostFilter = append(esPostFilter, newFilter)
			}
		}
	}
	for _, f := range facets {
		facetFilter := []*types.Query{}
		seenFacetExists := map[string]struct{}{}
		//aggInclude := []string{}
		for _, f2 := range facets {
			if f.Term != nil && f2.Term != nil && f2.Term.Name == f.Term.Name {
				continue
			}
			if f2.Query == nil {
				continue
			}
			if f2.Query.ExistsTerm != nil {
				if _, ok := seenFacetExists[f2.Query.ExistsTerm.Field]; ok {
					continue
				}
				seenFacetExists[f2.Query.ExistsTerm.Field] = struct{}{}
			}
			newFilter, err := createFilterQuery(f2.Query)
			if err != nil {
				return nil, errors.Wrapf(err, "cannot create facet filter query for %v", f2)
			}
			if newFilter != nil {
				facetFilter = append(facetFilter, newFilter)
			}
		}
		if f.Term != nil {
			if !facetFieldRegexp.MatchString(f.Term.Field) {
				return nil, errors.Errorf("invalid facet field '%s'", f.Term.Field)
			}
			termAgg := &types.TermsAggregation{
				Field:       &f.Term.Field,
				Size:        &f.Term.Size,
				MinDocCount: &f.Term.MinDocCount,
			}
			if len(f.Term.Include) == 1 {
				termAgg.Include = f.Term.Include[0]
			} else if len(f.Term.Include) > 1 {
				termAgg.Include = f.Term.Include
				termAgg.Size = new(len(f.Term.Include))
				termAgg.MinDocCount = new(0)
			}
			if len(f.Term.Exclude) > 0 {
				termAgg.Exclude = f.Term.Exclude
			}

			var agg types.Aggregations
			if len(facetFilter) > 0 {
				agg = types.Aggregations{
					Filter: &types.Query{
						Bool: &types.BoolQuery{
							Filter: []types.Query{},
						},
					},
					Aggregations: map[string]types.Aggregations{
						"theAggregation": {
							Terms: termAgg,
						},
					},
				}
				for _, ff := range facetFilter {
					if ff != nil {
						agg.Filter.Bool.Filter = append(agg.Filter.Bool.Filter, *ff)
					}
				}
			} else {
				agg = types.Aggregations{
					Terms: termAgg,
				}
			}
			esAggs[f.Term.Name] = agg
		}
	}

	esMust := []types.Query{}
	esShould := []types.Query{}
	//var artistBoost float32 = 1.5
	nestedPrefixes := []string{
		"persons.",
		"notes.",
		"extra.",
		"meta.",
		"queries.",
		"references.",
		"media.audio.",
		"media.default.",
		"media.gpx.",
		"media.image.",
		"media.office.",
		"media.pdf.",
		"media.video.",
		"media.webrecorder.",
	}
	if query != "" {
		getWeight := func(name string) float64 {
			if client != nil && client.SearchWeights != nil {
				if w, ok := client.SearchWeights[name]; ok {
					return w
				}
			}
			if r.searchWeights != nil {
				if w, ok := r.searchWeights[name]; ok {
					return w
				}
			}
			if def, ok := defaultSearchWeights[name]; ok {
				return def
			}
			return 1.0
		}

		// 1. Definition der Felder
		fields := make([]string, len(defaultSearchFields))
		for i, name := range defaultSearchFields {
			fields[i] = fmt.Sprintf("%s^%v", name, getWeight(name))
		}

		// Filterung nach searchType
		switch searchType {
		case "author":
			fields = []string{"persons.name"}
		case "estate":
			fields = []string{"collectiontitle"}
		case "title":
			fields = []string{"title"}
		case "fulltext":
			fields = []string{
				fmt.Sprintf("abstract^%v", getWeight("abstract")),
				fmt.Sprintf("notes.title^%v", getWeight("notes.title")),
				fmt.Sprintf("notes.note^%v", getWeight("notes.note")),
				fmt.Sprintf("media.*.fulltext^%v", getWeight("media.*.fulltext")),
			}
		case "collection":
			fields = []string{"collection"}
		case "signature":
			fields = []string{"signature"}
		}

		// 2. Felder nach Nested-Pfad gruppieren
		// Wir unterscheiden zwischen Root-Feldern und Nested-Feldern (persons, notes)
		fieldGroups := make(map[string][]string)
		for _, f := range fields {
			found := false
			for _, prefix := range nestedPrefixes {
				if strings.HasPrefix(f, prefix) {
					path := strings.TrimSuffix(prefix, ".")
					fieldGroups[path] = append(fieldGroups[path], f)
					found = true
					break
				}
			}
			if !found {
				// Alles andere (inkl. media.* da media kein nested-Typ im Mapping ist)
				fieldGroups[""] = append(fieldGroups[""], f)
			}
		}

		// 3. Für jede Gruppe eine Query bauen und mit "Should" (ODER) verknüpfen
		var subQueries []types.Query
		for path, groupFields := range fieldGroups {
			sqs := types.Query{
				SimpleQueryString: &types.SimpleQueryStringQuery{
					Query:           query,
					Fields:          groupFields,
					DefaultOperator: &operator.Or,
				},
			}

			if path != "" {
				// In Nested-Query einpacken
				subQueries = append(subQueries, types.Query{
					Nested: &types.NestedQuery{
						Path:  path,
						Query: sqs,
					},
				})
			} else {
				subQueries = append(subQueries, sqs)
			}
		}

		// 4. Die Teilabfragen in esMust einfügen (als ODER-Block)
		if len(subQueries) > 0 {
			esMust = append(esMust, types.Query{
				Bool: &types.BoolQuery{
					Should: subQueries,
				},
			})
		}

		if searchType == "" || searchType == "all" {
			esShould = append(esShould,
				types.Query{
					SimpleQueryString: &types.SimpleQueryStringQuery{
						Query:           query,
						Fields:          []string{"title^10"},
						AnalyzeWildcard: new(true),
						DefaultOperator: &operator.And,
					},
				},
				types.Query{
					Nested: &types.NestedQuery{
						Path: "persons",
						Query: types.Query{
							SimpleQueryString: &types.SimpleQueryStringQuery{
								Query:           query,
								Fields:          []string{"persons.name^5"},
								AnalyzeWildcard: new(true),
								DefaultOperator: &operator.And,
							},
						},
					},
				},
			)
		}
		/*
			esShould = append(esShould, types.Query{
				Nested: &types.NestedQuery{
					Path: "persons",
					Query: types.Query{
						Match: map[string]types.MatchQuery{
							"persons.name": types.MatchQuery{
								Query:     query,
								Fuzziness: "AUTO",
							},
						},
					},
					Boost: &artistBoost,
				},
			})
		*/
	}

	searchRequest := &search.Request{}
	if len(esAggs) > 0 {
		searchRequest.Aggregations = esAggs
	}
	if len(esPostFilter) > 0 {
		searchRequest.PostFilter = &types.Query{
			Bool: &types.BoolQuery{
				Filter: []types.Query{},
			},
		}
		for _, f := range esPostFilter {
			if f != nil {
				searchRequest.PostFilter.Bool.Filter = append(searchRequest.PostFilter.Bool.Filter, *f)
			}
		}
	}
	if searchRequest.Query == nil {
		searchRequest.Query = &types.Query{
			Bool: &types.BoolQuery{
				Filter: esFilter, // []types.Query{},
				Must:   esMust,
				Should: esShould,
			},
		}
	}
	var clientFieldWeights map[string]map[string]float64
	if client != nil {
		clientFieldWeights = client.FieldWeights
		if len(clientFieldWeights) == 0 && r.logger != nil {
			r.logger.Debug().Msgf("client field weights not found for client %s", client.Name)
		}
	}
	fieldWeights := mergeFieldWeights(r.fieldWeights, clientFieldWeights)

	if len(fieldWeights) > 0 && query != "" && searchRequest.Query != nil {
		fieldKeys := slices.Sorted(maps.Keys(fieldWeights))

		var scoreFunctions []types.FunctionScore
		for _, fieldKey := range fieldKeys {
			valWeights := fieldWeights[fieldKey]
			if len(valWeights) == 0 {
				continue
			}
			nestedPath, _, termField := parseFieldKey(fieldKey)

			vals := slices.Sorted(maps.Keys(valWeights))

			for _, val := range vals {
				weight := valWeights[val]
				if weight <= 0 {
					continue
				}
				w := types.Float64(weight)
				rVal := val

				if nestedPath != "" {
					searchField := nestedPath + ".*"
					if nestedPath == "persons" {
						searchField = "persons.name"
					}
					scoreFunctions = append(scoreFunctions, types.FunctionScore{
						Filter: &types.Query{
							Nested: &types.NestedQuery{
								Path: nestedPath,
								Query: types.Query{
									Bool: &types.BoolQuery{
										Must: []types.Query{
											{
												SimpleQueryString: &types.SimpleQueryStringQuery{
													Query:           query,
													Fields:          []string{searchField},
													DefaultOperator: &operator.And,
												},
											},
											{
												Term: map[string]types.TermQuery{
													termField: {
														Value:           rVal,
														CaseInsensitive: new(true),
													},
												},
											},
										},
									},
								},
							},
						},
						Weight: &w,
					})
				} else {
					scoreFunctions = append(scoreFunctions, types.FunctionScore{
						Filter: &types.Query{
							Term: map[string]types.TermQuery{
								termField: {
									Value:           rVal,
									CaseInsensitive: new(true),
								},
							},
						},
						Weight: &w,
					})
				}
			}
		}

		if len(scoreFunctions) > 0 {
			scoreMode := functionscoremode.Max
			boostMode := functionboostmode.Multiply

			searchRequest.Query = &types.Query{
				FunctionScore: &types.FunctionScoreQuery{
					Query:     searchRequest.Query,
					Functions: scoreFunctions,
					ScoreMode: &scoreMode,
					BoostMode: &boostMode,
				},
			}
		}
	}
	if client.AddedBoost {
		dateBoost := func(scale, offset string, decay, weight float64) types.FunctionScore {
			return types.FunctionScore{
				Filter: &types.Query{Exists: &types.ExistsQuery{Field: "dateadded"}},
				Gauss: &types.DateDecayFunction{
					DecayFunctionBaseDateMathDuration: map[string]types.DecayPlacementDateMathDuration{
						"dateadded": {
							Origin: new("now"),
							Scale:  scale,
							Offset: offset,
							Decay:  new(types.Float64(decay)),
						},
					},
				},
				Weight: new(types.Float64(weight)),
			}
		}
		functions := make([]types.FunctionScore, 0, len(DefaultRecencyBoostTiers)+1)
		for _, tier := range DefaultRecencyBoostTiers {
			functions = append(functions, dateBoost(
				fmt.Sprintf("%.0fd", tier.ScaleDays),
				fmt.Sprintf("%.0fd", tier.OffsetDays),
				tier.Decay,
				tier.Weight,
			))
		}
		// Without a matching function Elasticsearch defaults to 1.
		// This keeps the bonus at zero when dateadded is missing.
		functions = append(functions, types.FunctionScore{Weight: new(types.Float64(0))})
		// Add the recency bonus after any role weighting.
		searchRequest.Query = &types.Query{
			FunctionScore: &types.FunctionScoreQuery{
				Query:     searchRequest.Query,
				Functions: functions,
				ScoreMode: &functionscoremode.Sum,
				BoostMode: &functionboostmode.Sum,
			},
		}
	}
	sorts := []*types.SortOptions{}
	for _, s := range sort {
		if !sortFieldRegexp.MatchString(s.Field) {
			return nil, errors.Errorf("invalid sort field '%s'", s.Field)
		}
		var order sortorder.SortOrder
		switch s.Order {
		case model.SortOrderDesc:
			order = sortorder.Desc
		default:
			order = sortorder.Asc
		}
		sort := &types.SortOptions{SortOptions: map[string]types.FieldSort{
			s.Field: {Order: &order},
		}}
		sorts = append(sorts, sort)
	}
	/*
		if searchRequest.Query != nil {
			boostQuery := &types.Query{
				Boosting: &types.BoostingQuery{
					Positive: searchRequest.Query,
					Negative: &types.Query{
						Bool: &types.BoolQuery{
							MustNot: []types.Query{
								types.Query{
									Exists: &types.ExistsQuery{
										Field: "poster",
									},
								},
							},
						},
					},
					NegativeBoost: 0.85,
				},
			}
			searchRequest.Query = boostQuery
		}

	*/

	elasticQuery := r.elastic.Search().
		Index(r.index).
		SourceExcludes_("title_vector", "content_vector").
		Request(searchRequest).
		From(from).
		Size(num)

	if len(sorts) > 0 {
		var sss []types.SortCombinations = []types.SortCombinations{}
		for _, sort := range sorts {
			sss = append(sss, &_sortField{a: *sort})
		}
		elasticQuery = elasticQuery.Sort(sss...)
	}
	resp, err := elasticQuery.Do(ctx)
	if err != nil {
		return nil, errors.Wrapf(err, "cannot search for '%s'", query)
	}
	var result = &model.SearchResult{
		TotalCount: int(resp.Hits.Total.Value),
		Edges:      make([]*model.MediathekFullEntry, 0),
		Facets:     make([]*model.Facet, 0),
		PageInfo:   &model.PageInfo{},
	}
	for name, bucketAny := range resp.Aggregations {
		facet := &model.Facet{
			Name:   name,
			Values: make([]model.FacetValue, 0),
		}
		var theAgg types.Aggregate
		switch agg := bucketAny.(type) {
		case *types.FilterAggregate:
			var ok bool
			theAgg, ok = agg.Aggregations["theAggregation"]
			if !ok {
				return nil, errors.Errorf("theAggregation not found in filter aggregate %s", name)
			}
		case *types.StringTermsAggregate:
			theAgg = agg
		default:
			return nil, errors.Errorf("unknown base bucket type %T in %s", bucketAny, name)
		}
		switch bucket := theAgg.(type) {
		case *types.StringTermsAggregate:
			switch bucketType1 := bucket.Buckets.(type) {
			case []types.StringTermsBucket:
				for _, stb := range bucketType1 {
					switch kt := stb.Key.(type) {
					case string:
						facet.Values = append(facet.Values, &model.FacetValueString{
							StrVal: kt,
							Count:  int(stb.DocCount),
						})
					case int64:
						intVal := int(kt)
						facet.Values = append(facet.Values, &model.FacetValueInt{
							IntVal: intVal,
							Count:  int(stb.DocCount),
						})
					default:
						return nil, errors.Errorf("unknown bucket key type of StringTermsBucket key %T", kt)
					}
				}
				//			case map[string]any:
			default:
				return nil, errors.Errorf("unknown bucket type of StringTermsAggregate %T", bucketType1)
			}
		default:
			return nil, errors.Errorf("unknown bucket type %T", bucket)
		}
		result.Facets = append(result.Facets, facet)
	}
	//r.logger.Debug().Msgf("total count %d, from %d, num %d", result.TotalCount, from, num)
	if result.TotalCount > from+num {
		result.PageInfo.HasNextPage = true
		nFrom := from + num
		if r.logger != nil {
			r.logger.Debug().Msgf("next: from %d, num %d", nFrom, num)
		}
		if result.PageInfo.EndCursor, err = NewCursor(nFrom, num).Encode(); err != nil {
			return nil, errors.Wrap(err, "cannot marshal end cursor")
		}
	}
	if from > 0 {
		result.PageInfo.HasPreviousPage = true
		nFrom := max(from-num, 0)
		if r.logger != nil {
			r.logger.Debug().Msgf("prev: from %d, num %d", nFrom, num)
		}
		if result.PageInfo.StartCursor, err = NewCursor(nFrom, num).Encode(); err != nil {
			return nil, errors.Wrap(err, "cannot marshal start cursor")
		}
	}
	for _, hit := range resp.Hits.Hits {
		source := &sourcetype.SourceData{}
		if hit.Id_ != nil {
			source.ID = *hit.Id_
		}
		if err := json.Unmarshal(hit.Source_, source); err != nil {
			return nil, errors.Wrapf(err, "cannot unmarshal hit %v", hit)
		}
		metaOK, contentOK, mediaProtected := evaluateACL(source.ACL, groups)
		if metaOK {
			entry := r.sourceToMediathekFullEntry(nil, source, contentOK, mediaProtected)
			if hit.Score_ != nil {
				scoreVal := float64(*hit.Score_)
				entry.Score = &scoreVal
			}
			result.Edges = append(result.Edges, entry)
		}
	}
	return result, nil
}

func (r *ElasticResolver) sourceToMediathekFullEntry(_ context.Context, src *sourcetype.SourceData, mediaVisible, mediaProtected bool) *model.MediathekFullEntry {
	entry := &model.MediathekFullEntry{
		ID:             src.GetID(),
		Base:           sourceToMediathekBaseEntry(src),
		Notes:          []*model.Note{},
		Abstract:       []*model.MultiLangString{}, //&src.Abstract,
		ReferencesFull: []*model.MediathekBaseEntry{},
		Extra:          []*model.KeyValue{},
		Media:          []*model.MediaList{},
	}
	/*
		var refSignatures = make([]string, 0)
		for _, ref := range src.GetReferences() {
			if ref.Type == "signature" {
				refSignatures = append(refSignatures, ref.Signature)
			}
		}
		if len(refSignatures) > 0 {
			refs, err := r.loadEntries(ctx, refSignatures)
			if err != nil {
				r.logger.Error().Err(err).Msgf("cannot load references %v", refSignatures)
			}
			for _, ref := range refs {
				if ref.Signature == src.GetSignature() {
					// prevent recursion
					continue
				}
				entry.ReferencesFull = append(entry.ReferencesFull, sourceToMediathekBaseEntry(&ref))
			}
		}
	*/
	abstract := src.GetAbstract()
	for _, lang := range abstract.GetNativeLanguages() {
		entry.Abstract = append(entry.Abstract, &model.MultiLangString{
			Lang:       lang.String(),
			Value:      abstract.Get(lang).ContentString(),
			Translated: false,
		})
	}
	for _, lang := range abstract.GetTranslatedLanguages() {
		entry.Abstract = append(entry.Abstract, &model.MultiLangString{
			Lang:       lang.String(),
			Value:      abstract.Get(lang).ContentString(),
			Translated: true,
		})
	}
	for _, note := range src.GetNotes() {
		entry.Notes = append(entry.Notes, &model.Note{
			Title: &note.Title,
			Text:  string(note.Note),
		})
	}
	extra := src.GetExtra()
	if extra != nil {
		for key, val := range *extra {
			entry.Extra = append(entry.Extra, &model.KeyValue{
				Key:   key,
				Value: val,
			})
		}
	}
	entry.Base.MediaVisible = mediaVisible
	entry.Base.MediaProtected = mediaProtected
	entry.Base.MediaCount = []*model.MediaCount{}
	media := src.GetMedia()
	if media != nil {
		for key, ml := range media {
			entry.Base.MediaCount = append(entry.Base.MediaCount, &model.MediaCount{
				Type:  key,
				Count: len(ml),
			})
			mediaList := &model.MediaList{
				Type:  key,
				Items: make([]*model.Media, 0),
			}
			for _, mediaItem := range ml {
				mediaList.Items = append(mediaList.Items, sourceMediaToMedia(&mediaItem))
			}
			entry.Media = append(entry.Media, mediaList)
		}
	}

	return entry
}

// MediathekEntries is the resolver for the mediathekEntries field.
func (r *ElasticResolver) MediathekEntries(ctx context.Context, signatures []string) ([]*model.MediathekFullEntry, error) {
	if err := authErrorFromContext(ctx); err != nil {
		return nil, err
	}
	docs, err := r.LoadEntries(ctx, signatures)
	if err != nil {
		return nil, errors.Wrapf(err, "cannot load entries %v", signatures)
	}

	entries := make([]*model.MediathekFullEntry, 0)
	groups, err := stringsFromContext(ctx, ContextKeyGroups)
	if err != nil {
		return nil, errors.Wrap(err, "cannot get groups from context")
	}
	for _, doc := range docs {
		metaOK, contentOK, mediaProtected := evaluateACL(doc.ACL, groups)
		if metaOK {
			entry := r.sourceToMediathekFullEntry(ctx, &doc, contentOK, mediaProtected)
			entries = append(entries, entry)
		}
	}
	return entries, nil
}

// ReferencesFull resolves both incoming references (entries whose
// [references].signature.keyword equals obj.ID) and outgoing signature
// references listed in obj.Extra["references"], enforcing meta ACL access.
func (r *ElasticResolver) ReferencesFull(ctx context.Context, obj *model.MediathekFullEntry) ([]*model.MediathekBaseEntry, error) {
	if err := authErrorFromContext(ctx); err != nil {
		return nil, err
	}
	var result = make([]*model.MediathekBaseEntry, 0)
	sr, err := r.Search(ctx, "all", "", nil, []*model.InFilter{
		{
			BoolTerm: &model.InFilterBoolTerm{
				Field:  "[references].signature.keyword",
				And:    true,
				Values: []string{obj.ID},
			},
		},
	}, nil, nil, nil, nil)
	if err != nil {
		return nil, errors.Wrapf(err, "cannot search incoming references for '%s'", obj.ID)
	}
	for _, edge := range sr.Edges {
		result = append(result, edge.Base)
	}

	var refSignatures = make([]string, 0)
	for _, extra := range obj.Extra {
		if extra.Key == "references" {
			for _, ref := range strings.Split(extra.Value, ";") {
				refParts := strings.Split(ref, ":")
				if len(refParts) != 2 {
					r.logger.Error().Msgf("invalid reference '%s' for object %s", ref, obj.ID)
					continue
				}
				if refParts[0] == "signature" {
					refSignatures = append(refSignatures, refParts[1])
				}
			}
		}
	}
	if len(refSignatures) == 0 {
		return result, nil
	}
	docs, err := r.LoadEntries(ctx, refSignatures)
	if err != nil {
		return nil, errors.Wrapf(err, "cannot load entries %v", refSignatures)
	}
	groups, err := stringsFromContext(ctx, ContextKeyGroups)
	if err != nil {
		return nil, errors.Wrap(err, "cannot get groups from context")
	}
	for _, doc := range docs {
		metaOK, _, _ := evaluateACL(doc.ACL, groups)
		if metaOK {
			entry := sourceToMediathekBaseEntry(&doc)
			result = append(result, entry)
		}
	}
	return result, nil
}

// StoreEntry indexes data under signature in Elasticsearch and updates the LRU
// objectCache.
func (r *ElasticResolver) StoreEntry(ctx context.Context, signature string, data *sourcetype.SourceData) error {
	if signature == "" && data != nil {
		signature = data.Signature
	}
	if signature == "" {
		return errors.New("signature is empty")
	}
	_, err := r.elastic.Index(r.index).Id(signature).Request(data).Do(ctx)
	if err != nil {
		return errors.Wrapf(err, "cannot store '%s' entry in index '%s'", signature, r.index)
	}
	if data != nil {
		sourceCopy := *data
		sourceCopy.ID = signature
		if err := r.objectCache.Set(signature, sourceCopy); err != nil {
			r.logger.Error().Err(err).Msgf("cannot cache item '%s'", signature)
		}
	}
	return nil
}

// DeleteEntry deletes the document with ID signature from Elasticsearch and
// evicts it from the LRU objectCache.
func (r *ElasticResolver) DeleteEntry(ctx context.Context, signature string) error {
	if signature == "" {
		return errors.New("signature is empty")
	}
	_, err := r.elastic.Delete(r.index, signature).Do(ctx)
	if err != nil {
		return errors.Wrapf(err, "cannot delete '%s' entry from index '%s'", signature, r.index)
	}
	r.objectCache.Remove(signature)
	return nil
}

var _ Resolver = (*ElasticResolver)(nil)
