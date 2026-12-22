package adminsystem

import "github.com/Orthic-Labs/sellright/engine/internal/adminreq"

// Plugin is one part of a private build as build-info and effective-config describe it. Intended and Deployment are its
// own sections; with both nil it is listed by name only. Neither may hold a secret.
type Plugin struct {
	Name                 string
	Intended, Deployment adminreq.Obj
}

// Composition is what a private build is made of. The zero value is the public engine.
type Composition struct {
	Plugins []Plugin
	// EngineTable is the journal of the engine's migrations when it is not the default "drizzle.__drizzle_migrations".
	EngineTable string
	// Tracks are the plugins' own journals: name and "schema.table".
	Tracks adminreq.Obj
}

// Names lists the plugins in their order.
func (c Composition) Names() []string {
	var out []string
	for _, p := range c.Plugins {
		out = append(out, p.Name)
	}
	return out
}

func (c Composition) names() []any {
	out := []any{}
	for _, p := range c.Plugins {
		out = append(out, p.Name)
	}
	return out
}

func (c Composition) engineTable() string {
	if c.EngineTable != "" {
		return c.EngineTable
	}
	return "drizzle.__drizzle_migrations"
}

func (c Composition) pluginTables() obj { return append(obj{}, c.Tracks...) }

func (c Composition) sections(of func(Plugin) obj) obj {
	out := obj{}
	for _, p := range c.Plugins {
		if p.Intended != nil || p.Deployment != nil {
			out = append(out, kv(p.Name, append(obj{}, of(p)...)))
		}
	}
	return out
}
