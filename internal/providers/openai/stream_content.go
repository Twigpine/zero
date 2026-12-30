package openai

import "encoding/json"

// streamContent is the content of a delta: a string, or a list of chunks. Mistral's
// reasoning models send lists while they think, and one with the end of the thinking
// and the start of the answer.
type streamContent struct {
	text     string
	thinking string
}

func (content *streamContent) UnmarshalJSON(data []byte) error {
	if len(data) == 0 || data[0] != '[' {
		return json.Unmarshal(data, &content.text)
	}
	// The type comes first: only the two types read here must have the expected fields.
	var chunks []json.RawMessage
	if err := json.Unmarshal(data, &chunks); err != nil {
		return err
	}
	for _, raw := range chunks {
		var chunk struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &chunk); err != nil {
			return err
		}
		switch chunk.Type {
		case "text":
			var part struct {
				Text string `json:"text"`
			}
			if err := json.Unmarshal(raw, &part); err != nil {
				return err
			}
			content.text += part.Text
		case "thinking":
			var part struct {
				Thinking streamContent `json:"thinking"`
			}
			if err := json.Unmarshal(raw, &part); err != nil {
				return err
			}
			content.thinking += part.Thinking.text
		}
	}
	return nil
}
