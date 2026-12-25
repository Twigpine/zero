package usage

import (
	"encoding/json"
	"strings"

	"github.com/Twigpine/zero/internal/sessions"
)

// SpecialistSource is the "source" value of the accounting events a parent session
// records for its specialists.
const SpecialistSource = "specialist"

// specialistRollup holds the fields that tell a specialist rollup apart from a
// session's own usage. A parent session stores one rollup per specialist run,
// summing tokens the child session has already recorded request by request.
type specialistRollup struct {
	Source         string `json:"source"`
	ChildSessionID string `json:"childSessionId"`
	UsageEvents    int    `json:"usageEvents"`
}

func decodeSpecialistRollup(event sessions.Event) (specialistRollup, bool) {
	if event.Type != sessions.EventUsage {
		return specialistRollup{}, false
	}
	var rollup specialistRollup
	if err := json.Unmarshal(event.Payload, &rollup); err != nil {
		return specialistRollup{}, false
	}
	rollup.ChildSessionID = strings.TrimSpace(rollup.ChildSessionID)
	return rollup, rollup.Source == SpecialistSource && rollup.ChildSessionID != ""
}

// usageRequests returns how many model requests a usage event stands for: one,
// except for a specialist rollup, which carries the count of its run.
func usageRequests(event sessions.Event) int {
	if rollup, ok := decodeSpecialistRollup(event); ok && rollup.UsageEvents > 0 {
		return rollup.UsageEvents
	}
	return 1
}

// DropCountedRollups removes specialist rollups whose child session's own usage
// is also in events, so the same tokens are not counted twice. The child's
// events are the ones kept because they carry the real dates, model and cache
// counts. A rollup stays when the child is absent, as in a report limited to the
// parent session or after the child session was removed.
//
// Call it before any date filter: a child's usage outside the range must still
// drop its rollup inside it.
func DropCountedRollups(events []sessions.Event) []sessions.Event {
	hasOwnUsage := map[string]bool{}
	for _, event := range events {
		if event.Type != sessions.EventUsage {
			continue
		}
		if _, isRollup := decodeSpecialistRollup(event); !isRollup {
			hasOwnUsage[event.SessionID] = true
		}
	}
	kept := make([]sessions.Event, 0, len(events))
	for _, event := range events {
		if rollup, ok := decodeSpecialistRollup(event); ok && hasOwnUsage[rollup.ChildSessionID] {
			continue
		}
		kept = append(kept, event)
	}
	return kept
}
