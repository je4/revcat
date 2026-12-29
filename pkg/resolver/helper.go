package resolver

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"emperror.dev/errors"
	"github.com/elastic/go-elasticsearch/v8/typedapi/types"
	"github.com/golang-jwt/jwt/v5"
	"github.com/je4/revcat/v2/pkg/sourcetype"
	"github.com/je4/revcat/v2/tools/graph/model"
)

// CheckJWTValid parses and validates a JWT against secret, allowed signing
// algorithms, required exp/iat claims, and maxAge lifetime, returning the map
// claims on success.
func CheckJWTValid(tokenstring string, secret string, alg []string, maxAge time.Duration) (map[string]any, error) {
	token, err := jwt.Parse(tokenstring, func(token *jwt.Token) (any, error) {
		if !slices.Contains(alg, token.Method.Alg()) {
			return nil, fmt.Errorf("unexpected signing method (allowed are %v): %v", alg, token.Header["alg"])
		}

		return []byte(secret), nil
	}, jwt.WithValidMethods(alg), jwt.WithExpirationRequired(), jwt.WithIssuedAt())
	if err != nil {
		return map[string]any{}, fmt.Errorf("invalid token: %w", err)
	}

	if claims, ok := token.Claims.(jwt.MapClaims); ok && token.Valid {
		iat, ok := claims["iat"].(float64)
		if !ok {
			return map[string]any{}, fmt.Errorf("no iat claim in token")
		}
		exp, ok := claims["exp"].(float64)
		if !ok {
			return map[string]any{}, fmt.Errorf("no exp claim in token")
		}
		if time.Unix(int64(iat), 0).Add(maxAge).Before(time.Unix(int64(exp), 0)) {
			return map[string]any{}, fmt.Errorf("token lifetime longer than %v", maxAge)
		}
		return claims, nil
	}
	return map[string]any{}, errors.New("token not valid")
}

// ContextKey is a typed key for request context values shared between the HTTP
// auth middleware and catalog resolvers.
type ContextKey string

const (
	// ContextKeyError carries an authentication error message set by middleware.
	ContextKeyError ContextKey = "error"
	// ContextKeyGroups carries the caller's authorized ACL group slice ([]string).
	ContextKeyGroups ContextKey = "groups"
	// ContextKeyClient carries the authenticated client name (string).
	ContextKeyClient ContextKey = "client"
)

var (
	nestedRegexp     = regexp.MustCompile(`^\[([^\[\]]+)\]\.(.*)$`)
	facetFieldRegexp = regexp.MustCompile(`^(\[[a-zA-Z0-9_.]+\]\.)?[a-zA-Z0-9_.]+$`)
)

// parseFieldKey parses an optional bracketed nested path (e.g.
// "[persons].role") into nestedPath, fullFieldName, and a ".keyword" termField.
func parseFieldKey(fieldKey string) (nestedPath string, fullFieldName string, termField string) {
	matches := nestedRegexp.FindStringSubmatch(fieldKey)
	if len(matches) == 3 {
		nestedPath = matches[1]
		field := matches[2]
		fullFieldName = fmt.Sprintf("%s.%s", nestedPath, field)
	} else {
		nestedPath = ""
		fullFieldName = fieldKey
	}
	termField = fullFieldName
	if !strings.HasSuffix(termField, ".keyword") {
		termField = termField + ".keyword"
	}
	return
}

// mergeFieldWeights merges global and client field weights so client entries
// override global ones while inheriting unspecified fields and values.
// Value keys are deduplicated case-insensitively (preferring client values).
func mergeFieldWeights(global, client map[string]map[string]float64) map[string]map[string]float64 {
	if len(global) == 0 && len(client) == 0 {
		return nil
	}
	merged := make(map[string]map[string]float64, len(global)+len(client))
	mergeInto := func(src map[string]map[string]float64) {
		for fieldKey, valWeights := range src {
			if len(valWeights) == 0 {
				continue
			}
			dst, ok := merged[fieldKey]
			if !ok {
				dst = make(map[string]float64, len(valWeights))
				merged[fieldKey] = dst
			}
			lowerToKey := make(map[string]string, len(dst))
			for k := range dst {
				lowerToKey[strings.ToLower(k)] = k
			}
			for _, val := range slices.Sorted(maps.Keys(valWeights)) {
				lk := strings.ToLower(val)
				if prevKey, exists := lowerToKey[lk]; exists && prevKey != val {
					delete(dst, prevKey)
				}
				dst[val] = valWeights[val]
				lowerToKey[lk] = val
			}
		}
	}
	mergeInto(global)
	mergeInto(client)
	return merged
}

func createFilterQuery(filter *model.InFilter) (*types.Query, error) {
	if filter.ExistsTerm != nil {
		var query = &types.Query{Exists: &types.ExistsQuery{
			Field: filter.ExistsTerm.Field,
		}}
		return query, nil
	} else if filter.BoolTerm != nil && len(filter.BoolTerm.Values) > 0 {
		matches := nestedRegexp.FindStringSubmatch(filter.BoolTerm.Field)
		isNested := len(matches) == 3
		var nestedPath, fullFieldName string
		if isNested {
			nestedPath = matches[1]
			fullFieldName = fmt.Sprintf("%s.%s", nestedPath, matches[2])
		} else {
			fullFieldName = filter.BoolTerm.Field
		}
		isKeyword := strings.HasSuffix(fullFieldName, ".keyword")

		// For OR-semantics on keyword fields, emit a single Terms query instead
		// of N individual Term (or Nested) clauses.
		if !filter.BoolTerm.And && isKeyword {
			termsQuery := types.Query{
				Terms: &types.TermsQuery{
					TermsQuery: map[string]types.TermsQueryField{
						fullFieldName: filter.BoolTerm.Values,
					},
				},
			}
			if isNested {
				termsQuery = types.Query{
					Nested: &types.NestedQuery{
						Path:  nestedPath,
						Query: termsQuery,
					},
				}
			}
			return &termsQuery, nil
		}

		var query = &types.Query{Bool: &types.BoolQuery{}}
		qList := make([]types.Query, 0, len(filter.BoolTerm.Values))
		for _, val := range filter.BoolTerm.Values {
			var innerQuery types.Query
			if isKeyword {
				innerQuery = types.Query{
					Term: map[string]types.TermQuery{
						fullFieldName: {Value: val},
					},
				}
			} else {
				innerQuery = types.Query{
					Match: map[string]types.MatchQuery{
						fullFieldName: {Query: val},
					},
				}
			}
			if isNested {
				innerQuery = types.Query{
					Nested: &types.NestedQuery{
						Path:  nestedPath,
						Query: innerQuery,
					},
				}
			}
			qList = append(qList, innerQuery)
		}
		if len(qList) > 0 {
			if filter.BoolTerm.And {
				query.Bool.Must = qList
			} else {
				query.Bool.Should = qList
				query.Bool.MinimumShouldMatch = 1
			}
		}
		return query, nil
	}
	return nil, nil
}

// evaluateACL performs case-insensitive ACL evaluation against the caller's groups.
func evaluateACL(acl map[string][]string, groups []string) (metaOK, contentOK, mediaProtected bool) {
	normGroups := make(map[string]struct{}, len(groups))
	for _, g := range groups {
		normGroups[strings.ToLower(g)] = struct{}{}
	}
	for t, acls := range acl {
		tLower := strings.ToLower(t)
		if tLower == "content" {
			guestAllowed := false
			for _, a := range acls {
				if strings.ToLower(a) == "global/guest" {
					guestAllowed = true
					break
				}
			}
			mediaProtected = !guestAllowed
		}
		for _, a := range acls {
			if _, ok := normGroups[strings.ToLower(a)]; ok {
				if tLower == "meta" {
					metaOK = true
				} else if tLower == "content" {
					contentOK = true
				}
				break
			}
		}
	}
	return metaOK, contentOK, mediaProtected
}

func authErrorFromContext(ctx context.Context) error {
	if errValue := ctx.Value(ContextKeyError); errValue != nil {
		return errors.Errorf("%s", errValue)
	}
	return nil
}

func stringsFromContext(ctx context.Context, key ContextKey) ([]string, error) {
	stringsAny := ctx.Value(key)
	if stringsAny == nil {
		return []string{}, nil
	}
	strs, ok := stringsAny.([]string)
	if !ok {
		return nil, errors.Errorf("invalid value type for '%s' found in context", key)
	}
	return strs, nil
}

func stringFromContext(ctx context.Context, key ContextKey) (string, error) {
	stringAny := ctx.Value(key)
	if stringAny == nil {
		return "", nil
	}
	str, ok := stringAny.(string)
	if !ok {
		return "", errors.Errorf("invalid value type for '%s' found in context", key)
	}
	return str, nil
}

func sourceMediaToMedia(m *sourcetype.Media) *model.Media {
	if m == nil {
		return nil
	}
	media := &model.Media{
		Name:     m.Name,
		Mimetype: m.Mimetype,
		//		Pronom:      &m.,
		Type:        m.Type,
		URI:         m.Uri,
		Orientation: int(m.Orientation),
		Fulltext:    &m.Fulltext,
		Width:       int(m.Width),
		Height:      int(m.Height),
		Length:      int(m.Duration),
	}
	return media
}

func sourceToMediathekBaseEntry(src *sourcetype.SourceData) *model.MediathekBaseEntry {
	collectionTitle := src.GetCollectionTitle()
	series := src.GetSeries()
	place := src.GetPlace()
	date := src.GetDate()
	url := src.GetUrl()
	publisher := src.GetPublisher()
	rights := src.GetRights()
	license := src.GetLicense()
	srcType := src.GetType()

	var dateAdded *string
	if !src.GetDateAdded().IsZero() {
		dateAddedStr := src.GetDateAdded().Format(time.RFC3339)
		dateAdded = &dateAddedStr
	}

	entry := &model.MediathekBaseEntry{
		ID:                src.GetID(),
		Signature:         src.GetSignature(),
		SignatureOriginal: src.GetSignatureOriginal(),
		CollectionTitle:   &collectionTitle,
		Source:            src.GetSource(),
		Title:             []*model.MultiLangString{}, //src.Title,
		Series:            &series,
		Place:             &place,
		Date:              &date,
		DateAdded:         dateAdded,
		Person:            []*model.Person{},
		Category:          src.GetCategory(),
		Tags:              src.GetTags(),
		URL:               &url,
		Publisher:         &publisher,
		Rights:            &rights,
		License:           &license,
		Type:              &srcType,
		References:        make([]*model.Reference, 0),
		Poster:            sourceMediaToMedia(src.GetPoster()),
		ACL:               make([]*model.ACL, 0),
	}
	for name, acls := range src.GetACL() {
		entry.ACL = append(entry.ACL, &model.ACL{
			Name:   name,
			Groups: acls,
		})
	}
	for _, person := range src.GetPersons() {
		p := &model.Person{
			Name: person.Name,
		}
		if person.Role != "" {
			p.Role = &person.Role
		}
		p.AlternativeNames = person.AlternativeNames
		p.Identifier = []*model.PersonIdentifier{}
		if person.Year != 0 {
			p.Year = &person.Year
		}
		for name, ident := range person.Identifier {
			pi := &model.PersonIdentifier{
				Name: name,
				ID:   ident.ID,
			}
			if ident.URL != "" {
				pi.URL = &ident.URL
			}
			if ident.Additional != "" {
				pi.Additional = &ident.Additional
			}
			p.Identifier = append(p.Identifier, pi)
		}
		entry.Person = append(entry.Person, p)
	}
	title := src.GetTitle()
	entry.Title = append(entry.Title, &model.MultiLangString{
		Lang:       title.Lang().String(),
		Value:      title.ContentString(),
		Translated: false,
	})

	/*
		for _, lang := range title.GetNativeLanguages() {
			entry.Title = append(entry.Title, &model.MultiLangString{
				Lang:       lang.String(),
				Value:      title.Get(lang).ContentString(),
				Translated: false,
			})
		}
		for _, lang := range title.GetTranslatedLanguages() {
			entry.Title = append(entry.Title, &model.MultiLangString{
				Lang:       lang.String(),
				Value:      title.Get(lang).ContentString(),
				Translated: true,
			})
		}
	*/
	return entry
}

// GetClaim extracts a string claim by name from a decoded JWT claim map.
func GetClaim(claim map[string]interface{}, name string) (string, error) {
	val, ok := claim[name]
	if !ok {
		return "", fmt.Errorf("no claim %s found", name)
	}
	valstr, ok := val.(string)
	if !ok {
		return "", fmt.Errorf("claim %s not a string", name)
	}
	return valstr, nil
}
