package publisher

import "embed"

//go:embed managed.py deploy.sh compose.yaml compose.tls.yaml
var Bundle embed.FS
