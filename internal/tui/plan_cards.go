package tui

import (
	tea "charm.land/bubbletea/v2"

	"github.com/Twigpine/zero/internal/specialist"
	"github.com/Twigpine/zero/internal/streamjson"
)

// planTaskMsg turns a progress event of an orchestrate task into the message
// that moves its specialist card, or nil for any other event. One orchestrate
// call runs several children, so each card is keyed by the child's session.
func planTaskMsg(runID int, event streamjson.Event) tea.Msg {
	taskID := event.Meta[specialist.PlanTaskMetaKey]
	if taskID == "" {
		return nil
	}
	switch event.Type {
	case streamjson.EventRunStart:
		return specialistStartMsg{runID: runID, name: event.Name, description: taskID, childSessionID: event.SessionID}
	case streamjson.EventToolCall:
		return specialistProgressMsg{runID: runID, toolCallID: event.SessionID, toolName: event.Name, detail: toolCallSummary(event)}
	case streamjson.EventUsage:
		if event.TotalTokens != nil && *event.TotalTokens > 0 {
			return specialistProgressMsg{runID: runID, toolCallID: event.SessionID, tokens: *event.TotalTokens}
		}
	case streamjson.EventRunEnd:
		return specialistCompleteMsg{
			runID:          runID,
			toolCallID:     event.SessionID,
			childSessionID: event.SessionID,
			status:         parseSpecialistStatus(event.Status),
			errorMsg:       event.Message,
		}
	}
	return nil
}
