package gemini

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/agent"
	"github.com/Twigpine/zero/internal/tools"
	"github.com/Twigpine/zero/internal/zeroruntime"
)

// Gemini often sends calls without an id. An id that comes back in a later turn gives
// one call the result of another, for example in an editor or in a compacted history.
func TestToolCallsWithoutIDGetDifferentIDsInEveryTurn(t *testing.T) {
	workspace := t.TempDir()
	provider := newTestProvider(t, func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Contents []struct {
				Parts []struct {
					FunctionResponse *struct{} `json:"functionResponse"`
				} `json:"parts"`
			} `json:"contents"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		answered := 0
		for _, content := range request.Contents {
			for _, part := range content.Parts {
				if part.FunctionResponse != nil {
					answered++
				}
			}
		}
		list := `{"functionCall":{"name":"list_directory","args":{"path":"."}}}`
		parts := `{"text":"done"}`
		if answered < 4 {
			parts = list + `,` + list
		}
		writeSSE(w, `{"candidates":[{"content":{"parts":[`+parts+`]},"finishReason":"STOP"}]}`)
	})
	registry := tools.NewRegistry()
	for _, tool := range tools.CoreReadOnlyToolsScoped(workspace, nil) {
		registry.Register(tool)
	}
	result, err := agent.Run(t.Context(), "look", provider, agent.Options{
		Registry: registry, Cwd: workspace, PermissionMode: agent.PermissionModeFullAuto, MaxTurns: 5,
	})
	if err != nil || strings.TrimSpace(result.FinalAnswer) != "done" {
		t.Fatalf("answer %q, error %v", result.FinalAnswer, err)
	}
	calls := map[string]bool{}
	for _, message := range result.Messages {
		for _, call := range message.ToolCalls {
			// Nine letters and digits are what every provider takes after a switch.
			if calls[call.ID] || !regexp.MustCompile(`^[a-zA-Z0-9]{9}$`).MatchString(call.ID) {
				t.Errorf("call id %q came before or is not nine letters and digits", call.ID)
			}
			calls[call.ID] = true
		}
		if message.Role == zeroruntime.MessageRoleTool && !calls[message.ToolCallID] {
			t.Errorf("result for unknown call %q", message.ToolCallID)
		}
	}
	if len(result.Messages) == 0 || len(calls) != 4 {
		t.Errorf("%d different ids for 4 calls", len(calls))
	}
}
