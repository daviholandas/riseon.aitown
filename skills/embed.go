// Package skills embeds operational agent skills for AI Town Hub & Spoke operations.
package skills

import "embed"

//go:embed aitown-*/*.md
var FS embed.FS

//go:embed housekeeper/*/*.md
var HousekeeperSkillsFS embed.FS
