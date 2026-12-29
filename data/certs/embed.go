// Package certs embeds fallback TLS certificates for local HTTPS development.
package certs

import "embed"

// CertFS embeds the bundled CA and localhost TLS certificate/key pair.
//
//go:embed ca.cert.pem
//go:embed localhost.cert.pem
//go:embed localhost.key.pem
var CertFS embed.FS
