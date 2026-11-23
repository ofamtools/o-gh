package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func viewOf(t *testing.T, url string) string {
	t.Helper()
	tool, _, _, _ := testTool(t)
	k, err := parseKey(url)
	if err != nil {
		t.Fatal(err)
	}
	out, err := tool.viewPR(context.Background(), cfg(t, tool), k)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func wantAll(t *testing.T, got string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(got, p) {
			t.Errorf("view lacks %q:\n%s", p, got)
		}
	}
}

func TestViewFull(t *testing.T) {
	got := viewOf(t, urlTimer)
	wantAll(t, got,
		"# Add the rice cooker timer\n",
		"- **PR:** #12\n", "- **Repo:** tea-shop/kitchen\n", "- **Author:** miso\n",
		"- **Status:** open\n", "- **Draft:** no\n", "- **Mergeable:** mergeable\n",
		"- **Review:** review required\n",
		"nori (commented)", "nori (requested)", "team:cooks (requested)",
		"- **Comments:** 2\n", "- **Branch:** timer -> main\n", "- **Labels:** feature\n",
		"- **URL:** "+urlTimer+"\n",
		"## Checks\n", "test", "deploy/preview",
		"## Description\n\nAdds a timer to the cooker.\n\n- starts at lid close\n- beeps when done\n")
	if strings.Contains(got, "No checks") {
		t.Errorf("checks listed as none:\n%s", got)
	}
}

func TestViewEmptyBodyNoChecks(t *testing.T) {
	got := viewOf(t, urlMenu)
	wantAll(t, got, "# WIP: tea menu\n", "- **Draft:** yes\n", "## Description\n\nNo description.\n")
	tool, _, _, _ := testTool(t)
	k, _ := parseKey(urlMenu)
	it, err := tool.item(context.Background(), cfg(t, tool), k)
	if err != nil {
		t.Fatal(err)
	}
	it.Checks, it.CI = nil, "none"
	got = viewText(it)
	wantAll(t, got, "- **CI:** - (no checks)\n", "## Checks\n\nNo checks.\n", "No description.")
}

func TestViewUnknownFields(t *testing.T) {
	got := viewText(Item{PR: PR{Key: "a/b#1", Number: 1, Body: "line\r\nline2\r\n"}})
	wantAll(t, got, "# a/b#1\n", "- **Author:** -\n", "- **Mergeable:** -\n", "- **Comments:** 0\n", "line\nline2\n")
}

func TestViewDeclared(t *testing.T) {
	found := false
	for _, sp := range commandSpecs() {
		if sp.ID == "pr.show" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("pr.show is not declared in commandSpecs")
	}
	b, err := json.Marshal(buildManifest())
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, string(b), `"gh.pr"`, `"pr.show"`)
}
