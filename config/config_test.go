package config

import (
	"os"
	"testing"
	"testing/fstest"
	"time"
)

func TestLoadConfig_DefaultClientOnly(t *testing.T) {
	conf := &RevCatConfig{}
	if err := LoadConfig(nil, "", conf); err != nil {
		t.Fatalf("LoadConfig(nil, \"\") failed: %v", err)
	}
	if len(conf.Client) != 1 {
		t.Fatalf("expected 1 default client, got %d", len(conf.Client))
	}
	c, ok := conf.Client["default"]
	if !ok || c == nil {
		t.Fatalf("expected client key %q, got %+v", "default", conf.Client)
	}
	if c.Name != "default" {
		t.Errorf("expected client name %q, got %q", "default", c.Name)
	}
	if len(c.Groups) != 1 || c.Groups[0] != "global/guest" {
		t.Errorf("expected groups [global/guest], got %v", c.Groups)
	}
	if time.Duration(c.JWTMaxAge) != 10*time.Minute {
		t.Errorf("expected jwtmaxage 10m, got %v", time.Duration(c.JWTMaxAge))
	}
	expectedRoles := map[string]float64{
		"composer":   2.5,
		"camera":     2.0,
		"editor":     1.5,
		"creator":    2.0,
		"translator": 1.1,
	}
	for role, want := range expectedRoles {
		if got := c.FieldWeights["[persons].role"][role]; got != want {
			t.Errorf("expected default role weight %q=%v, got %v", role, want, got)
		}
	}
	if c.AndBoostWeights["title"] != 10.0 || c.AndBoostWeights["persons.name"] != 5.0 {
		t.Errorf("unexpected default andboostweights: %v", c.AndBoostWeights)
	}
	if len(c.RecencyBoost) != 2 || c.RecencyBoost[0].ScaleDays != 30 || c.RecencyBoost[0].Weight != 0.15 || c.RecencyBoost[1].ScaleDays != 335 || c.RecencyBoost[1].Weight != 0.10 {
		t.Errorf("unexpected default recencyboost: %+v", c.RecencyBoost)
	}
}

func TestLoadConfig_OverrideWithoutClientsKeepsDefault(t *testing.T) {
	fsys := fstest.MapFS{
		"override.toml": &fstest.MapFile{
			Data: []byte(`
loglevel = "INFO"
localaddr = "127.0.0.1:9000"
`),
		},
	}
	conf := &RevCatConfig{}
	if err := LoadConfig(fsys, "override.toml", conf); err != nil {
		t.Fatalf("LoadConfig with override failed: %v", err)
	}
	if conf.LogLevel != "INFO" {
		t.Errorf("expected loglevel INFO, got %q", conf.LogLevel)
	}
	if len(conf.Client) != 1 {
		t.Fatalf("expected default client to be kept when override defines no clients, got %+v", conf.Client)
	}
	if c, ok := conf.Client["default"]; !ok || c == nil || c.Name != "default" {
		t.Fatalf("expected default client to be kept when override defines no clients, got %+v", conf.Client)
	}
}

func TestLoadConfig_OverrideWithRevCatReplacesDefaultClient(t *testing.T) {
	conf := &RevCatConfig{}
	if err := LoadConfig(os.DirFS("."), "revcat.toml", conf); err != nil {
		t.Fatalf("LoadConfig(revcat.toml) failed: %v", err)
	}
	if len(conf.Client) != 2 {
		t.Fatalf("expected 2 clients from revcat.toml, got %d: %+v", len(conf.Client), conf.Client)
	}
	perf, ok := conf.Client["performance"]
	if !ok || perf == nil {
		t.Fatalf("expected client 'performance' in %+v", conf.Client)
	}
	if perf.Name != "performance" {
		t.Errorf("expected performance client Name 'performance', got %q", perf.Name)
	}
	if !perf.AddedBoost {
		t.Errorf("expected performance client AddedBoost=true")
	}
	ink, ok := conf.Client["ink"]
	if !ok || ink == nil {
		t.Fatalf("expected client 'ink' in %+v", conf.Client)
	}
	if ink.Name != "ink" {
		t.Errorf("expected ink client Name 'ink', got %q", ink.Name)
	}
}

func TestLoadConfig_ClientInheritsMissingFieldsFromDefault(t *testing.T) {
	fsys := fstest.MapFS{
		"partial.toml": &fstest.MapFile{
			Data: []byte(`
[client.minimal]
apikey = "custom-key"
`),
		},
	}
	conf := &RevCatConfig{}
	if err := LoadConfig(fsys, "partial.toml", conf); err != nil {
		t.Fatalf("LoadConfig(partial.toml) failed: %v", err)
	}
	if len(conf.Client) != 1 {
		t.Fatalf("expected 1 client, got %d", len(conf.Client))
	}
	c, ok := conf.Client["minimal"]
	if !ok || c == nil {
		t.Fatalf("expected client 'minimal', got %+v", conf.Client)
	}
	if c.Name != "minimal" {
		t.Errorf("expected name %q, got %q", "minimal", c.Name)
	}
	if c.Apikey != "custom-key" {
		t.Errorf("expected apikey %q, got %q", "custom-key", c.Apikey)
	}
	if len(c.Groups) != 1 || c.Groups[0] != "global/guest" {
		t.Errorf("expected inherited groups [global/guest], got %v", c.Groups)
	}
	if time.Duration(c.JWTMaxAge) != 10*time.Minute {
		t.Errorf("expected inherited jwtmaxage 10m, got %v", time.Duration(c.JWTMaxAge))
	}
	if c.SearchWeights["title"] != 3.0 {
		t.Errorf("expected inherited searchweights[title]=3.0, got %v", c.SearchWeights["title"])
	}
	if c.FieldWeights["type"]["performance"] != 5.0 {
		t.Errorf("expected inherited fieldweights[type][performance]=5.0, got %v", c.FieldWeights["type"]["performance"])
	}
	if c.FieldWeights["[persons].role"]["artist"] != 4.0 {
		t.Errorf("expected inherited fieldweights[[persons].role][artist]=4.0, got %v", c.FieldWeights["[persons].role"]["artist"])
	}
	if c.AndBoostWeights["title"] != 10.0 || c.AndBoostWeights["persons.name"] != 5.0 {
		t.Errorf("expected inherited andboostweights, got %v", c.AndBoostWeights)
	}
	if len(c.RecencyBoost) != 2 {
		t.Errorf("expected 2 inherited recencyboost tiers, got %+v", c.RecencyBoost)
	}
}

func TestLoadConfig_ClientMergesWeightsAndRespectsExplicitEmptyValues(t *testing.T) {
	fsys := fstest.MapFS{
		"merge.toml": &fstest.MapFile{
			Data: []byte(`
[client.custom]
apikey = ""
groups = []
[client.custom.searchweights]
"title" = 0.0
"custom" = 7.5
[client.custom.fieldweights."[persons].role"]
"author" = 9.0
[client.custom.andboostweights]
"title" = 0.0
[[client.custom.recencyboost]]
scaledays = 14
offsetdays = 0
decay = 0.5
weight = 0.25
`),
		},
	}
	conf := &RevCatConfig{}
	if err := LoadConfig(fsys, "merge.toml", conf); err != nil {
		t.Fatalf("LoadConfig(merge.toml) failed: %v", err)
	}
	c, ok := conf.Client["custom"]
	if !ok || c == nil {
		t.Fatalf("expected client 'custom', got %+v", conf.Client)
	}
	if c.Apikey != "" {
		t.Errorf("expected explicit empty apikey, got %q", c.Apikey)
	}
	if c.Groups == nil || len(c.Groups) != 0 {
		t.Errorf("expected explicit empty groups, got %#v", c.Groups)
	}
	if w, ok := c.SearchWeights["title"]; !ok || w != 0.0 {
		t.Errorf("expected explicit searchweights[title]=0.0, got %v (ok=%v)", w, ok)
	}
	if c.SearchWeights["persons.name"] != 5.0 {
		t.Errorf("expected inherited searchweights[persons.name]=5.0, got %v", c.SearchWeights["persons.name"])
	}
	if c.SearchWeights["custom"] != 7.5 {
		t.Errorf("expected custom searchweights[custom]=7.5, got %v", c.SearchWeights["custom"])
	}
	if c.FieldWeights["[persons].role"]["author"] != 9.0 {
		t.Errorf("expected overridden author=9.0, got %v", c.FieldWeights["[persons].role"]["author"])
	}
	if c.FieldWeights["[persons].role"]["artist"] != 4.0 {
		t.Errorf("expected inherited artist=4.0, got %v", c.FieldWeights["[persons].role"]["artist"])
	}
	if c.FieldWeights["type"]["performance"] != 5.0 {
		t.Errorf("expected inherited fieldweights[type][performance]=5.0, got %v", c.FieldWeights["type"]["performance"])
	}
	if w, ok := c.AndBoostWeights["title"]; !ok || w != 0.0 {
		t.Errorf("expected explicit andboostweights[title]=0.0, got %v (ok=%v)", w, ok)
	}
	if c.AndBoostWeights["persons.name"] != 5.0 {
		t.Errorf("expected inherited andboostweights[persons.name]=5.0, got %v", c.AndBoostWeights["persons.name"])
	}
	if len(c.RecencyBoost) != 1 || c.RecencyBoost[0].ScaleDays != 14 || c.RecencyBoost[0].Weight != 0.25 {
		t.Errorf("expected overridden recencyboost, got %+v", c.RecencyBoost)
	}
}
