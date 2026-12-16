package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestReviewersRankingAndCache(t *testing.T) {
	tool, _, _, _ := testTool(t)
	clock := fixtureNow
	tool.now = func() time.Time { return clock }
	teams := map[string]string{
		"alpha": `[[{"login":"author"},{"login":"approved"},{"login":"alex"}],[{"login":"bea"}]]`,
		"beta":  `[[{"login":"author"},{"login":"approved"},{"login":"alex"},{"login":"bea"}]]`,
		"gamma": `[[{"login":"author"},{"login":"approved"},{"login":"alex"},{"login":"cam"}]]`,
	}
	lookups, profiles := 0, 0
	loginRE := regexp.MustCompile(`(member\d+): user\(login: "([^"]+)"\)`)
	tool.gh = func(_ context.Context, stdin []byte, args ...string) ([]byte, error) {
		if args[1] == "graphql" {
			profiles++
			var body struct{ Query string }
			if err := json.Unmarshal(stdin, &body); err != nil {
				return nil, err
			}
			data := map[string]reviewerProfile{}
			for _, m := range loginRE.FindAllStringSubmatch(body.Query, -1) {
				data[m[1]] = reviewerProfile{Login: m[2], Name: m[2] + " Name", Email: m[2] + "@example.test"}
			}
			if profiles == 1 && len(data) != 5 {
				t.Fatalf("unique lookups: %v", data)
			}
			return json.Marshal(map[string]any{"data": data})
		}
		lookups++
		if len(args) != 4 || args[2] != "--paginate" || args[3] != "--slurp" {
			return nil, fmt.Errorf("unexpected membership request: %q", args)
		}
		for team, body := range teams {
			if args[1] == "/orgs/group/teams/"+team+"/members?per_page=100" {
				return []byte(body), nil
			}
		}
		return nil, fmt.Errorf("unexpected endpoint: %s", args[1])
	}
	pr := PR{Author: "AUTHOR", ApprovedReviewers: []string{"APPROVED"}, RequestedTeams: []string{"group/gamma", "group/beta", "group/alpha"}}
	get := func(pr PR) ReviewerSuggestions {
		t.Helper()
		results, perPR, err := tool.reviewerSuggestions(context.Background(), []PR{pr}, true)
		if err != nil || perPR[0] != nil {
			t.Fatalf("lookup: %v %v", err, perPR)
		}
		return results[0]
	}
	first := get(pr)
	if got := first.IdealReviewer; got.Login != "alex" || got.CoverageCount != 3 || got.TotalTeamsNeeded != 3 || got.Name != "alex Name" || got.Email != "alex@example.test" {
		t.Fatalf("ideal: %+v", got)
	}
	if got := reviewerLogins(first.Candidates); !slices.Equal(got, []string{"alex", "bea", "cam"}) {
		t.Fatalf("rank: %v", got)
	}
	if len(first.RecommendedSet) != 1 || first.RecommendedSet[0].Login != "alex" {
		t.Fatalf("one reviewer: %+v", first.RecommendedSet)
	}
	// The next PR has already received Alex's approval, using the same cached teams.
	pr.ApprovedReviewers = append(pr.ApprovedReviewers, "alex")
	clock = fixtureNow.Add(24*time.Hour - time.Nanosecond)
	next := get(pr)
	if got := reviewerLogins(next.RecommendedSet); !slices.Equal(got, []string{"bea", "cam"}) {
		t.Fatalf("greedy cover: %v", got)
	}
	if lookups != 3 || profiles != 1 {
		t.Fatalf("fresh cache: %d membership lookups, %d profile requests", lookups, profiles)
	}
	clock = fixtureNow.Add(24 * time.Hour)
	get(pr)
	if lookups != 6 || profiles != 2 {
		t.Fatalf("expired cache: %d membership lookups, %d profile requests", lookups, profiles)
	}
}

func reviewerLogins(candidates []ReviewerCandidate) []string {
	out := make([]string, 0, len(candidates))
	for _, c := range candidates {
		out = append(out, c.Login)
	}
	return out
}

func TestPromptCollectionsAndIdentity(t *testing.T) {
	tool, gh, _, _ := testTool(t)
	gh.nodes[urlGrade]["reviewRequests"] = requestNodes(map[string]any{"login": "custom"}, map[string]any{"slug": "team"})
	gh.nodes[urlBump]["reviewRequests"] = requestNodes(map[string]any{"slug": "custom"})
	setting(t, tool, setUsername, " custom ")
	gh.direct = []string{urlGrade}
	out, err := sh(t, tool, "reviews", "--direct", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if got := itemsOf(t, out); len(got) != 1 || got[0].URL != urlGrade || !got[0].DirectReviewRequested {
		t.Fatalf("direct reviews: %s", out)
	}
	if gh.identityCalls != 0 || !strings.Contains(strings.Join(gh.bodies, "\n"), "user-review-requested:custom") {
		t.Fatalf("configured login: %d lookups, %v", gh.identityCalls, gh.bodies)
	}
	out, err = sh(t, tool, "reviews", "--json")
	if err != nil {
		t.Fatal(err)
	}
	got := itemsOf(t, out)
	if len(got) != 2 || !slices.ContainsFunc(got, func(it Item) bool { return it.URL == urlBump && !it.DirectReviewRequested }) {
		t.Fatalf("all reviews: %s", out)
	}
	setting(t, tool, setUsername, "")
	out, err = sh(t, tool, "mine", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if len(itemsOf(t, out)) != 2 || gh.identityCalls != 1 || !strings.Contains(strings.Join(gh.bodies, "\n"), "author:miso") {
		t.Fatalf("fallback login: %d lookups, %s", gh.identityCalls, out)
	}
}

func requestNodes(reviewers ...map[string]any) map[string]any {
	nodes := []map[string]any{}
	for _, reviewer := range reviewers {
		nodes = append(nodes, map[string]any{"requestedReviewer": reviewer})
	}
	return map[string]any{"nodes": nodes}
}

func TestReviewerAdviceOnMineAndStandalone(t *testing.T) {
	tool, gh, _, _ := testTool(t)
	gh.nodes[urlTimer]["reviewRequests"] = requestNodes(map[string]any{"slug": "tools", "organization": map[string]string{"login": "engineering"}})
	gh.nodes[urlTimer]["latestOpinionatedReviews"] = map[string]any{"nodes": []any{
		map[string]any{"state": "APPROVED", "author": map[string]string{"login": "approved"}},
	}}
	tool.gh = func(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
		switch {
		case strings.Contains(args[1], "/engineering/teams/tools/"):
			return []byte(`[[{"login":"miso"},{"login":"approved"},{"login":"nori"}]]`), nil
		case strings.Contains(string(stdin), "member0: user"):
			return []byte(`{"data":{"member0":{"login":"approved"},"member1":{"login":"miso"},"member2":{"login":"nori","name":"Nori","email":"nori@example.test"}}}`), nil
		default:
			return gh.run(ctx, stdin, args...)
		}
	}
	out, err := sh(t, tool, "reviewers", "tea-shop/kitchen#12", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var advice ReviewerSuggestions
	if err := json.Unmarshal([]byte(out), &advice); err != nil || !reflect.DeepEqual(reviewerLogins(advice.Candidates), []string{"nori"}) {
		t.Fatalf("advice: %v %s", err, out)
	}
	out, err = sh(t, tool, "mine", "--json")
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range itemsOf(t, out) {
		if it.URL == urlTimer && it.IdealReviewer != nil && it.IdealReviewer.Login == "nori" && len(it.RecommendedReviewers) == 1 && slices.Equal(reviewerLogins(it.ReviewerCandidates), []string{"nori"}) {
			return
		}
	}
	t.Fatalf("mine has no reviewer advice: %s", out)
}

func TestDryRunLeavesPollAndReviewerCachesUntouched(t *testing.T) {
	tool, _, _, _ := testTool(t)
	if _, err := tool.runSignals(context.Background(), tool.config(), true); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{pollFile, reviewerFile, signalsFile} {
		if _, err := os.Stat(tool.store.path(file)); !os.IsNotExist(err) {
			t.Fatalf("%s: %v", file, err)
		}
	}
}
