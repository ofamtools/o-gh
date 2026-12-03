package main

import "testing"

// TestHelpWindowMoves opens ? through the real keymap and checks that j and
// G scroll it (its offset and drawn frame change).
func TestHelpWindowMoves(t *testing.T) {
	tool, _, _, _ := testTool(t)
	sh := newShell(newEnv(tool))
	d := newDriver(sh, 140, 34)
	d.key('?')
	off := func() int { n, _ := modalData(sh.State, modalHelp).(int); return n }
	first := d.frame()
	if off() != 0 || len(sh.State.Modals) != 1 {
		t.Fatalf("? did not open help at the top:\n%s", first)
	}
	d.key('j')
	d.key('j')
	d.key('j')
	if off() != 3 || d.frame() == first {
		t.Fatalf("j did not scroll help: offset %d", off())
	}
	d.key('G')
	if off() < 4 {
		t.Fatalf("G did not scroll help to the end: offset %d", off())
	}
}
