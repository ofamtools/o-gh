package main

import (
	"errors"
	"fmt"
	"strings"

	"ofam.dev/oden"
)

func promptCollectionCommand(t *Tool, col collection) oden.Command {
	params := []oden.Parameter{{Name: "fresh", Type: "bool", Description: "Poll GitHub now"}}
	usage := "[--fresh] [--json]"
	if col.ID == Reviews {
		params = append(params, oden.Parameter{Name: "direct", Type: "bool", Description: "Include only requests made to the configured GitHub user"})
		usage = "[--direct] " + usage
	}
	return oden.Command{
		Name: col.ID, Summary: col.Description, Usage: usage, Parameters: params,
		Handle: func(c *oden.Ctx) error {
			p, err := c.Parse(params)
			if err != nil {
				return err
			}
			cs, _, err := t.collect(c.Context, t.config(), p.Bool("fresh"))
			if err != nil {
				return err
			}
			items := cs[col.ID]
			if p.Bool("direct") {
				items = []Item{}
				for _, it := range cs[col.ID] {
					if it.DirectReviewRequested && it.Status == "OPEN" {
						items = append(items, it)
					}
				}
			}
			return writePRList(c, p.Format(), items, t.now())
		},
	}
}

func reviewersCommand(t *Tool) oden.Command {
	return oden.Command{
		Name: "reviewers", Summary: "rank code reviewers for the pending teams on a PR",
		Usage: "<pr-url-or-repo#num> [--json]",
		Handle: func(c *oden.Ctx) error {
			args, err := c.Parse(nil)
			if err != nil {
				return err
			}
			key, err := parseKey(args.Arg(0, ""))
			if err != nil {
				return err
			}
			p, err := t.poll(c.Context, Query{Watched: []PRKey{key}, Detail: true})
			if err != nil {
				return err
			}
			if len(p.Watched) == 0 {
				return fmt.Errorf("%s: no such PR", key.String())
			}
			reviewers, failures, err := t.reviewerSuggestions(c.Context, p.Watched, true)
			if err != nil {
				return err
			}
			if err := errors.Join(failures...); err != nil {
				return err
			}
			out := reviewers[0]
			if args.Format() == "json" {
				return c.WriteJSON(out)
			}
			rows := make([][]string, 0, len(out.Candidates))
			for _, candidate := range out.Candidates {
				selected := ""
				for _, member := range out.RecommendedSet {
					if member.Login == candidate.Login {
						selected = "yes"
						break
					}
				}
				rows = append(rows, []string{candidate.Login, candidate.Name, candidate.Email, strings.Join(candidate.TeamsCovered, ", "), selected})
			}
			return c.WriteTable([]string{"Login", "Name", "Email", "Teams covered", "Recommended"}, rows)
		},
	}
}
