package app

import "embed"

//go:embed static/*
var configFS embed.FS
