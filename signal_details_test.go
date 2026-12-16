package main

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestCanonicalStatusAndDirectReviewDeltas(t *testing.T) {
	tool, gh, inbox, _ := testTool(t)
	ctx := context.Background()
	gh.nodes[urlGrade]["reviewRequests"] = requestNodes(map[string]any{"slug": "team"})
	base, err := tool.runSignals(ctx, tool.config(), false)
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(base.Signals, func(s Signal) bool { return s.URL == urlGrade })
	if at < 0 || base.Signals[at].DirectReviewRequested {
		t.Fatalf("team request: %+v", base.Signals)
	}
	gh.direct = []string{urlGrade}
	gh.nodes[urlTimer]["reviewDecision"] = "CHANGES_REQUESTED"
	gh.setCI(urlTimer, "pass")
	gh.setState(urlMenu, "MERGED")
	inbox.fail[urlGrade] = true
	failed, err := tool.runSignals(ctx, tool.config(), false)
	if err == nil {
		t.Fatal("expected retry")
	}
	i := slices.IndexFunc(failed.Signals, func(s Signal) bool { return s.URL == urlGrade })
	if i < 0 || !failed.Signals[i].DirectReviewRequested || failed.Signals[i].EventKind != "pr.review_requested" || failed.Signals[i].ExternalID == base.Signals[at].ExternalID {
		t.Fatalf("new direct request: %+v", failed.Signals)
	}
	original := failed.Signals[i]
	delete(inbox.fail, urlGrade)
	run, err := tool.runSignals(ctx, tool.config(), false)
	if err != nil || len(run.Signals) != 1 || run.Signals[0].ExternalID != original.ExternalID || !run.Signals[0].OccurredAt.Equal(original.OccurredAt) {
		t.Fatalf("retry: %+v %v", run, err)
	}
	type want struct{ kind, previous, status, change string }
	expected := map[string]want{
		kindMerged: {"pr.status_changed", "OPEN", "MERGED", "OPEN → MERGED"},
		kindCI:     {"pr.ci_changed", "OPEN", "OPEN", "fail → pass"},
		kindStatus: {"pr.status_changed", "OPEN", "OPEN", "REVIEW_REQUIRED → CHANGES_REQUESTED"},
	}
	for _, s := range failed.Signals {
		w, ok := expected[s.Kind]
		if !ok {
			continue
		}
		if s.Source != "github" || s.Repo == "" || s.Author == "" || s.ExternalID == "" || s.EventKind != w.kind || s.PreviousStatus != w.previous || s.Status != w.status || !strings.Contains(s.ChangeSummary, w.change) {
			t.Errorf("%s: %+v", s.Kind, s)
		}
		delete(expected, s.Kind)
	}
	if len(expected) > 0 {
		t.Fatalf("missing signals %v in %+v", expected, failed.Signals)
	}

	gh.direct = nil
	gh.setCI(urlTimer, "fail")
	out, err := sh(t, tool, "signals")
	if err != nil {
		t.Fatal(err)
	}
	var envelope struct{ Signals []map[string]json.RawMessage }
	if err := json.Unmarshal([]byte(out), &envelope); err != nil || len(envelope.Signals) == 0 {
		t.Fatalf("machine output: %v %s", err, out)
	}
	for _, field := range []string{"source", "eventKind", "externalId", "title", "repo", "url", "author", "status", "previousStatus", "changeSummary", "directReviewRequested", "checks", "reviewDecision", "mergeable", "idealReviewer", "recommendedReviewers", "occurredAt"} {
		if _, ok := envelope.Signals[0][field]; !ok {
			t.Errorf("missing %s in %s", field, out)
		}
	}
}
