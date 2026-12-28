// Package proofmill holds the name of the program and the files built into it.
package proofmill

import "embed"

const Name = "proofmill"

//go:embed contracts/*.json
var Contracts embed.FS

//go:embed factory.schema.json
var ConfigSchema []byte
