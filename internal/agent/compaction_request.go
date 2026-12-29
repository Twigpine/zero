package agent

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// userRequestLabel heads the user's own words in the summary message.
const userRequestLabel = "## The user's request, word for word"

// maxUserRequestTokens caps how much of the user's request a compaction carries
// over. Small context windows get an eighth of the window instead.
const maxUserRequestTokens = 20_000

func userRequestTokenBudget(contextWindow int) int {
	return min(maxUserRequestTokens, contextWindow/8)
}

// appendUserRequest adds the user's request to a compaction summary unchanged.
// The run was started with it and everything else in the history follows from
// it, so a summary of it is not good enough: a name, a number or a "do not" that
// the summarizer drops is gone for the rest of the run.
//
// The request is taken from the run's own record and not from the messages
// being removed, so a second or third compaction still has the original text.
func appendUserRequest(summary string, task *taskStateSnapshot, maxTokens int) string {
	if task == nil {
		return summary
	}
	request := clipUserRequest(strings.TrimSpace(task.Objective), maxTokens*4)
	if request == "" {
		return summary
	}
	return summary + "\n\n" + userRequestLabel + "\n" + request
}

// clipUserRequest shortens an oversized request in the middle. The end gets the
// larger share: when a session continues, the prompt starts with the earlier
// conversation and the current request comes last.
func clipUserRequest(request string, maxBytes int) string {
	if len(request) <= maxBytes {
		return request
	}
	if maxBytes <= 0 {
		return ""
	}
	head, tail := maxBytes/4, len(request)-(maxBytes-maxBytes/4)
	for head > 0 && !utf8.RuneStart(request[head]) {
		head--
	}
	for tail < len(request) && !utf8.RuneStart(request[tail]) {
		tail++
	}
	return fmt.Sprintf("%s\n\n[... %d bytes left out ...]\n\n%s", request[:head], tail-head, request[tail:])
}
