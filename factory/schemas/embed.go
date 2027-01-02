package schemas

import "embed"

//go:embed architect-lead.schema.json engineer.schema.json reviewer.schema.json prepare-diagnosis.schema.json lead-turn.schema.json housekeeper.schema.json github-read.tool.json
var FS embed.FS
