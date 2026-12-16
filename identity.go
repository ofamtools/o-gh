package main

import (
	"regexp"
	"strings"
)

var githubSearchToken = regexp.MustCompile(`(?:[^\s"]+|"[^"]*")+`)

func expandMe(query, login string) string {
	return githubSearchToken.ReplaceAllStringFunc(query, func(token string) string {
		if !strings.ContainsRune(token, '"') && strings.HasSuffix(token, ":@me") {
			return strings.TrimSuffix(token, "@me") + login
		}
		return token
	})
}

func userReviewQuery(query, login string) string {
	found := false
	direct := githubSearchToken.ReplaceAllStringFunc(query, func(token string) string {
		switch {
		case strings.EqualFold(token, "review-requested:"+login):
			found = true
			return "user-review-requested:" + login
		case strings.EqualFold(token, "user-review-requested:"+login):
			found = true
		}
		return token
	})
	if !found {
		return ""
	}
	return direct
}
