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
	var chunks []struct {
		Type     string        `json:"type"`
		Text     string        `json:"text"`
		Thinking streamContent `json:"thinking"`
	}
	if err := json.Unmarshal(data, &chunks); err != nil {
		return err
	}
	for _, chunk := range chunks {
		switch chunk.Type {
		case "text":
			content.text += chunk.Text
		case "thinking":
			content.thinking += chunk.Thinking.text
		}
	}
	return nil
}
