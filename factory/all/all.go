// Package all links every built-in provider into the binary.
package all

import (
	_ "github.com/itumor/proofmill/factory/afterwards"
	_ "github.com/itumor/proofmill/factory/checks"
	_ "github.com/itumor/proofmill/factory/decision"
	_ "github.com/itumor/proofmill/factory/feedback"
	_ "github.com/itumor/proofmill/factory/forge"
	_ "github.com/itumor/proofmill/factory/gates"
	_ "github.com/itumor/proofmill/factory/intake"
	_ "github.com/itumor/proofmill/factory/memory"
	_ "github.com/itumor/proofmill/factory/model"
	_ "github.com/itumor/proofmill/factory/objective"
	_ "github.com/itumor/proofmill/factory/order"
	_ "github.com/itumor/proofmill/factory/plan"
	_ "github.com/itumor/proofmill/factory/provider"
	_ "github.com/itumor/proofmill/factory/sandbox"
	_ "github.com/itumor/proofmill/factory/scan"
	_ "github.com/itumor/proofmill/factory/scheduler"
	_ "github.com/itumor/proofmill/factory/upgrades"
)
