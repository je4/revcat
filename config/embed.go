package config

import (
	"embed"
)

// ConfigFS embeds the default revcat.toml configuration used when no external
// configuration file is provided.
//
//go:embed base.toml
var ConfigFS embed.FS
