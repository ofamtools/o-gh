package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"ofam.dev/ochazuke/cli"
	"ofam.dev/ochazuke/core"
	"ofam.dev/oden"
)

// buildApp constructs the o-gh CLI on ofam.dev/ochazuke/cli (cli.NewApp).
func buildApp(t *Tool, args []string) *oden.App {
	app := cli.NewApp(cli.AppInfo{
		Name:         "o-gh",
		Version:      Version,
		Summary:      "GitHub PR collections and mtm inbox signals",
		Modes:        func() []core.Mode { return tuiModes },
		Bindings:     func() []core.Binding { return defaultBindings() },
		Specs:        func() []core.CommandSpec { return commandSpecs() },
		ExportConfig: t.exportConfig,
		RunSmoke: func(out io.Writer, dump bool) error {
			return runSmoke(out, dump, 120, 32)
		},
		RunTUI: func(ctx context.Context, tuiArgs []string) error {
			return runTUI(t, tuiArgs)
		},
		Manifest: buildManifest(),
		Capabilities: &oden.Capabilities{
			Name:         "o-gh",
			Version:      Version,
			Summary:      "GitHub PR collections and mtm inbox signals",
			Capabilities: []string{"query", "catalog", "tui", "signals"},
		},
		Query: t.extQuery,
	}, args, oden.WithStdio(t.Stdin, t.Stdout, t.Stderr))

	mine, _ := collectionByID(Mine)
	reviews, _ := collectionByID(Reviews)
	app.Add(
		prCommand(t),
		promptCollectionCommand(t, mine),
		promptCollectionCommand(t, reviews),
		reviewersCommand(t),
		collectionCommand(t),
		signalsCommand(t),
		oncallCommand(t),
		viewCommand(t),
	)

	app.HelpText = `Page:
  o-gh (or o-gh view) opens the PRs TUI; --smoke runs a headless fixture render check.
Signals:
  o-gh signals [--dry-run] sends new review requests (yours, and your on-call team's while on call),
  CI changes, reviews, comments, conflicts, merges and closes to the mtm inbox
  ($O_GH_MTM names another mtm).`

	return app
}

// buildManifest returns o-gh's Matomeru extension protocol manifest.
func buildManifest() *oden.ExtManifest {
	prFields := []oden.ExtField{
		{Name: "key", Type: "string", Required: true, Description: "PR key (owner/repo#number)"},
		{Name: "number", Type: "int", Description: "PR number"},
		{Name: "title", Type: "string", Description: "PR title"},
		{Name: "repo", Type: "string", Description: "Repository (owner/name)"},
		{Name: "author", Type: "string", Description: "PR author login"},
		{Name: "status", Type: "string", Enum: []string{"OPEN", "CLOSED", "MERGED"}, Description: "PR state"},
		{Name: "draft", Type: "bool", Description: "Whether the PR is a draft"},
		{Name: "ci", Type: "string", Enum: []string{"pass", "fail", "pending", "none"}, Description: "Computed CI state"},
		{Name: "review_decision", Type: "string", Description: "GitHub review decision"},
		{Name: "directReviewRequested", Type: "bool", Description: "Whether the configured GitHub user was individually requested"},
		{Name: "requestedTeams", Type: "list", Description: "Pending GitHub review teams"},
		{Name: "idealReviewer", Type: "object", Description: "Reviewer covering the most pending teams"},
		{Name: "recommendedReviewers", Type: "list", Description: "Suggested reviewer set for pending teams"},
		{Name: "candidates", Type: "list", Description: "Ranked candidates for pending teams"},
		{Name: "reviewerError", Type: "string", Description: "Reviewer lookup error"},
		{Name: "mergeable", Type: "string", Description: "Mergeability state"},
		{Name: "head", Type: "string", Description: "Head branch name"},
		{Name: "base", Type: "string", Description: "Base branch name"},
		{Name: "comments", Type: "int", Description: "Comment count"},
		{Name: "labels", Type: "list", Description: "PR labels"},
		{Name: "collection", Type: "list", Description: "Collections containing this PR"},
		{Name: "watching", Type: "bool", Description: "Explicitly watched in o-gh"},
		{Name: "is_ignored", Type: "bool", Description: "Ignored by user or rule"},
		{Name: "url", Type: "string", Description: "GitHub PR URL"},
		{Name: "updated_at", Type: "string", Description: "Last update timestamp (RFC3339)"},
		{Name: "created_at", Type: "string", Description: "Creation timestamp (RFC3339)"},
	}
	collFields := []oden.ExtField{
		{Name: "id", Type: "string", Required: true, Description: "Collection ID"},
		{Name: "title", Type: "string", Description: "Collection title"},
		{Name: "description", Type: "string", Description: "Collection description"},
		{Name: "count", Type: "int", Description: "Number of PRs in the collection"},
	}
	var cmds []oden.ExtCommand
	for _, sp := range commandSpecs() {
		if sp.HasTag("user") {
			cmds = append(cmds, oden.ExtCommand{
				ID:          sp.ID,
				Description: sp.Description,
				Tags:        sp.Tags,
			})
		}
	}
	return &oden.ExtManifest{
		Name:    "o-gh",
		Version: Version,
		Schemas: []oden.ExtSchema{
			{
				Kind:           "gh.pr",
				Title:          "Pull Request",
				Plural:         "Pull Requests",
				Fields:         prFields,
				DefaultColumns: []string{"key", "title", "author", "ci", "review_decision", "updated_at"},
				SummaryField:   "title",
				UniqueFields:   []string{"key", "url"},
			},
			{
				Kind:           "gh.collection",
				Title:          "Collection",
				Plural:         "Collections",
				Fields:         collFields,
				DefaultColumns: []string{"id", "title", "count", "description"},
				SummaryField:   "title",
				UniqueFields:   []string{"id"},
			},
		},
		Commands: cmds,
	}
}

func (t *Tool) extQuery(ctx context.Context, kind string, args []string) (oden.ExtQueryResult, error) {
	q := strings.ToLower(strings.TrimSpace(strings.Join(args, " ")))
	match := func(parts ...string) bool {
		if q == "" {
			return true
		}
		for _, p := range parts {
			if strings.Contains(strings.ToLower(p), q) {
				return true
			}
		}
		return false
	}
	cs, _, err := t.collect(ctx, t.config(), false)
	if err != nil {
		return oden.ExtQueryResult{}, err
	}
	items := []oden.ExtRecord{}
	if kind == "" || kind == "gh.pr" {
		for _, it := range allItems(cs) {
			if !match(it.Key, it.Title, it.Repo, it.Author, strings.Join(it.Labels, " "), strings.Join(it.In, " ")) {
				continue
			}
			created, _ := time.Parse(time.RFC3339, it.Created)
			updated, _ := time.Parse(time.RFC3339, it.Updated)
			star := "unstarred"
			if it.Watching {
				star = "starred"
			}
			arch := "active"
			if it.Ignored {
				arch = "archived"
			}
			items = append(items, oden.ExtRecord{
				Kind:          "gh.pr",
				ID:            rowIDPfx + it.Key,
				ArchiveStatus: arch,
				StarStatus:    star,
				CreatedAt:     created,
				UpdatedAt:     updated,
				Fields: map[string]any{
					"key":                   it.Key,
					"number":                it.Number,
					"title":                 it.Title,
					"repo":                  it.Repo,
					"author":                it.Author,
					"status":                it.Status,
					"draft":                 it.Draft,
					"ci":                    it.CI,
					"review_decision":       it.ReviewDecision,
					"directReviewRequested": it.DirectReviewRequested,
					"requestedTeams":        it.RequestedTeams,
					"idealReviewer":         it.IdealReviewer,
					"recommendedReviewers":  it.RecommendedReviewers,
					"candidates":            it.ReviewerCandidates,
					"reviewerError":         it.ReviewerError,
					"mergeable":             it.Mergeable,
					"head":                  it.Head,
					"base":                  it.Base,
					"comments":              it.Comments,
					"labels":                it.Labels,
					"collection":            it.In,
					"watching":              it.Watching,
					"is_ignored":            it.Ignored,
					"url":                   it.URL,
					"updated_at":            it.Updated,
					"created_at":            it.Created,
				},
			})
		}
	}
	if kind == "" || kind == "gh.collection" {
		for _, col := range collections {
			if !match(col.ID, col.Title, col.Description) {
				continue
			}
			items = append(items, oden.ExtRecord{
				Kind: "gh.collection",
				ID:   "collection/" + col.ID,
				Fields: map[string]any{
					"id":          col.ID,
					"title":       col.Title,
					"description": col.Description,
					"count":       len(cs[col.ID]),
				},
			})
		}
	}
	return oden.ExtQueryResult{Items: items, Total: len(items)}, nil
}

// --- PR subcommands ---------------------------------------------------------

func prCommand(t *Tool) oden.Command {
	freshParam := oden.Parameter{Name: "fresh", Type: "bool", Description: "Poll GitHub now instead of using the cached poll"}
	targetParam := oden.Parameter{Name: "target", Type: "string", Description: "PR URL, OWNER/REPO#N, pr/OWNER/REPO#N, or query"}

	listParams := []oden.Parameter{
		{Name: "collection", Type: "string", Default: "all", Description: "Collection: all, mine, reviews, oncall, watched, ignored"},
		freshParam,
	}

	collSub := func(col collection) oden.Command {
		return oden.Command{
			Name:       col.ID,
			Summary:    col.Title + ": " + col.Description,
			Usage:      "[--fresh] [--json]",
			Parameters: []oden.Parameter{freshParam},
			Handle: func(c *oden.Ctx) error {
				p, err := c.Parse([]oden.Parameter{freshParam})
				if err != nil {
					return err
				}
				cs, _, err := t.collect(c.Context, t.config(), p.Bool("fresh"))
				if err != nil {
					return err
				}
				return writePRList(c, p.Format(), cs[col.ID], t.now())
			},
		}
	}

	resolvePR := func(c *oden.Ctx, target string) (PRKey, error) {
		target = strings.TrimSpace(target)
		if target != "" {
			if k, err := parseKey(target); err == nil {
				return k, nil
			}
		}
		// Fall back to resolving against known PRs via oden's c.Resolve (prefix/title/picker).
		cs, _, err := t.collect(c.Context, t.config(), false)
		if err != nil {
			if target != "" {
				return parseKey(target)
			}
			return PRKey{}, err
		}
		all := allItems(cs)
		cands := make([]oden.Candidate, 0, len(all))
		for _, it := range all {
			cands = append(cands, oden.Candidate{
				ID:       rowIDPfx + it.Key,
				Title:    it.Key + " " + it.Title,
				Subtitle: it.Author + " · " + ciText(it.CI),
			})
		}
		cand, err := c.Resolve(target, cands, "PR")
		if err != nil {
			return PRKey{}, err
		}
		return parseKey(cand.ID)
	}

	targetArg := func(p oden.Parsed) string {
		if v := p.String("target"); v != "" {
			return v
		}
		return p.Arg(0, "")
	}

	children := []oden.Command{
		{
			Name:       "list",
			Summary:    "list PRs in a collection (default: all)",
			Usage:      "[--collection all|mine|reviews|oncall|watched|ignored] [--fresh] [--json]",
			Parameters: listParams,
			Handle: func(c *oden.Ctx) error {
				p, err := c.Parse(listParams)
				if err != nil {
					return err
				}
				which := p.String("collection")
				if which == "" {
					which = "all"
				}
				if which != "all" {
					if _, ok := collectionByID(which); !ok {
						return fmt.Errorf("collection %q: one of all, mine, reviews, oncall, watched, ignored", which)
					}
				}
				cs, _, err := t.collect(c.Context, t.config(), p.Bool("fresh"))
				if err != nil {
					return err
				}
				var items []Item
				if which == "all" {
					items = allItems(cs)
				} else {
					items = cs[which]
				}
				return writePRList(c, p.Format(), items, t.now())
			},
		},
	}

	for _, col := range collections {
		children = append(children, collSub(col))
	}

	children = append(children,
		oden.Command{
			Name:       "show",
			Summary:    "show PR details as Markdown (or JSON with --json)",
			Usage:      "[--target PR] [PR] [--json]",
			Parameters: []oden.Parameter{targetParam},
			Handle: func(c *oden.Ctx) error {
				p, err := c.Parse([]oden.Parameter{targetParam})
				if err != nil {
					return err
				}
				k, err := resolvePR(c, targetArg(p))
				if err != nil {
					return err
				}
				it, err := t.item(c.Context, t.config(), k)
				if err != nil {
					return err
				}
				if p.Format() == "json" {
					return c.WriteJSON(it)
				}
				_, err = io.WriteString(c.Stdout, viewText(it))
				return err
			},
		},
		oden.Command{
			Name:       "get",
			Summary:    "get a single PR record as JSON",
			Usage:      "[--target PR] [PR]",
			Parameters: []oden.Parameter{targetParam},
			Handle: func(c *oden.Ctx) error {
				p, err := c.Parse([]oden.Parameter{targetParam})
				if err != nil {
					return err
				}
				k, err := resolvePR(c, targetArg(p))
				if err != nil {
					return err
				}
				cs, _, err := t.collect(c.Context, t.config(), false)
				if err != nil {
					return err
				}
				it, ok := cs.find(k.URL())
				if !ok {
					if it, err = t.item(c.Context, t.config(), k); err != nil {
						return err
					}
				}
				return c.WriteJSON(map[string]any{
					"id":   rowIDPfx + it.Key,
					"item": it,
				})
			},
		},
		oden.Command{
			Name:       "open",
			Summary:    "open a PR in the browser",
			Usage:      "[--target PR] [PR]",
			Parameters: []oden.Parameter{targetParam},
			Handle: func(c *oden.Ctx) error {
				p, err := c.Parse([]oden.Parameter{targetParam})
				if err != nil {
					return err
				}
				k, err := resolvePR(c, targetArg(p))
				if err != nil {
					return err
				}
				res, err := t.openPR(c.Context, k)
				if err != nil {
					return err
				}
				if p.Format() == "json" {
					return c.WriteJSON(res)
				}
				return c.Printf("opened %s\n", k.URL())
			},
		},
		oden.Command{
			Name:       "open-files",
			Summary:    "open a PR's changed files in the browser",
			Usage:      "[--target PR] [PR]",
			Parameters: []oden.Parameter{targetParam},
			Handle: func(c *oden.Ctx) error {
				p, err := c.Parse([]oden.Parameter{targetParam})
				if err != nil {
					return err
				}
				k, err := resolvePR(c, targetArg(p))
				if err != nil {
					return err
				}
				res, err := t.openFiles(c.Context, k)
				if err != nil {
					return err
				}
				if p.Format() == "json" {
					return c.WriteJSON(res)
				}
				return c.Printf("opened %s\n", res["opened"])
			},
		},
		oden.Command{
			Name:    "open-search",
			Summary: "open a collection's GitHub search in the browser",
			Usage:   "[--collection mine|reviews|oncall]",
			Parameters: []oden.Parameter{
				{Name: "collection", Type: "string", Default: Mine, Description: "Collection whose GitHub search to open"},
			},
			Handle: func(c *oden.Ctx) error {
				params := []oden.Parameter{{Name: "collection", Type: "string", Default: Mine}}
				p, err := c.Parse(params)
				if err != nil {
					return err
				}
				collID := p.String("collection")
				if collID == "" {
					collID = p.Arg(0, Mine)
				}
				res, err := t.openSearch(c.Context, t.config(), collID)
				if err != nil {
					return err
				}
				if p.Format() == "json" {
					return c.WriteJSON(res)
				}
				return c.Printf("opened %s\n", res["opened"])
			},
		},
		oden.Command{
			Name:       "yank-url",
			Summary:    "copy a PR's URL to the clipboard",
			Usage:      "[--target PR] [PR]",
			Parameters: []oden.Parameter{targetParam},
			Handle: func(c *oden.Ctx) error {
				p, err := c.Parse([]oden.Parameter{targetParam})
				if err != nil {
					return err
				}
				k, err := resolvePR(c, targetArg(p))
				if err != nil {
					return err
				}
				res := t.yankURL(k)
				if p.Format() == "json" {
					return c.WriteJSON(res)
				}
				return c.Printf("%s\n", k.URL())
			},
		},
		oden.Command{
			Name:       "yank-branch",
			Summary:    "copy a PR's head branch to the clipboard",
			Usage:      "[--target PR] [PR]",
			Parameters: []oden.Parameter{targetParam},
			Handle: func(c *oden.Ctx) error {
				p, err := c.Parse([]oden.Parameter{targetParam})
				if err != nil {
					return err
				}
				k, err := resolvePR(c, targetArg(p))
				if err != nil {
					return err
				}
				res, err := t.yankBranch(c.Context, t.config(), k)
				if err != nil {
					return err
				}
				if p.Format() == "json" {
					return c.WriteJSON(res)
				}
				return c.Printf("%s\n", res["branch"])
			},
		},
		oden.Command{
			Name:       "watch",
			Summary:    "watch a PR (joins Watched and sends CI signals)",
			Usage:      "[--target PR] [PR]",
			Parameters: []oden.Parameter{targetParam},
			Handle: func(c *oden.Ctx) error {
				p, err := c.Parse([]oden.Parameter{targetParam})
				if err != nil {
					return err
				}
				k, err := resolvePR(c, targetArg(p))
				if err != nil {
					return err
				}
				res, err := t.watch(k)
				if err != nil {
					return err
				}
				if p.Format() == "json" {
					return c.WriteJSON(res)
				}
				return c.Printf("watching %s\n", k.String())
			},
		},
		oden.Command{
			Name:       "unwatch",
			Summary:    "stop watching a PR",
			Usage:      "[--target PR] [PR]",
			Parameters: []oden.Parameter{targetParam},
			Handle: func(c *oden.Ctx) error {
				p, err := c.Parse([]oden.Parameter{targetParam})
				if err != nil {
					return err
				}
				k, err := resolvePR(c, targetArg(p))
				if err != nil {
					return err
				}
				res, err := t.unwatch(k)
				if err != nil {
					return err
				}
				if p.Format() == "json" {
					return c.WriteJSON(res)
				}
				return c.Printf("unwatched %s\n", k.String())
			},
		},
		oden.Command{
			Name:       "ignore",
			Summary:    "ignore a PR (moves to Ignored, no signals)",
			Usage:      "[--target PR] [PR]",
			Parameters: []oden.Parameter{targetParam},
			Handle: func(c *oden.Ctx) error {
				p, err := c.Parse([]oden.Parameter{targetParam})
				if err != nil {
					return err
				}
				k, err := resolvePR(c, targetArg(p))
				if err != nil {
					return err
				}
				res, err := t.ignore(k)
				if err != nil {
					return err
				}
				if p.Format() == "json" {
					return c.WriteJSON(res)
				}
				return c.Printf("ignored %s\n", k.String())
			},
		},
		oden.Command{
			Name:       "unignore",
			Summary:    "stop ignoring a PR (overrides ignore rules)",
			Usage:      "[--target PR] [PR]",
			Parameters: []oden.Parameter{targetParam},
			Handle: func(c *oden.Ctx) error {
				p, err := c.Parse([]oden.Parameter{targetParam})
				if err != nil {
					return err
				}
				k, err := resolvePR(c, targetArg(p))
				if err != nil {
					return err
				}
				res, err := t.unignore(t.config(), k)
				if err != nil {
					return err
				}
				if p.Format() == "json" {
					return c.WriteJSON(res)
				}
				return c.Printf("unignored %s\n", k.String())
			},
		},
		oden.Command{
			Name:    "checkout",
			Summary: "check out a PR branch with gh pr checkout",
			Usage:   "[--target PR] [--dir DIR] [PR]",
			Parameters: []oden.Parameter{
				targetParam,
				{Name: "dir", Type: "string", Description: "Repository directory (default current directory)"},
			},
			Handle: func(c *oden.Ctx) error {
				params := []oden.Parameter{targetParam, {Name: "dir", Type: "string"}}
				p, err := c.Parse(params)
				if err != nil {
					return err
				}
				k, err := resolvePR(c, targetArg(p))
				if err != nil {
					return err
				}
				res, err := t.checkout(c.Context, k, p.String("dir"))
				if err != nil {
					return err
				}
				if p.Format() == "json" {
					return c.WriteJSON(res)
				}
				return c.Printf("checked out %s in %s\n", k.String(), res["dir"])
			},
		},
		oden.Command{
			Name:    "send-to-inbox",
			Summary: "send a PR to the mtm inbox as an action item",
			Usage:   "[--target PR] [--why REASON] [PR]",
			Parameters: []oden.Parameter{
				targetParam,
				{Name: "why", Type: "string", Description: "Why it needs attention"},
			},
			Handle: func(c *oden.Ctx) error {
				params := []oden.Parameter{targetParam, {Name: "why", Type: "string"}}
				p, err := c.Parse(params)
				if err != nil {
					return err
				}
				k, err := resolvePR(c, targetArg(p))
				if err != nil {
					return err
				}
				s, err := t.sendToInbox(c.Context, k, p.String("why"))
				if err != nil {
					return err
				}
				if p.Format() == "json" {
					return c.WriteJSON(s)
				}
				return c.Printf("sent %s to inbox\n", s.Key)
			},
		},
		oden.Command{
			Name:    "refresh",
			Summary: "poll GitHub now and print collection counts",
			Usage:   "[--json]",
			Handle: func(c *oden.Ctx) error {
				p, err := c.Parse(nil)
				if err != nil {
					return err
				}
				res, err := t.refresh(c.Context, t.config())
				if err != nil {
					return err
				}
				if p.Format() == "json" {
					return c.WriteJSON(res)
				}
				rows := make([][]string, 0, len(collections))
				for _, col := range collections {
					rows = append(rows, []string{col.ID, col.Title, fmt.Sprint(res[col.ID])})
				}
				return c.WriteTable([]string{"collection", "title", "count"}, rows)
			},
		},
	)

	return oden.Command{
		Name:     "pr",
		Aliases:  []string{"prs"},
		Summary:  "list, inspect, watch, ignore and act on pull requests",
		Children: children,
	}
}

func writePRList(c *oden.Ctx, format string, items []Item, now time.Time) error {
	if format == "json" {
		if items == nil {
			items = []Item{}
		}
		return c.WriteJSON(items)
	}
	rows := make([][]string, 0, len(items))
	for _, it := range items {
		rows = append(rows, prCells(it, now))
	}
	return c.WriteTable([]string{"PR", "Title", "Author", "CI", "Review", "Updated"}, rows)
}

// --- Collection subcommands -------------------------------------------------

func collectionCommand(t *Tool) oden.Command {
	return oden.Command{
		Name:    "collection",
		Aliases: []string{"collections"},
		Summary: "list, show and open PR collections",
		Children: []oden.Command{
			{
				Name:    "list",
				Summary: "list all PR collections",
				Usage:   "[--json]",
				Handle: func(c *oden.Ctx) error {
					p, err := c.Parse(nil)
					if err != nil {
						return err
					}
					if p.Format() == "json" {
						return c.WriteJSON(collections)
					}
					rows := make([][]string, 0, len(collections))
					for _, col := range collections {
						rows = append(rows, []string{col.ID, col.Title, col.Description})
					}
					return c.WriteTable([]string{"id", "title", "description"}, rows)
				},
			},
			{
				Name:    "show",
				Summary: "list PRs in a collection",
				Usage:   "<collection> [--fresh] [--json]",
				Parameters: []oden.Parameter{
					{Name: "fresh", Type: "bool", Description: "Poll GitHub now"},
				},
				Handle: func(c *oden.Ctx) error {
					params := []oden.Parameter{{Name: "fresh", Type: "bool"}}
					p, err := c.Parse(params)
					if err != nil {
						return err
					}
					cands := make([]oden.Candidate, 0, len(collections))
					for _, col := range collections {
						cands = append(cands, oden.Candidate{ID: col.ID, Title: col.Title, Subtitle: col.Description})
					}
					cand, err := c.Resolve(p.Arg(0, ""), cands, "collection")
					if err != nil {
						return err
					}
					cs, _, err := t.collect(c.Context, t.config(), p.Bool("fresh"))
					if err != nil {
						return err
					}
					return writePRList(c, p.Format(), cs[cand.ID], t.now())
				},
			},
			{
				Name:    "open",
				Summary: "open a collection's GitHub search in the browser",
				Usage:   "[collection]",
				Handle: func(c *oden.Ctx) error {
					p, err := c.Parse(nil)
					if err != nil {
						return err
					}
					res, err := t.openSearch(c.Context, t.config(), p.Arg(0, Mine))
					if err != nil {
						return err
					}
					if p.Format() == "json" {
						return c.WriteJSON(res)
					}
					return c.Printf("opened %s\n", res["opened"])
				},
			},
		},
	}
}

// --- Signals subcommand -----------------------------------------------------

func signalsCommand(t *Tool) oden.Command {
	dryParam := oden.Parameter{Name: "dry-run", Type: "bool", Description: "Preview signals without sending or saving snapshot"}
	return oden.Command{
		Name:       "signals",
		Aliases:    []string{"signal"},
		Summary:    "poll GitHub and push new PR signals to the mtm inbox",
		Usage:      "[preview|push] [--dry-run]",
		Parameters: []oden.Parameter{dryParam},
		Handle: func(c *oden.Ctx) error {
			p, err := c.Parse([]oden.Parameter{dryParam})
			if err != nil {
				return err
			}
			dry := p.Bool("dry-run")
			switch sub := p.Arg(0, ""); sub {
			case "", "push":
			case "preview":
				dry = true
			default:
				return fmt.Errorf("signals: unknown subcommand %q (expected preview or push)", sub)
			}
			res, err := t.runSignals(c.Context, t.config(), dry)
			if err != nil {
				return err
			}
			return c.WriteJSON(res)
		},
	}
}

// --- Oncall subcommand ------------------------------------------------------

func oncallCommand(t *Tool) oden.Command {
	return oden.Command{
		Name:    "oncall",
		Summary: "show on-call window status and review query",
		Usage:   "[status] [--json]",
		Handle: func(c *oden.Ctx) error {
			p, err := c.Parse(nil)
			if err != nil {
				return err
			}
			if sub := p.Arg(0, ""); sub != "" && sub != "status" {
				return fmt.Errorf("oncall: unknown subcommand %q", sub)
			}
			cfg := t.config()
			oc := Oncall{
				Mode:  t.stringSetting(setOncallMode, OncallAuto),
				Start: t.stringSetting(setOncallStart, ""),
				Weeks: t.intSetting(setOncallWeeks, 1),
			}
			start, end, hasWin := oc.Window(t.now().Location())
			info := map[string]any{
				"mode":         oc.Mode,
				"active":       cfg.OncallActive,
				"start":        oc.Start,
				"weeks":        oc.Weeks,
				"review_query": cfg.OncallQuery,
			}
			if hasWin {
				info["window_start"] = start.Format("2006-01-02")
				info["window_end"] = end.Format("2006-01-02")
			}
			if oc.Problem() != "" {
				info["problem"] = oc.Problem()
			}
			if p.Format() == "json" {
				return c.WriteJSON(info)
			}
			rows := [][]string{
				{"mode", oc.Mode},
				{"active", fmt.Sprint(cfg.OncallActive)},
				{"start", oc.Start},
				{"weeks", fmt.Sprint(oc.Weeks)},
				{"review_query", cfg.OncallQuery},
			}
			return c.WriteTable([]string{"field", "value"}, rows)
		},
	}
}

// --- View / TUI subcommand --------------------------------------------------

func viewCommand(t *Tool) oden.Command {
	params := []oden.Parameter{
		{Name: "smoke", Type: "bool", Description: "Render one frame on fixture data and exit"},
		{Name: "dump", Type: "bool", Description: "Dump full rendered frame in smoke mode"},
		{Name: "width", Type: "int", Default: "120", Description: "Frame width for --smoke"},
		{Name: "height", Type: "int", Default: "32", Description: "Frame height for --smoke"},
	}
	return oden.Command{
		Name:       "view",
		Summary:    "open the interactive PRs TUI",
		Usage:      "[--smoke] [--dump] [--width N] [--height N]",
		Parameters: params,
		Handle: func(c *oden.Ctx) error {
			p, err := c.Parse(params)
			if err != nil {
				return err
			}
			if p.Bool("smoke") {
				return runSmoke(c.Stdout, p.Bool("dump") || p.Has("width") || p.Has("height"), p.Int("width"), p.Int("height"))
			}
			return runTUI(t, nil)
		},
	}
}

func runTUI(t *Tool, args []string) error {
	// Support root flags like `o-gh --smoke` if forwarded, though cli.NewApp handles --smoke directly.
	for _, a := range args {
		if a == "--smoke" {
			return runSmoke(t.Stdout, false, 120, 32)
		}
	}
	if len(args) > 0 {
		return errors.New("unexpected flag: " + args[0])
	}
	env := newEnv(t)
	sh := newShell(env)
	_, err := tea.NewProgram(sh).Run()
	return err
}
