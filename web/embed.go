package web

import "embed"

// StaticFS embeds the static web assets for DJayJay SoundHub.
//
//go:embed static
var StaticFS embed.FS
