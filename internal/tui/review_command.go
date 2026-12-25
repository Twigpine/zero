package tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
)

// /review is a prompt that comes with Zero. It is not in commandDefinitions,
// because a builtin there wins over a custom command or a skill of the same name,
// and people already have their own /review.
const (
	reviewCommandName        = "review"
	reviewCommandUsage       = "/review [branch|commit|pull request|instructions]"
	reviewCommandDescription = "Review changes and report problems, without editing."
)

// hasOwnReviewCommand reports whether a custom command or a skill is behind /review.
func (m model) hasOwnReviewCommand() bool {
	if _, ok := m.lookupUserCommand(reviewCommandName); ok {
		return true
	}
	_, ok := m.lookupSkillCommand(reviewCommandName)
	return ok
}

// handleReviewCommand runs the review that comes with Zero. The caller has tried
// custom commands and skills before; one that has nothing to send ends up here too.
func (m model) handleReviewCommand(raw string) (model, tea.Cmd, bool) {
	name, args := splitUserCommand(raw)
	if name != reviewCommandName || m.hasOwnReviewCommand() {
		return m, nil, false
	}
	return m.launchOrDeferExpandedPrompt(raw, reviewPrompt(args))
}

func (m model) matchReviewSuggestion(token string) []commandSuggestion {
	prefix := strings.ToLower(strings.TrimSpace(token))
	if prefix == "" || !strings.HasPrefix("/"+reviewCommandName, prefix) || m.hasOwnReviewCommand() {
		return nil
	}
	return []commandSuggestion{{Name: "/" + reviewCommandName, Desc: reviewCommandDescription}}
}

func reviewPrompt(target string) string {
	what := "Review the uncommitted changes in this repository: `git status --short`, `git diff --cached` and `git diff`. " +
		"Untracked files are part of the changes, so read them too. " +
		"If there are no changes, say so and stop."
	if target != "" {
		what = "Review what this asks for: " + target + "\n\n" +
			"If it names a branch, review what the current branch adds to it (`git diff <branch>...HEAD`). " +
			"If it names a commit, review that commit (`git show <commit>`). " +
			"If it is the number or address of a pull request, use `gh pr view` and `gh pr diff`. " +
			"Otherwise review the uncommitted changes, untracked files included, and follow it as instructions."
	}
	return what + `

This is only a review: do not edit files, commit, or post anything.

- A diff is not enough. Read the code around each change and the code that calls it.
- Look for bugs the changes introduce: wrong results, crashes, lost data, security holes, missed error cases, broken callers. Then for changed behavior that has no test.
- Report only what you checked in the code. Leave out style, praise, and problems that were there before.

List the problems, the most serious first. For each one give the file and line, the input or situation in which it goes wrong, what happens then, and a short suggestion. If you find none, say so, and name anything you could not check.`
}
