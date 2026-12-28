package providermodeldiscovery

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/config"
	"github.com/Twigpine/zero/internal/providercatalog"
)

// discoverList asks a server that answers with list for its models.
func discoverList(t *testing.T, list string) ([]Model, error) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, list)
	}))
	defer server.Close()
	return Discover(context.Background(), config.ProviderProfile{
		Name:         "test",
		ProviderKind: config.ProviderKindOpenAICompatible,
		BaseURL:      server.URL + "/v1",
		APIKey:       "sk-live-secret",
	}, Options{HTTPClient: server.Client()})
}

// The entries have the fields that the public documentation of Hugging Face
// shows for its router.
func TestDiscoverReadsAReasoningObject(t *testing.T) {
	models, err := discoverList(t, `{"object": "list", "data": [
		{"id": "vendor/text", "object": "model", "created": 1789006678, "owned_by": "vendor",
			"architecture": {"input_modalities": ["text"], "output_modalities": ["text"]},
			"reasoning": {"mandatory": false, "default_enabled": true, "supported_efforts": ["max", "high", "low", "none"], "default_effort": "high"},
			"providers": [{"provider": "together", "provider_name": "Together", "status": "live", "context_length": 1048576,
				"pricing": {"input": 0.3, "output": 1.2, "input_cache_read": 0.006}, "is_free": false, "supports_tools": true,
				"supported_parameters": ["tools"], "uptime_last_day_percent": 99.5, "is_model_author": false}]},
		{"id": "vendor/vision", "object": "model", "created": 1789006679, "owned_by": "vendor",
			"architecture": {"input_modalities": ["text", "image"], "output_modalities": ["text"]},
			"reasoning": {"mandatory": true, "default_enabled": true, "supported_efforts": null, "default_effort": null},
			"providers": [{"provider": "novita", "status": "error"}]},
		{"id": "vendor/without", "object": "model", "created": 1789006680, "owned_by": "vendor", "providers": []}
	]}`)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	var got []string
	for _, model := range models {
		got = append(got, fmt.Sprint(model.ID, " ", model.InputModalities, " ", model.Reasoning, " ", model.ReasoningEfforts))
	}
	want := "vendor/text [text] true [max high low none] vendor/vision [text image] true [] vendor/without [] false []"
	if strings.Join(got, " ") != want {
		t.Fatalf("models = %q, want %q", strings.Join(got, " "), want)
	}
}

// The model picker and the provider setup ask for the live list and models.dev together.
func TestDiscoverCatalogListsTheLiveModelsOfHuggingFace(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api.json" {
			_, _ = io.WriteString(w, `{"huggingface": {"models": {"vendor/coder-old": {}}}}`)
			return
		}
		_, _ = io.WriteString(w, `{"data": [{"id": "vendor/coder-new", "reasoning": {"default_enabled": true, "supported_efforts": ["high"]}}]}`)
	}))
	defer server.Close()
	provider, ok := providercatalog.Get("huggingface")
	if !ok {
		t.Fatal("provider huggingface is missing from the catalog")
	}

	models, err := DiscoverCatalog(context.Background(), provider, config.ProviderProfile{
		CatalogID: "huggingface", ProviderKind: config.ProviderKindOpenAICompatible, BaseURL: server.URL + "/v1", APIKey: "key",
	}, Options{HTTPClient: server.Client(), ModelsDevURL: server.URL + "/api.json"})

	if err != nil || strings.Join(modelIDs(models), ",") != "vendor/coder-new" || !models[0].Reasoning {
		t.Fatalf("models = %+v, error: %v, want the live one", models, err)
	}
}

// longList has a little more than size bytes, in entries with a long description.
func longList(size int) (list string, count int) {
	var out strings.Builder
	out.WriteString(`{"data":[`)
	description := strings.Repeat("A long text about the model. ", 140)
	for out.Len() < size {
		if count > 0 {
			out.WriteByte(',')
		}
		fmt.Fprintf(&out, `{"id":"vendor/model-%04d","description":%q}`, count, description)
		count++
	}
	out.WriteString(`]}`)
	return out.String(), count
}

func TestDiscoverReadsALongList(t *testing.T) {
	list, count := longList(6 << 20)
	models, err := discoverList(t, list)
	if err != nil || len(models) != count {
		t.Fatalf("a list of %d models gave %d models and error: %v", count, len(models), err)
	}
}

func TestDiscoverSaysThatAListIsTooLong(t *testing.T) {
	list, _ := longList(17 << 20)
	models, err := discoverList(t, list)
	if err == nil || !strings.Contains(err.Error(), "larger than the limit of 16 MiB") {
		t.Fatalf("%d models, error: %v, want one that names the limit", len(models), err)
	}
}

func TestDiscoverKeepsTheModelsNextToAnOddEntry(t *testing.T) {
	for _, odd := range []string{`null`, `"odd"`, `{"name": "Odd"}`, `{"id": null}`, `{"id": 7}`} {
		models, err := discoverList(t, `{"data": [{"id": "a", "context_length": 1000}, `+odd+`, {"id": "b", "context_length": 2000}]}`)
		if err != nil {
			t.Errorf("%s: %v", odd, err)
			continue
		}
		if got := strings.Join(modelIDs(models), ","); got != "a,b" || models[0].ContextWindow != 1000 || models[1].ContextWindow != 2000 {
			t.Errorf("%s: models = %+v, want a and b with their windows", odd, models)
		}
	}
}

// Only the odd value is lost. The rest of the entry still counts.
func TestDiscoverKeepsTheRestOfAnOddEntry(t *testing.T) {
	const rest = `"id": "a", "description": "A", "context_length": 1000, "supported_parameters": ["tools"], "architecture": {"input_modalities": ["text", "image"]}`
	for _, odd := range []string{
		`"name": 7`,
		`"context_window": "a lot"`,
		`"context_window": 1e40`,
		`"tools": {"parallel": true}`,
		`"supported_reasoning_levels": ["high"]`,
		`"modalities": "text"`,
		`"modalities": {"input": ["text", 7, "image"]}`,
		`"reasoning": {"supported_efforts": "high"}`,
	} {
		models, err := discoverList(t, `{"data": [{`+odd+`, `+rest+`}]}`)
		if err != nil {
			t.Errorf("%s: %v", odd, err)
			continue
		}
		model := models[0]
		if got := fmt.Sprint(model.Description, " ", model.ContextWindow, " ", model.ToolCall, " ", model.InputModalities); got != "A 1000 true [text image]" {
			t.Errorf("%s: model = %q, want the rest of the entry", odd, got)
		}
	}
}

// The levels and the switch still count when something else in the object is odd.
func TestDiscoverKeepsTheRestOfAnOddReasoningObject(t *testing.T) {
	for odd, want := range map[string]string{
		`{"mandatory": "yes", "supported_efforts": ["high", "low"]}`: "true [high low]",
		`{"default_enabled": 1, "supported_efforts": ["high", 7]}`:   "true [high]",
		`{"default_enabled": true, "supported_efforts": "high"}`:     "true []",
		`{"default_enabled": false, "supported_efforts": [7, null]}`: "false []",
		`"high"`: "false []",
	} {
		models, err := discoverList(t, `{"data": [{"id": "a", "reasoning": `+odd+`}]}`)
		if err != nil {
			t.Errorf("%s: %v", odd, err)
			continue
		}
		if got := fmt.Sprint(models[0].Reasoning, " ", models[0].ReasoningEfforts); got != want {
			t.Errorf("%s gave %q, want %q", odd, got, want)
		}
	}
}

// The whole answer goes into the error, so it must not grow with the limit of a list.
func TestDiscoverKeepsTheErrorOfALongRefusalShorter(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, strings.Repeat("x", 5<<20))
	}))
	defer server.Close()
	_, err := Discover(context.Background(), config.ProviderProfile{
		ProviderKind: config.ProviderKindOpenAICompatible, BaseURL: server.URL + "/v1", APIKey: "key",
	}, Options{HTTPClient: server.Client()})
	if err == nil || !strings.Contains(err.Error(), "502 Bad Gateway: xxx") || len(err.Error()) >= 5<<20 {
		t.Fatalf("error = %.80v, want one with less than the 5 MiB of the answer", err)
	}
}

func TestDiscoverStillRefusesWhatIsNotAList(t *testing.T) {
	for answer, want := range map[string]string{
		`<html>sk-live-secret</html>`: "decode models response",
		`{"data": [{"id": "a"}`:       "decode models response",
		`["a", "b"]`:                  "decode models response",
		`{"data": "a"}`:               "no model ids",
		`{"data": [null, {"id": 7}]}`: "no model ids",
	} {
		models, err := discoverList(t, answer)
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "sk-live-secret") {
			t.Errorf("%s gave %+v and error %v, want one with %q", answer, models, err, want)
		}
	}
}

func TestDiscoverReadsMediaTypesAsModalities(t *testing.T) {
	for given, want := range map[string]string{
		`["text", "image/png", "image/jpeg"]`:          "text,image",
		`["text/plain", "image/*"]`:                    "text,image",
		`["Image/PNG", "audio/*", "video/mp4"]`:        "image,audio,video",
		`["text", "image", "pdf", "application/json"]`: "text,image,pdf,application/json",
	} {
		models, err := discoverList(t, `{"data": [
			{"id": "a", "architecture": {"input_modalities": `+given+`, "output_modalities": `+given+`}},
			{"id": "b", "modalities": {"input": `+given+`, "output": `+given+`}}]}`)
		if err != nil || strings.Join(modelIDs(models), ",") != "a,b" {
			t.Fatalf("%s: models = %+v, error: %v, want a and b", given, models, err)
		}
		for _, model := range models {
			if in, out := strings.Join(model.InputModalities, ","), strings.Join(model.OutputModalities, ","); in != want || out != want {
				t.Errorf("%s: %s gave %q and %q, want %q", model.ID, given, in, out, want)
			}
		}
	}
}
