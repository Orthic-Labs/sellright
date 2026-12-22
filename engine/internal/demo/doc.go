// Package demo is the interactive hosted demo (deploy/demo/interactive-server.mjs): a public front door that gives each
// browser a disposable store of its own and passes a narrow set of requests to the engine's handler, in process. The
// wrapper is the security boundary, because the demo's admin password is public: what it does not list is refused.
package demo
