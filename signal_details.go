package main

import (
	"fmt"
	"slices"
	"time"
)

type signalOccurrence struct {
	ID string    `json:"id"`
	At time.Time `json:"at"`
}

func previousPR(prev *Snapshot, url string) PRState {
	if prev == nil {
		return PRState{}
	}
	return prev.PRs[url]
}

func retryKey(s Signal) string {
	return fmt.Sprintf("%s:%t:%s:%s", s.ItemKey(), s.DirectReviewRequested, s.Status, s.ChangeSummary)
}

func signalDetails(s Signal, pr PR, was PRState, prev *Snapshot, next Snapshot) Signal {
	s.Source, s.Repo, s.Author = "github", pr.Repo, pr.Author
	s.Status, s.PreviousStatus = pr.Status, was.Status
	s.DirectReviewRequested = pr.DirectReviewRequested
	s.Checks = append([]Check{}, pr.Checks...)
	s.ReviewDecision, s.Mergeable = pr.ReviewDecision, pr.Mergeable
	s.IdealReviewer = pr.IdealReviewer
	s.RecommendedReviewers = append([]ReviewerCandidate{}, pr.RecommendedReviewers...)
	switch s.Kind {
	case kindReview, kindOncall:
		s.EventKind = "pr.review_requested"
		s.ChangeSummary = "Team review requested"
		if s.DirectReviewRequested {
			s.ChangeSummary = "Individual review requested"
		}
	case kindCI:
		s.EventKind = "pr.ci_changed"
		s.ChangeSummary = fmt.Sprintf("CI: %s → %s", s.From, s.To)
	case kindPRReview:
		s.EventKind = "pr.review_submitted"
	case kindComment:
		s.EventKind = "pr.comment_added"
	case kindConflicts:
		s.EventKind = "pr.status_changed"
		s.ChangeSummary = fmt.Sprintf("Mergeability: %s → %s", was.Mergeable, pr.Mergeable)
	case kindMerged, kindClosed, kindStatus:
		s.EventKind = "pr.status_changed"
		if s.ChangeSummary == "" {
			s.ChangeSummary = fmt.Sprintf("Status: %s → %s", was.Status, pr.Status)
		}
	}
	if s.ChangeSummary == "" {
		s.ChangeSummary = s.Why
	}
	s.OccurredAt = next.At
	s.ExternalID = fmt.Sprintf("%s:%d", s.ItemKey(), next.Sequence)
	if prev != nil {
		if retry, ok := prev.Retry[retryKey(s)]; ok {
			s.ExternalID, s.OccurredAt = retry.ID, retry.At
		}
	}
	return s
}

func statusChanges(was, now PRState, includeMergeability bool) []string {
	var changes []string
	fields := [][3]string{
		{"Status", was.Status, now.Status},
		{"Review decision", was.ReviewDecision, now.ReviewDecision},
	}
	if includeMergeability {
		fields = append(fields, [3]string{"Mergeability", was.Mergeable, now.Mergeable})
	}
	for _, field := range fields {
		if field[1] != "" && field[2] != "" && field[1] != field[2] {
			changes = append(changes, fmt.Sprintf("%s: %s → %s", field[0], field[1], field[2]))
		}
	}
	if was.Draft != nil && now.Draft != nil && *was.Draft != *now.Draft {
		draftState := []string{"draft", "ready for review"}
		if *now.Draft {
			slices.Reverse(draftState)
		}
		changes = append(changes, fmt.Sprintf("Readiness: %s → %s", draftState[0], draftState[1]))
	}
	return changes
}
