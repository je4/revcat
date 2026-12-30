package config

import _ "embed"

// ConfigFS embeds the default revcat.toml configuration used when no external
// configuration file is provided.
//
//go:embed base.toml
var BaseConfig string
