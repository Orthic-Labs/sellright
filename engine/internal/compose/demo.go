package compose

import "github.com/Orthic-Labs/sellright/engine/internal/settlement"

// Settlement is the engine's one settlement, for the hosted demo's synthetic payments (package demo). A second one
// would not share this one's lock plan.
func (a *App) Settlement() *settlement.Service { return a.build.settle }
