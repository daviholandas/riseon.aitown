package schemas

import "embed"

//go:embed architect-lead.schema.json engineer.schema.json reviewer.schema.json prepare-diagnosis.schema.json
var FS embed.FS
