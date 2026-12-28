// Package all links every built-in provider into the binary.
package all

import (
	_ "github.com/sortie-ai/sortie/factory/afterwards"
	_ "github.com/sortie-ai/sortie/factory/checks"
	_ "github.com/sortie-ai/sortie/factory/forge"
	_ "github.com/sortie-ai/sortie/factory/gates"
	_ "github.com/sortie-ai/sortie/factory/intake"
	_ "github.com/sortie-ai/sortie/factory/memory"
	_ "github.com/sortie-ai/sortie/factory/model"
	_ "github.com/sortie-ai/sortie/factory/plan"
	_ "github.com/sortie-ai/sortie/factory/provider"
	_ "github.com/sortie-ai/sortie/factory/sandbox"
	_ "github.com/sortie-ai/sortie/factory/scheduler"
)
