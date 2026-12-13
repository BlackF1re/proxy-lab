package assets

import (
	_ "embed"
)

var EmbeddedSubStore []byte

//go:embed ACL4SSR_Online_Full.yaml.zst
var EmbeddedOverrideYaml []byte
