// Package contractdata embeds the schemas from the pinned public contract.
package contractdata

import "embed"

//go:embed contract/schema/*.schema.json
var Schemas embed.FS
