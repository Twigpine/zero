package openai

import (
	"encoding/json"
	"strings"

	"github.com/Twigpine/zero/internal/zeroruntime"
)

// The Responses API runs with store=false, so the backend remembers nothing
// between requests. Over one WebSocket the response chain carries the model's
// reasoning forward, but a request that starts a new chain (a changed tool list,
// a compacted history) or goes over plain HTTP has to bring everything itself:
// the encrypted reasoning items, the phase of each assistant message, and the
// order the model produced them in.
//
// zeroruntime.Message flattens a response into one text and a list of calls, so
// that order is recorded separately, in one ReasoningBlock per response.
const (
	responsesReplayType = "output_order"

	// Encrypted reasoning can only be read by the service that wrote it. A session
	// can change between a login and an API key, so each has a name of its own.
	loginReplaySource  = "openai-responses"
	apiKeyReplaySource = "openai-responses-api"
)

// outputEntry is one item of a response, in the order the model produced it.
// Exactly one of Reasoning, CallID and TextBytes is set. Text and call contents
// stay in the message; the entry only says which part of it belongs here.
type outputEntry struct {
	Reasoning *reasoningItem `json:"reasoning,omitempty"`
	CallID    string         `json:"call,omitempty"`
	TextBytes int            `json:"text,omitempty"`
	Phase     string         `json:"phase,omitempty"`
}

// reasoningItem holds the parts of a reasoning item that go back to the API.
type reasoningItem struct {
	ID               string          `json:"id,omitempty"`
	Summary          json.RawMessage `json:"summary,omitempty"`
	EncryptedContent string          `json:"encrypted_content"`
}

func (item reasoningItem) inputItem() inputItem {
	summary := item.Summary
	if len(summary) == 0 || string(summary) == "null" {
		// The API requires the field even when there is no summary.
		summary = json.RawMessage("[]")
	}
	return inputItem{
		Type:             "reasoning",
		ID:               item.ID,
		Summary:          summary,
		EncryptedContent: item.EncryptedContent,
	}
}

// recordReasoning keeps a finished reasoning item. Without encrypted content
// there is only an ID, which the backend cannot look up under store=false.
func (state *responsesState) recordReasoning(item *itemPayload) {
	if item.EncryptedContent == "" {
		return
	}
	state.recordMessage("")
	state.order = append(state.order, outputEntry{Reasoning: &reasoningItem{
		ID:               item.ID,
		Summary:          item.Summary,
		EncryptedContent: item.EncryptedContent,
	}})
}

// recordCall keeps the place of a finished tool call.
func (state *responsesState) recordCall(key string) {
	state.recordMessage("")
	state.order = append(state.order, outputEntry{CallID: key})
}

// recordMessage closes the assistant message whose text was streamed since the
// previous one ended. The other items call it too, in case a message was
// followed by one of them without being closed itself.
func (state *responsesState) recordMessage(phase string) {
	if size := state.text.Len() - state.textRecorded; size > 0 {
		state.order = append(state.order, outputEntry{TextBytes: size, Phase: phase})
		state.textRecorded = state.text.Len()
	}
}

// replayBlocks returns the recorded order for the message built from this
// response, or nil when the message alone already says everything.
func (state *responsesState) replayBlocks() []zeroruntime.ReasoningBlock {
	state.recordMessage("")

	// Reasoning belongs in front of the item it led to; here there is none.
	order := state.order
	for len(order) > 0 && order[len(order)-1].Reasoning != nil {
		order = order[:len(order)-1]
	}
	visible := strings.TrimSpace(state.text.String()) != ""
	needed := false
	for _, entry := range order {
		visible = visible || entry.CallID != ""
		needed = needed || entry.Reasoning != nil || entry.Phase != ""
	}
	if !visible || !needed {
		return nil
	}
	data, err := json.Marshal(order)
	if err != nil {
		return nil
	}
	return []zeroruntime.ReasoningBlock{{
		Provider: state.replaySource,
		Type:     responsesReplayType,
		Data:     string(data),
	}}
}

// outputInputItems returns the response as the input items the next request will
// carry for it. It goes through the same conversion as that request, so the two
// compare equal and the response chain can be continued.
func (state *responsesState) outputInputItems() []inputItem {
	message := zeroruntime.Message{Content: state.text.String(), Reasoning: state.replayBlocks()}
	for _, key := range state.toolOrder {
		builder := state.toolCalls[key]
		if builder == nil || builder.ID == "" || builder.Name == "" {
			continue
		}
		message.ToolCalls = append(message.ToolCalls, zeroruntime.ToolCall{
			ID:             builder.ID,
			ProviderCallID: builder.CallID,
			Name:           builder.Name,
			Arguments:      builder.Arguments.String(),
			Freeform:       builder.Freeform,
		})
	}
	items, err := assistantInputItems(message, state.replaySource)
	if err != nil {
		return nil
	}
	return items
}

// orderedInputItems lays the message's text and calls out in the recorded order,
// with the reasoning items between them. It reports false when there is no order
// or the message no longer matches it, for example because a call was dropped;
// the reasoning then belongs to a response that is no longer in the history. An
// order from another source is left out for the same reason.
func orderedInputItems(message zeroruntime.Message, calls []inputItem, replaySource string) ([]inputItem, bool) {
	var order []outputEntry
	for _, block := range message.Reasoning {
		if block.Provider == replaySource && block.Type == responsesReplayType {
			if err := json.Unmarshal([]byte(block.Data), &order); err != nil {
				return nil, false
			}
		}
	}
	if len(order) == 0 {
		return nil, false
	}
	callByID := make(map[string]inputItem, len(calls))
	for _, call := range calls {
		callByID[call.ID] = call
	}
	text := message.Content
	items := make([]inputItem, 0, len(order))
	for _, entry := range order {
		switch {
		case entry.Reasoning != nil:
			items = append(items, entry.Reasoning.inputItem())
		case entry.CallID != "":
			call, ok := callByID[entry.CallID]
			if !ok {
				return nil, false
			}
			delete(callByID, entry.CallID)
			items = append(items, call)
		default:
			if entry.TextBytes <= 0 || entry.TextBytes > len(text) {
				return nil, false
			}
			items = append(items, assistantTextItem(text[:entry.TextBytes], entry.Phase))
			text = text[entry.TextBytes:]
		}
	}
	return items, text == "" && len(callByID) == 0
}

func assistantTextItem(text string, phase string) inputItem {
	return inputItem{
		Type:    "message",
		Role:    "assistant",
		Phase:   phase,
		Content: []contentItem{{Type: "output_text", Text: text}},
	}
}
