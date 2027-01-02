package gemini

import (
	"encoding/json"
	"strings"
)

type generateContentRequest struct {
	SystemInstruction *geminiContent    `json:"systemInstruction,omitempty"`
	Contents          []geminiContent   `json:"contents"`
	GenerationConfig  generationConfig  `json:"generationConfig"`
	Tools             []geminiToolGroup `json:"tools,omitempty"`
}

type generationConfig struct {
	MaxOutputTokens int             `json:"maxOutputTokens,omitempty"`
	ThinkingConfig  *thinkingConfig `json:"thinkingConfig,omitempty"`
}

// thinkingConfig requests a thinking level or, for Gemini 2, a token budget. It is
// omitted (nil) for normal requests so behavior is unchanged, and one of the two is
// always set. There is no IncludeThoughts request field here; thought summaries are
// suppressed on the response side by skipping streamed parts whose part.Thought is true.
type thinkingConfig struct {
	ThinkingBudget int    `json:"thinkingBudget,omitempty"`
	ThinkingLevel  string `json:"thinkingLevel,omitempty"`
}

type geminiContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []geminiPart `json:"parts"`
}

type geminiPart struct {
	Text             string                  `json:"text,omitempty"`
	InlineData       *geminiInlineData       `json:"inlineData,omitempty"`
	FunctionCall     *geminiFunctionCall     `json:"functionCall,omitempty"`
	FunctionResponse *geminiFunctionResponse `json:"functionResponse,omitempty"`
	// ThoughtSignature replays the reasoning signature Gemini bound to a
	// functionCall, required for multi-turn function calling with thinking.
	ThoughtSignature string `json:"thoughtSignature,omitempty"`
}

type geminiInlineData struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

type geminiFunctionCall struct {
	ID   string         `json:"id,omitempty"`
	Name string         `json:"name"`
	Args map[string]any `json:"args,omitempty"`
}

type geminiFunctionResponse struct {
	ID       string                 `json:"id,omitempty"`
	Name     string                 `json:"name"`
	Response map[string]interface{} `json:"response"`
}

type geminiToolGroup struct {
	FunctionDeclarations []geminiFunctionDeclaration `json:"functionDeclarations"`
}

type geminiFunctionDeclaration struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
}

type streamPayload struct {
	Candidates     []candidate     `json:"candidates"`
	FunctionCalls  []functionCall  `json:"functionCalls"`
	PromptFeedback *promptFeedback `json:"promptFeedback"`
	UsageMetadata  *usageMetadata  `json:"usageMetadata"`
	Error          *apiError       `json:"error"`
}

type candidate struct {
	Content      *candidateContent `json:"content"`
	FinishReason string            `json:"finishReason"`
}

type candidateContent struct {
	Role  string       `json:"role"`
	Parts []streamPart `json:"parts"`
}

type streamPart struct {
	Text             string        `json:"text"`
	FunctionCall     *functionCall `json:"functionCall"`
	ThoughtSignature string        `json:"thoughtSignature"`
	Thought          bool          `json:"thought"`
}

type functionCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Args      any    `json:"args"`
	Arguments any    `json:"arguments"`
}

type promptFeedback struct {
	BlockReason        string `json:"blockReason"`
	BlockReasonMessage string `json:"blockReasonMessage"`
}

type usageMetadata struct {
	PromptTokenCount        int `json:"promptTokenCount"`
	CandidatesTokenCount    int `json:"candidatesTokenCount"`
	ThoughtsTokenCount      int `json:"thoughtsTokenCount"`
	CachedContentTokenCount int `json:"cachedContentTokenCount"`
	TotalTokenCount         int `json:"totalTokenCount"`
}

type apiError struct {
	Code    any             `json:"code"` // an HTTP status, but other vendors send a name
	Message string          `json:"message"`
	Status  string          `json:"status"`
	Details json.RawMessage `json:"details"`
}

// dailyQuotaSpent reports whether a limit per day is reached. Waiting a minute does not
// change that. A limit per minute has the same code and status, and only the quotaId
// tells them apart, for example GenerateRequestsPerDayPerProjectPerModel.
func (e *apiError) dailyQuotaSpent() bool {
	var details []struct {
		Violations []struct {
			QuotaID string `json:"quotaId"`
		} `json:"violations"`
	}
	// Details of another shape are skipped, the others are still read.
	_ = json.Unmarshal(e.Details, &details)
	for _, detail := range details {
		for _, violation := range detail.Violations {
			if strings.Contains(violation.QuotaID, "PerDay") {
				return true
			}
		}
	}
	return false
}
