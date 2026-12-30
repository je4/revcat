// Package config defines TOML configuration structures and loaders for RevCat
// services and CLI utilities.
package config

import (
	"io/fs"
	"maps"
	"slices"

	"emperror.dev/errors"
	"github.com/BurntSushi/toml"
	"github.com/je4/utils/v2/pkg/config"
)

// ClientOrQuery matches documents where Field contains any of Values.
type ClientOrQuery struct {
	Field  string   `toml:"field"`
	Values []string `toml:"values"`
}

// ClientANDQuery groups OR conditions that are combined with logical AND in a
// client's mandatory base filter.
type ClientANDQuery struct {
	OR []ClientOrQuery `toml:"or"`
}

// RecencyBoostTier configures a single Gaussian date-decay boost tier applied
// to the Elasticsearch dateadded field.
type RecencyBoostTier struct {
	ScaleDays  float64 `toml:"scaledays"`
	OffsetDays float64 `toml:"offsetdays"`
	Decay      float64 `toml:"decay"`
	Weight     float64 `toml:"weight"`
}

// Client configures authentication, ACL defaults, base filtering, and search
// ranking weights for an individual GraphQL consumer.
type Client struct {
	Name            string                        `toml:"name"`
	Apikey          config.EnvString              `toml:"apikey"`
	Groups          []string                      `toml:"groups"`
	AND             []ClientANDQuery              `toml:"and"`
	JWTKey          config.EnvString              `toml:"jwtkey"`
	JWTMaxAge       config.Duration               `toml:"jwtmaxage"`
	SearchWeights   map[string]float64            `toml:"searchweights"`
	FieldWeights    map[string]map[string]float64 `toml:"fieldweights"`
	AndBoostWeights map[string]float64            `toml:"andboostweights"`
	AddedBoost      bool                          `toml:"addedboost"`
	RecencyBoost    []RecencyBoostTier            `toml:"recencyboost"`
}

// ElasticSearchConfig configures the Elasticsearch connection.
type ElasticSearchConfig struct {
	Endpoint []string         `toml:"endpoint"`
	Index    string           `toml:"index"`
	ApiKey   config.EnvString `toml:"apikey"`
	Debug    bool             `toml:"debug"`
}

// LoadConfig decodes the embedded base TOML configuration into conf and, when
// fSys and fp are provided, overlays the configuration file from fSys.
// Any client fields not explicitly defined in the override file are inherited
// from the default client in base.toml.
func LoadConfig(fSys fs.FS, fp string, conf *RevCatConfig) error {
	if _, err := toml.Decode(BaseConfig, conf); err != nil {
		return errors.Wrapf(err, "error loading config file %v", fp)
	}
	for name, c := range conf.Client {
		if c != nil && c.Name == "" {
			c.Name = name
		}
	}
	if fSys == nil || fp == "" {
		return nil
	}
	defaultClient := cloneClient(conf.Client["default"])
	data, err := fs.ReadFile(fSys, fp)
	if err != nil {
		return errors.Wrapf(err, "cannot read file [%v] %s", fSys, fp)
	}
	var raw struct {
		Client map[string]toml.Primitive `toml:"client"`
	}
	meta, err := toml.Decode(string(data), &raw)
	if err != nil {
		return errors.Wrapf(err, "error loading config file %v", fp)
	}
	if _, err := toml.Decode(string(data), conf); err != nil {
		return errors.Wrapf(err, "error loading config file %v", fp)
	}
	if len(raw.Client) > 0 {
		clients := make(map[string]*Client, len(raw.Client))
		for name, prim := range raw.Client {
			var c *Client
			if defaultClient != nil {
				c = cloneClient(defaultClient)
			} else {
				c = &Client{}
			}
			if err := meta.PrimitiveDecode(prim, c); err != nil {
				return errors.Wrapf(err, "error decoding client %q in %v", name, fp)
			}
			if defaultClient != nil {
				mergeMissingFieldWeights(c, defaultClient)
			}
			c.Name = name
			clients[name] = c
		}
		conf.Client = clients
	}
	return nil
}

func cloneClient(src *Client) *Client {
	if src == nil {
		return nil
	}
	dst := &Client{
		Name:            src.Name,
		Apikey:          src.Apikey,
		Groups:          slices.Clone(src.Groups),
		AND:             cloneClientAND(src.AND),
		JWTKey:          src.JWTKey,
		JWTMaxAge:       src.JWTMaxAge,
		SearchWeights:   maps.Clone(src.SearchWeights),
		AndBoostWeights: maps.Clone(src.AndBoostWeights),
		AddedBoost:      src.AddedBoost,
		RecencyBoost:    slices.Clone(src.RecencyBoost),
	}
	if src.FieldWeights != nil {
		dst.FieldWeights = make(map[string]map[string]float64, len(src.FieldWeights))
		for field, vals := range src.FieldWeights {
			dst.FieldWeights[field] = maps.Clone(vals)
		}
	}
	return dst
}

// mergeMissingFieldWeights restores nested fieldweight entries from def that
// BurntSushi/toml replaced when decoding a partial inner map into dst.
func mergeMissingFieldWeights(dst, def *Client) {
	if len(def.FieldWeights) == 0 {
		return
	}
	if dst.FieldWeights == nil {
		dst.FieldWeights = make(map[string]map[string]float64, len(def.FieldWeights))
	}
	for field, defVals := range def.FieldWeights {
		dstVals, ok := dst.FieldWeights[field]
		if !ok || dstVals == nil {
			dst.FieldWeights[field] = maps.Clone(defVals)
			continue
		}
		for val, w := range defVals {
			if _, exists := dstVals[val]; !exists {
				dstVals[val] = w
			}
		}
	}
}

func cloneClientAND(src []ClientANDQuery) []ClientANDQuery {
	if src == nil {
		return nil
	}
	dst := make([]ClientANDQuery, len(src))
	for i, andQ := range src {
		if andQ.OR == nil {
			continue
		}
		dst[i].OR = make([]ClientOrQuery, len(andQ.OR))
		for j, orQ := range andQ.OR {
			dst[i].OR[j] = ClientOrQuery{
				Field:  orQ.Field,
				Values: slices.Clone(orQ.Values),
			}
		}
	}
	return dst
}

// RevCatConfig holds runtime configuration for the main RevCat server and
// snapshot builder CLI.
type RevCatConfig struct {
	LocalAddr    string `toml:"localaddr"`
	ExternalAddr string `toml:"externaladdr"`
	TLSCert      string `toml:"tlscert"`
	TLSKey       string `toml:"tlskey"`

	LogFile  string `toml:"logfile"`
	LogLevel string `toml:"loglevel"`
	Badger   string `toml:"badger"`

	ElasticSearch ElasticSearchConfig `toml:"elasticsearch"`

	Client map[string]*Client `toml:"client"`

	SyncJWTKey config.EnvString `toml:"syncjwtkey"`
}
