// Package wardwraith is the repository-root package. Its single job is to embed
// static assets that live at the repository root so the single static Ward &
// Wraith binary carries them with no external files (tech steering: "Single
// static binary is the goal").
//
// Right now that means the night-theme YAML definitions in the repo-root
// nights/ directory. A go:embed directive can only reach files in its own
// directory or a subdirectory — it cannot climb to a parent (`../`). Because
// the canonical home for the theme files is the repo-root nights/ folder
// (structure steering), the embed directive must live in a package rooted at
// the repository root, which is this one. The loader in internal/night reads
// and parses what NightsFS exposes.
//
// This package is intentionally dependency-free: it imports only the standard
// library and holds no logic beyond exposing the embedded files.
package wardwraith

import (
	"embed"
	"io/fs"
)

// nightFiles holds every night-theme YAML definition from the repo-root nights/
// directory, embedded at build time.
//
//go:embed nights/*.yaml
var nightFiles embed.FS

// NightsFS returns the embedded nights/ filesystem as an fs.FS whose paths are
// the YAML filenames (e.g. "01-the-open-window.yaml"), with the nights/ prefix
// stripped. The night loader walks it to read every theme in stable filename
// order.
//
// It panics only if the embedded sub-tree is missing, which cannot happen in a
// correctly built binary (the nights/ directory is embedded above); a failure
// here means the build itself is broken.
func NightsFS() fs.FS {
	sub, err := fs.Sub(nightFiles, "nights")
	if err != nil {
		panic("wardwraith: embedded nights/ sub-tree missing: " + err.Error())
	}
	return sub
}
