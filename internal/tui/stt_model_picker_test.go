package tui

import (
	"slices"
	"testing"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/providermodelcatalog"
)

func TestSTTModelPickerRows(t *testing.T) {
	const (
		local     = "Local (sherpa-onnx) current · sherpa-onnx offline engine"
		notLocal  = "Local (sherpa-onnx) sherpa-onnx offline engine"
		turbo     = "whisper-large-v3-turbo "
		large     = "whisper-large-v3 "
		gptRecord = "gpt-transcribe "
	)
	for _, tc := range []struct {
		name string
		cfg  config.STTConfig
		want []string
	}{
		{"nothing saved", config.STTConfig{}, []string{local, turbo, large, gptRecord}},
		{"offered model saved", config.STTConfig{Provider: config.STTProviderOpenAI, Model: "gpt-transcribe"},
			[]string{notLocal, turbo, large, gptRecord + "current"}},
		{"older OpenAI model saved", config.STTConfig{Provider: config.STTProviderOpenAI, Model: "gpt-4o-transcribe"},
			[]string{notLocal, turbo, large, gptRecord, "gpt-4o-transcribe current"}},
		{"older Groq model saved", config.STTConfig{Provider: config.STTProviderGroq, Model: "distil-whisper-large-v3-en"},
			[]string{notLocal, turbo, large, "distil-whisper-large-v3-en current", gptRecord}},
		{"older model of an unused provider", config.STTConfig{Model: "whisper-1"}, []string{local, turbo, large, gptRecord}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := model{}
			m.dictation.cfg = tc.cfg
			var got []string
			for _, item := range m.newSTTModelPicker().items {
				got = append(got, item.Label+" "+item.Meta)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("rows = %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestSTTModelsLeaveOutLiveAudioModels(t *testing.T) {
	got := mergeSTTModels([]string{"gpt-transcribe"}, []providermodelcatalog.Model{
		{ID: "gpt-transcribe"},
		{ID: "gpt-live-transcribe"},
		{ID: "acme-live-1", InputModalities: []string{"audio"}, OutputModalities: []string{"text"}},
		{ID: "gpt-transcribe-2026-10-01"},
		{ID: "gpt-4o"},
	})
	if want := []string{"gpt-transcribe", "gpt-transcribe-2026-10-01"}; !slices.Equal(got, want) {
		t.Errorf("models = %q, want %q", got, want)
	}
}
