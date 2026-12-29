package resolver

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"emperror.dev/errors"
	"github.com/elastic/go-elasticsearch/v8/typedapi/types"
	"github.com/gin-gonic/gin"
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

var nestedRegexp = regexp.MustCompile(`^\[([^\[\]]+)\]\.(.*)$`)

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

func createFilterQuery(filter *model.InFilter) (*types.Query, error) {
	if filter.ExistsTerm != nil {
		var query = &types.Query{Exists: &types.ExistsQuery{
			Field: filter.ExistsTerm.Field,
		}}
		return query, nil
	} else if filter.BoolTerm != nil && len(filter.BoolTerm.Values) > 0 {
		var query = &types.Query{Bool: &types.BoolQuery{}}
		qList := []types.Query{}
		matches := nestedRegexp.FindStringSubmatch(filter.BoolTerm.Field)
		for _, val := range filter.BoolTerm.Values {
			var subQuery types.Query
			fieldName := filter.BoolTerm.Field
			useMatch := true

			if len(matches) == 3 {
				path := matches[1]
				field := matches[2]
				fullFieldName := fmt.Sprintf("%s.%s", path, field)
				if strings.HasSuffix(field, ".keyword") {
					useMatch = false
				}

				var innerQuery types.Query
				if useMatch {
					innerQuery = types.Query{
						Match: map[string]types.MatchQuery{
							fullFieldName: {Query: fmt.Sprintf("%v", val)},
						},
					}
				} else {
					innerQuery = types.Query{
						Term: map[string]types.TermQuery{
							fullFieldName: {Value: val},
						},
					}
				}

				subQuery = types.Query{
					Nested: &types.NestedQuery{
						Path:  path,
						Query: innerQuery,
					},
				}
			} else {
				if strings.HasSuffix(fieldName, ".keyword") {
					useMatch = false
				}
				if useMatch {
					subQuery = types.Query{
						Match: map[string]types.MatchQuery{
							fieldName: {Query: fmt.Sprintf("%v", val)},
						},
					}
				} else {
					subQuery = types.Query{
						Term: map[string]types.TermQuery{
							fieldName: {Value: val},
						},
					}
				}
			}
			qList = append(qList, subQuery)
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
	//	return types.Query{}, errors.Errorf("unknown filter type")
	return nil, nil
}

func stringsFromContext(ctx context.Context, key string) ([]string, error) {
	stringsAny := ctx.Value(key)
	if stringsAny == nil {
		//return nil, errors.Errorf("no value for '%s' found in context", key)
		return []string{}, nil
	}
	strs, ok := stringsAny.([]string)
	if !ok {
		return nil, errors.Errorf("invalid value type for '%s' found in context", key)
	}
	return strs, nil
}

func stringFromContext(ctx context.Context, key string) (string, error) {
	stringAny := ctx.Value(key)
	if stringAny == nil {
		//return nil, errors.Errorf("no value for '%s' found in context", key)
		return "", nil
	}
	str, ok := stringAny.(string)
	if !ok {
		return "", errors.Errorf("invalid value type for '%s' found in context", key)
	}
	return str, nil
}

func ginContextFromContext(ctx context.Context) (*gin.Context, error) {
	ginContext := ctx.Value("GinContextKey")
	if ginContext == nil {
		err := errors.Errorf("could not retrieve gin.Context")
		return nil, err
	}

	gc, ok := ginContext.(*gin.Context)
	if !ok {
		err := errors.Errorf("gin.Context has wrong type")
		return nil, err
	}
	return gc, nil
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
