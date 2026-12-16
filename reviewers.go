package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
)

const reviewerFile = "reviewers.json"
const reviewerTTL = 24 * time.Hour

type ReviewerCandidate struct {
	Login        string   `json:"login"`
	Name         string   `json:"name"`
	Email        string   `json:"email"`
	TeamsCovered []string `json:"teamsCovered"`
}

type IdealReviewer struct {
	ReviewerCandidate
	CoverageCount    int `json:"coverageCount"`
	TotalTeamsNeeded int `json:"totalTeamsNeeded"`
}

type ReviewerSuggestions struct {
	IdealReviewer  *IdealReviewer      `json:"idealReviewer"`
	RecommendedSet []ReviewerCandidate `json:"recommendedSet"`
	Candidates     []ReviewerCandidate `json:"candidates"`
}

type reviewerProfile struct {
	Login string `json:"login"`
	Name  string `json:"name"`
	Email string `json:"email"`
}

type cachedValue[T any] struct {
	At    time.Time `json:"at"`
	Value T         `json:"value"`
}

type reviewerCache struct {
	Teams    map[string]cachedValue[[]string]        `json:"teams"`
	Profiles map[string]cachedValue[reviewerProfile] `json:"profiles"`
}

func freshValue[T any](at time.Time, entry cachedValue[T]) bool {
	age := at.Sub(entry.At)
	return age >= 0 && age < reviewerTTL
}

func rankReviewers(pr PR, members map[string][]string, profiles map[string]cachedValue[reviewerProfile]) ReviewerSuggestions {
	exclude := map[string]bool{strings.ToLower(pr.Author): true}
	for _, login := range pr.ApprovedReviewers {
		exclude[strings.ToLower(login)] = true
	}
	byLogin := map[string]ReviewerCandidate{}
	teams := slices.Clone(pr.RequestedTeams)
	slices.Sort(teams)
	teams = slices.Compact(teams)
	for _, team := range teams {
		for _, login := range members[team] {
			key := strings.ToLower(login)
			if exclude[key] || key == "" {
				continue
			}
			c := byLogin[key]
			if c.Login == "" {
				profile := profiles[key].Value
				c = ReviewerCandidate{Login: login, Name: profile.Name, Email: profile.Email}
				if profile.Login != "" {
					c.Login = profile.Login
				}
			}
			if !slices.Contains(c.TeamsCovered, team) {
				c.TeamsCovered = append(c.TeamsCovered, team)
			}
			byLogin[key] = c
		}
	}
	out := ReviewerSuggestions{Candidates: []ReviewerCandidate{}, RecommendedSet: []ReviewerCandidate{}}
	for _, c := range byLogin {
		out.Candidates = append(out.Candidates, c)
	}
	slices.SortFunc(out.Candidates, func(a, b ReviewerCandidate) int {
		return cmp.Or(cmp.Compare(len(b.TeamsCovered), len(a.TeamsCovered)), cmp.Compare(strings.ToLower(a.Login), strings.ToLower(b.Login)))
	})
	if len(out.Candidates) == 0 {
		return out
	}
	top := out.Candidates[0]
	out.IdealReviewer = &IdealReviewer{top, len(top.TeamsCovered), len(teams)}
	covered := map[string]bool{}
	for len(covered) < len(teams) {
		best, gain := ReviewerCandidate{}, 0
		for _, c := range out.Candidates {
			n := 0
			for _, team := range c.TeamsCovered {
				if !covered[team] {
					n++
				}
			}
			if n > gain {
				best, gain = c, n
			}
		}
		if gain == 0 {
			break
		}
		out.RecommendedSet = append(out.RecommendedSet, best)
		for _, team := range best.TeamsCovered {
			covered[team] = true
		}
	}
	return out
}

func fetchTeamMembers(ctx context.Context, run Runner, team string) ([]string, error) {
	org, slug, ok := strings.Cut(team, "/")
	if !ok || org == "" || slug == "" {
		return nil, fmt.Errorf("invalid GitHub team %q", team)
	}
	path := "/orgs/" + url.PathEscape(org) + "/teams/" + url.PathEscape(slug) + "/members?per_page=100"
	out, err := run(ctx, nil, "api", path, "--paginate", "--slurp")
	if err != nil {
		return nil, fmt.Errorf("team %s: %w", team, err)
	}
	var pages [][]struct {
		Login string `json:"login"`
	}
	if err := json.Unmarshal(out, &pages); err != nil {
		return nil, fmt.Errorf("team %s members: %w", team, err)
	}
	members := []string{}
	for _, page := range pages {
		for _, user := range page {
			if user.Login != "" {
				members = append(members, user.Login)
			}
		}
	}
	return members, nil
}

func fetchProfiles(ctx context.Context, run Runner, logins []string) (map[string]reviewerProfile, error) {
	var query strings.Builder
	query.WriteString("query {\n")
	for i, login := range logins {
		fmt.Fprintf(&query, "  member%d: user(login: %q) { login name email }\n", i, login)
	}
	query.WriteString("}")
	body, err := json.Marshal(map[string]string{"query": query.String()})
	if err != nil {
		return nil, err
	}
	out, err := run(ctx, body, "api", "graphql", "--input", "-")
	if err != nil {
		return nil, err
	}
	var reply struct {
		Data map[string]*reviewerProfile `json:"data"`
	}
	if err := json.Unmarshal(out, &reply); err != nil {
		return nil, err
	}
	profiles := make(map[string]reviewerProfile, len(logins))
	for i, login := range logins {
		profile, ok := reply.Data[fmt.Sprintf("member%d", i)]
		if !ok {
			return nil, fmt.Errorf("GitHub did not return a profile result for %s", login)
		}
		if profile == nil {
			profile = &reviewerProfile{Login: login}
		}
		profiles[login] = *profile
	}
	return profiles, nil
}

// reviewerSuggestions refreshes cache entries once across the requested PRs.
// A failed refresh leaves the underlying PR available and exposes the error.
func (t *Tool) reviewerSuggestions(ctx context.Context, prs []PR, persist bool) ([]ReviewerSuggestions, []error, error) {
	results := make([]ReviewerSuggestions, len(prs))
	perPR := make([]error, len(prs))
	err := t.store.locked(func() error {
		cache := reviewerCache{Teams: map[string]cachedValue[[]string]{}, Profiles: map[string]cachedValue[reviewerProfile]{}}
		if _, err := t.store.read(reviewerFile, &cache); err != nil {
			return err
		}
		at := t.now().UTC()
		changed := false
		members := map[string][]string{}
		teamErr := map[string]error{}
		logins := map[string]bool{}
		for _, pr := range prs {
			for _, team := range pr.RequestedTeams {
				if _, ok := members[team]; ok || teamErr[team] != nil {
					continue
				}
				entry := cache.Teams[team]
				if !freshValue(at, entry) {
					users, err := fetchTeamMembers(ctx, t.gh, team)
					if err != nil {
						teamErr[team] = err
						continue
					}
					entry = cachedValue[[]string]{At: at, Value: users}
					cache.Teams[team], changed = entry, true
				}
				members[team] = entry.Value
				for _, login := range entry.Value {
					key := strings.ToLower(login)
					if !freshValue(at, cache.Profiles[key]) {
						logins[key] = true
					}
				}
			}
		}
		pending := make([]string, 0, len(logins))
		for login := range logins {
			pending = append(pending, login)
		}
		slices.Sort(pending)
		profileErrors := map[string]error{}
		for batch := range slices.Chunk(pending, 50) {
			profiles, err := fetchProfiles(ctx, t.gh, batch)
			if err != nil {
				for _, login := range batch {
					profileErrors[login] = fmt.Errorf("reviewer profiles: %w", err)
				}
				continue
			}
			for login, profile := range profiles {
				cache.Profiles[login] = cachedValue[reviewerProfile]{At: at, Value: profile}
			}
			changed = true
		}
		for i, pr := range prs {
			results[i] = rankReviewers(pr, members, cache.Profiles)
			var errs []error
			for _, team := range pr.RequestedTeams {
				errs = append(errs, teamErr[team])
			}
			for _, c := range results[i].Candidates {
				errs = append(errs, profileErrors[strings.ToLower(c.Login)])
			}
			perPR[i] = errors.Join(errs...)
		}
		if changed && persist {
			return t.store.write(reviewerFile, cache)
		}
		return nil
	})
	return results, perPR, err
}

func (t *Tool) enrichMine(ctx context.Context, c Collections, viewer string, persist bool) {
	var prs []PR
	var indices []int
	for i, it := range c[Mine] {
		if strings.EqualFold(it.Author, viewer) && it.Status == "OPEN" && !it.Draft && it.ReviewDecision != "APPROVED" && len(it.RequestedTeams) > 0 {
			prs = append(prs, it.PR)
			indices = append(indices, i)
		}
	}
	if len(prs) == 0 {
		return
	}
	results, failures, err := t.reviewerSuggestions(ctx, prs, persist)
	for i, idx := range indices {
		it := &c[Mine][idx]
		it.IdealReviewer, it.RecommendedReviewers = results[i].IdealReviewer, results[i].RecommendedSet
		it.ReviewerCandidates = results[i].Candidates
		if failure := errors.Join(err, failures[i]); failure != nil {
			it.ReviewerError = failure.Error()
		}
	}
}
