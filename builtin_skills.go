// Package artex carries repository-level assets compiled into the ARTEX binary.
//
// BuiltinSkills embeds the built-in skills/ tree so a self-updated binary can
// sync newer skill versions into the on-disk skill directory even when that
// directory is a persistent volume or bind mount. See internal/builtinskills.
package artex

import "embed"

// BuiltinSkills is the repository's built-in skill tree (prefix "skills/").
//
//go:embed all:skills
var BuiltinSkills embed.FS
