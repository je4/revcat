// Package config defines TOML configuration structures and loaders for RevCat
// services and CLI utilities.
package config

import (
	"io/fs"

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

// Client configures authentication, ACL defaults, base filtering, and search
// ranking weights for an individual GraphQL consumer.
type Client struct {
	Name          string                        `toml:"name"`
	Apikey        config.EnvString              `toml:"apikey"`
	Groups        []string                      `toml:"groups"`
	AND           []ClientANDQuery              `toml:"and"`
	JWTKey        config.EnvString              `toml:"jwtkey"`
	JWTMaxAge     config.Duration               `toml:"jwtmaxage"`
	SearchWeights map[string]float64            `toml:"searchweights"`
	FieldWeights  map[string]map[string]float64 `toml:"fieldweights"`
	AddedBoost    bool                          `toml:"addedboost"`
}

// ElasticSearchConfig configures the Elasticsearch connection and global
// ranking weight defaults.
type ElasticSearchConfig struct {
	Endpoint      []string                      `toml:"endpoint"`
	Index         string                        `toml:"index"`
	ApiKey        config.EnvString              `toml:"apikey"`
	Debug         bool                          `toml:"debug"`
	SearchWeights map[string]float64            `toml:"searchweights"`
	FieldWeights  map[string]map[string]float64 `toml:"fieldweights"`
}

// LoadConfig decodes a TOML configuration file from fSys into conf.
// If fp does not exist in fSys, it falls back to reading fallback from the
// current working directory.
func LoadConfig[T any](fSys fs.FS, fp string, conf *T) error {
	if _, err := toml.Decode(BaseConfig, conf); err != nil {
		return errors.Wrapf(err, "error loading config file %v", fp)
	}
	if fSys == nil || fp == "" {
		return nil
	}
	data, err := fs.ReadFile(fSys, fp)
	if err != nil {
		return errors.Wrapf(err, "cannot read file [%v] %s", fSys, fp)
	}
	if _, err := toml.Decode(string(data), conf); err != nil {
		return errors.Wrapf(err, "error loading config file %v", fp)
	}
	return nil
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

	Client []*Client `toml:"client"`

	SyncJWTKey config.EnvString `toml:"syncjwtkey"`
}
