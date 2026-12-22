package catalog

import "testing"

// One build per store, two in the process, and a finished build frees its place exactly once.
func TestFeedBuildsAreBounded(t *testing.T) {
	g := feedGate{building: map[string]bool{}}
	a, b := g.admit("a"), g.admit("b")
	if a == nil || b == nil || g.admit("a") != nil || g.admit("c") != nil {
		t.Fatal("the limits do not hold")
	}
	a()
	c := g.admit("c")
	a() // a second release must not free c's place
	if c == nil || g.admit("d") != nil {
		t.Fatal("a release freed the wrong number of places")
	}
}
