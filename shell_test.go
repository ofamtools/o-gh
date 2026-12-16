package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"ofam.dev/oden"
)

// sh runs one o-gh command line on a Tool sharing tool's fakes and data directory.
func sh(t *testing.T, tool *Tool, args ...string) (string, error) {
	t.Helper()
	out, errb := &bytes.Buffer{}, &bytes.Buffer{}
	sub := tool.cloneWithStdio(strings.NewReader(""), out, errb)
	err := run(sub, args)
	if err != nil {
		t.Logf("%v: %v\n%s", args, err, errb)
	}
	return out.String(), err
}

func itemsOf(t *testing.T, out string) []Item {
	t.Helper()
	var items []Item
	if err := json.Unmarshal([]byte(out), &items); err != nil {
		t.Fatalf("items json: %v\n%s", err, out)
	}
	return items
}

func keysOf(items []Item) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.Key)
	}
	return out
}

func TestExtensionProtocolAndBuiltins(t *testing.T) {
	tool, _, _, _ := testTool(t)

	// catalog
	out, err := sh(t, tool, "catalog")
	if err != nil {
		t.Fatal(err)
	}
	var mf oden.ExtManifest
	if err := json.Unmarshal([]byte(out), &mf); err != nil {
		t.Fatal(err)
	}
	if mf.Name != "o-gh" || len(mf.Schemas) != 2 || mf.Schemas[0].Kind != "gh.pr" {
		t.Fatalf("manifest = %+v", mf)
	}

	// query
	out, err = sh(t, tool, "query", "--kind", "gh.pr", "rice")
	if err != nil {
		t.Fatal(err)
	}
	var qr oden.ExtQueryResult
	if err := json.Unmarshal([]byte(out), &qr); err != nil {
		t.Fatal(err)
	}
	if qr.Total != 1 || len(qr.Items) != 1 || qr.Items[0].ID != "pr/tea-shop/kitchen#12" {
		t.Fatalf("query result = %+v", qr)
	}

	// capabilities --json
	out, err = sh(t, tool, "capabilities", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var caps oden.Capabilities
	if err := json.Unmarshal([]byte(out), &caps); err != nil {
		t.Fatal(err)
	}
	if caps.Name != "o-gh" || caps.Version != Version {
		t.Fatalf("capabilities = %+v", caps)
	}

	// binding check
	out, err = sh(t, tool, "binding", "check")
	if err != nil {
		t.Fatalf("binding check failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "0 errors") {
		t.Fatalf("binding check output = %q", out)
	}

	// inspect actions
	out, err = sh(t, tool, "inspect", "actions")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "pr.open") || !strings.Contains(out, "input.line.start") {
		t.Fatalf("inspect actions missing expected specs:\n%s", out)
	}

	// --version
	out, err = sh(t, tool, "--version")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "o-gh "+Version) {
		t.Fatalf("version = %q", out)
	}
}

func TestShellCollectionsAndMarks(t *testing.T) {
	tool, gh, inbox, _ := testTool(t)
	out, err := sh(t, tool, "pr", "mine", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if got := keysOf(itemsOf(t, out)); strings.Join(got, " ") != "tea-shop/kitchen#12 tea-shop/menu#3" {
		t.Fatalf("mine %v", got)
	}

	// Watch a PR by URL, ignore one by key, then collections follow.
	if _, err := sh(t, tool, "pr", "watch", "--target", urlTeapot); err != nil {
		t.Fatal(err)
	}
	if _, err := sh(t, tool, "pr", "ignore", "--target", "tea-shop/kitchen#41"); err != nil {
		t.Fatal(err)
	}
	out, err = sh(t, tool, "pr", "watched", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if got := keysOf(itemsOf(t, out)); strings.Join(got, " ") != "pottery/teapot#7" {
		t.Fatalf("watched %v", got)
	}
	out, err = sh(t, tool, "pr", "reviews", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if got := keysOf(itemsOf(t, out)); strings.Join(got, " ") != "tea-shop/kitchen#40" {
		t.Fatalf("reviews %v", got)
	}
	out, err = sh(t, tool, "pr", "ignored", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if got := keysOf(itemsOf(t, out)); strings.Join(got, " ") != "tea-shop/kitchen#41" {
		t.Fatalf("ignored %v", got)
	}

	// Ignoring a watched PR stops the watch.
	if _, err := sh(t, tool, "pr", "ignore", "--target", "pr/pottery/teapot#7"); err != nil {
		t.Fatal(err)
	}
	st, _ := tool.store.State()
	if _, w := st.Watched[urlTeapot]; w || len(st.Ignored) != 2 || st.Ignored[urlBump].Title != "Bump steeper from 1.2 to 1.3" {
		t.Fatalf("state %+v", st)
	}
	if _, err := sh(t, tool, "pr", "unignore", "--target", urlBump); err != nil {
		t.Fatal(err)
	}
	out, err = sh(t, tool, "pr", "list", "--collection", "reviews", "--format", "table")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "tea-shop/kitchen#41") || !strings.Contains(out, "Bump steeper") {
		t.Fatalf("table:\n%s", out)
	}

	// Send to inbox: the seam gets the PR and a reason.
	if _, err := sh(t, tool, "pr", "send-to-inbox", "--target", urlGrade); err != nil {
		t.Fatal(err)
	}
	if len(inbox.got) != 1 || inbox.got[0].URL != urlGrade || !strings.HasPrefix(inbox.got[0].Why, "sent from o-gh: tea-shop/kitchen#40") {
		t.Fatalf("inbox %+v", inbox.got)
	}

	// A bad target is refused.
	if _, err := sh(t, tool, "pr", "watch", "--target", "not-a-pr"); err == nil {
		t.Fatal("a bad target was watched")
	}

	// Every list above shared one poll per change of the watched set.
	if gh.calls > 12 {
		t.Fatalf("%d polls", gh.calls)
	}
}

func TestShellShowFetchesAnUnknownPR(t *testing.T) {
	tool, gh, _, _ := testTool(t)
	out, err := sh(t, tool, "pr", "show", "--target", urlTeapot)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Teapot spout redesign") || !strings.Contains(out, "**CI:**") {
		t.Fatalf("show %v\n%s", err, out)
	}
	if !strings.Contains(gh.bodies[len(gh.bodies)-1], `w0: repository(owner: \"pottery\", name: \"teapot\")`) {
		t.Fatalf("lookup query %s", gh.bodies[len(gh.bodies)-1])
	}
	if _, err := sh(t, tool, "pr", "show", "--target", urlGone); err == nil {
		t.Fatal("a missing PR showed")
	}
}

func TestSignalsAndOncallCommands(t *testing.T) {
	tool, _, inbox, _ := testTool(t)
	out, err := sh(t, tool, "signals", "--dry-run")
	if err != nil {
		t.Fatal(err)
	}
	var run SignalRun
	if err := json.Unmarshal([]byte(out), &run); err != nil || !run.DryRun || len(run.Signals) != 2 || len(inbox.got) != 0 {
		t.Fatalf("dry run %v %+v", err, run)
	}
	if _, err := sh(t, tool, "signals"); err != nil {
		t.Fatal(err)
	}
	if len(inbox.got) != 2 {
		t.Fatalf("inbox %+v", inbox.got)
	}

	// oncall status
	out, err = sh(t, tool, "oncall", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"mode"`) || !strings.Contains(out, `"active"`) {
		t.Fatalf("oncall json:\n%s", out)
	}
}

func TestPageSmoke(t *testing.T) {
	tool, _, _, _ := testTool(t)
	out, err := sh(t, tool, "--smoke")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "smoke ok") {
		t.Fatalf("smoke output:\n%s", out)
	}
	out, err = sh(t, tool, "view", "--smoke", "--width", "140", "--height", "34")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Mine 2", "My Reviews 2", "Watched 1", "Ignored 0", "tea-shop/kitchen#12", "✗ fail"} {
		if !strings.Contains(out, want) {
			t.Errorf("frame lacks %q:\n%s", want, out)
		}
	}
}
