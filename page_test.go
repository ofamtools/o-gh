package main

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func TestPageKeys(t *testing.T) {
	tool, _, inbox, _ := testTool(t)
	env := newEnv(tool)
	sh := newShell(env)
	d := newDriver(sh, 140, 34)

	if n := len(appOf(sh.State).Data[Mine]); n != 2 {
		t.Fatalf("mine rows %d, want 2", n)
	}

	// w on the first Mine row watches it; Watched reloads.
	d.key('w')
	st, _ := tool.store.State()
	if _, ok := st.Watched[urlTimer]; !ok {
		t.Fatalf("w did not watch: %+v", st)
	}
	if n := len(appOf(sh.State).Data[Watched]); n != 1 {
		t.Fatalf("watched rows %d after w", n)
	}

	// d d ignores it: leaves Mine and Watched for Ignored.
	d.key('d')
	d.key('d')
	st, _ = tool.store.State()
	if _, ok := st.Ignored[urlTimer]; !ok {
		t.Fatalf("d d did not ignore: %+v", st)
	}
	a := appOf(sh.State)
	if len(a.Data[Ignored]) != 1 || len(a.Data[Mine]) != 1 || len(a.Data[Watched]) != 0 {
		t.Fatalf("lists after d d: mine %d watched %d ignored %d", len(a.Data[Mine]), len(a.Data[Watched]), len(a.Data[Ignored]))
	}

	// g i sends the focused row (now the menu PR) to the inbox.
	d.key('g')
	d.key('i')
	if len(inbox.got) != 1 || inbox.got[0].URL != urlMenu {
		t.Fatalf("g i: %+v", inbox.got)
	}

	// Filter with / and Readline backspace + esc clear.
	d.key('/')
	for _, r := range "menx" {
		d.key(r)
	}
	if q := appOf(sh.State).Grid.Query; q != "menx" {
		t.Fatalf("filter query = %q, want menx", q)
	}
	d.send(tea.KeyPressMsg{Code: tea.KeyBackspace})
	if q := appOf(sh.State).Grid.Query; q != "men" {
		t.Fatalf("after backspace filter query = %q, want men", q)
	}
	d.send(tea.KeyPressMsg{Code: tea.KeyEnter})
	if appOf(sh.State).Typing {
		t.Fatal("expected Typing=false after enter")
	}
	d.send(tea.KeyPressMsg{Code: tea.KeyEscape})
	if q := appOf(sh.State).Grid.Query; q != "" {
		t.Fatalf("after esc filter query = %q, want empty", q)
	}

	// Sort (o / O) and group (g b).
	d.key('o')
	if appOf(sh.State).SortIdx != 0 {
		t.Fatalf("SortIdx = %d, want 0", appOf(sh.State).SortIdx)
	}
	d.key('g')
	d.key('b')
	if appOf(sh.State).Grid.GroupField != "repo" {
		t.Fatalf("GroupField = %q, want repo", appOf(sh.State).Grid.GroupField)
	}

	// Tab switches collection, ? opens help, esc closes help.
	d.send(tea.KeyPressMsg{Code: tea.KeyTab})
	if appOf(sh.State).Tab != Reviews {
		t.Fatalf("Tab = %q, want %q", appOf(sh.State).Tab, Reviews)
	}
	d.key('?')
	if !strings.Contains(d.frame(), "Help") {
		t.Fatalf("help overlay missing:\n%s", d.frame())
	}
	d.send(tea.KeyPressMsg{Code: tea.KeyEscape})
	if topModalID(sh.State) != "" {
		t.Fatalf("expected help modal closed, got %q", topModalID(sh.State))
	}
}
