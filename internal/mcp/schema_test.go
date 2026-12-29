package mcp

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/Twigpine/zero/internal/tools"
)

func intPtr(value int) *int {
	return &value
}

// A property describing an array of objects must round-trip its nested element
// shape (items + nested properties + required) through both MCP directions.
func TestPropertyToMCPMapsNestedArrayAndObjectShape(t *testing.T) {
	property := tools.PropertySchema{
		Type: "array",
		Items: &tools.PropertySchema{
			Type: "object",
			Properties: map[string]tools.PropertySchema{
				"path":   {Type: "string", Description: "file path"},
				"line":   {Type: "integer", Minimum: intPtr(1)},
				"nested": {Type: "object", Properties: map[string]tools.PropertySchema{"x": {Type: "string"}}, Required: []string{"x"}},
			},
			Required: []string{"path"},
		},
	}

	out := propertyToMCP(property)
	items, ok := out["items"].(map[string]any)
	if !ok {
		t.Fatalf("items missing or wrong type: %#v", out)
	}
	if items["type"] != "object" {
		t.Fatalf("items type = %#v, want object", items["type"])
	}
	props, ok := items["properties"].(map[string]any)
	if !ok {
		t.Fatalf("items.properties missing: %#v", items)
	}
	pathProp, ok := props["path"].(map[string]any)
	if !ok || pathProp["description"] != "file path" {
		t.Fatalf("items.properties.path = %#v", props["path"])
	}
	required, ok := items["required"].([]string)
	if !ok || len(required) != 1 || required[0] != "path" {
		t.Fatalf("items.required = %#v, want [path]", items["required"])
	}
	nested, ok := props["nested"].(map[string]any)
	if !ok {
		t.Fatalf("nested property missing: %#v", props)
	}
	if _, ok := nested["properties"].(map[string]any); !ok {
		t.Fatalf("nested.properties missing: %#v", nested)
	}
	if nestedReq, ok := nested["required"].([]string); !ok || len(nestedReq) != 1 || nestedReq[0] != "x" {
		t.Fatalf("nested.required = %#v, want [x]", nested["required"])
	}
}

// readProperty reads one parameter the way the schema of a tool is read.
func readProperty(input map[string]any) tools.PropertySchema {
	return SchemaFromMCP(map[string]any{"properties": map[string]any{"value": input}}).Properties["value"]
}

// Reading must reconstruct the same nested shape propertyToMCP emits.
func TestPropertyFromMCPMapsNestedArrayAndObjectShape(t *testing.T) {
	input := map[string]any{
		"type": "array",
		"items": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path": map[string]any{"type": "string", "description": "file path"},
				"line": map[string]any{"type": "integer", "minimum": float64(1)},
			},
			"required": []any{"path"},
		},
	}

	property := readProperty(input)
	if property.Type != "array" {
		t.Fatalf("type = %q, want array", property.Type)
	}
	if property.Items == nil {
		t.Fatal("Items is nil, want reconstructed element schema")
	}
	if property.Items.Type != "object" {
		t.Fatalf("Items.Type = %q, want object", property.Items.Type)
	}
	if len(property.Items.Properties) != 2 {
		t.Fatalf("Items.Properties = %#v, want 2 entries", property.Items.Properties)
	}
	if property.Items.Properties["path"].Description != "file path" {
		t.Fatalf("Items.Properties.path = %#v", property.Items.Properties["path"])
	}
	if line := property.Items.Properties["line"]; line.Minimum == nil || *line.Minimum != 1 {
		t.Fatalf("Items.Properties.line.Minimum = %#v, want 1", line.Minimum)
	}
	if len(property.Items.Required) != 1 || property.Items.Required[0] != "path" {
		t.Fatalf("Items.Required = %#v, want [path]", property.Items.Required)
	}
}

// A full round-trip (tools -> MCP -> tools) must preserve nested object/array shape.
func TestSchemaRoundTripPreservesNestedShape(t *testing.T) {
	original := tools.PropertySchema{
		Type: "object",
		Properties: map[string]tools.PropertySchema{
			"edits": {
				Type: "array",
				Items: &tools.PropertySchema{
					Type:       "object",
					Properties: map[string]tools.PropertySchema{"old": {Type: "string"}, "new": {Type: "string"}},
					Required:   []string{"old", "new"},
				},
			},
		},
		Required: []string{"edits"},
	}

	round := readProperty(propertyToMCP(original))
	if !reflect.DeepEqual(round, original) {
		t.Fatalf("round-trip mismatch:\n got = %#v\nwant = %#v", round, original)
	}
}

// parametersOf returns the parameters the model is shown for an input schema.
func parametersOf(t *testing.T, schema string) string {
	t.Helper()
	var input map[string]any
	if err := json.Unmarshal([]byte(schema), &input); err != nil {
		t.Fatal(err)
	}
	shown, err := json.Marshal(SchemaFromMCP(input).Properties)
	if err != nil {
		t.Fatal(err)
	}
	return string(shown)
}

func TestSchemaFromMCPShowsTheRealParameters(t *testing.T) {
	const defs = `,"$defs":{
		"State":{"enum":["open","closed"],"title":"State","type":"string"},
		"Label":{"description":"A label of an issue.","properties":{"name":{"type":"string"}},"required":["name"],"title":"Label","type":"object"},
		"User":{"properties":{"id":{"type":"integer"}},"type":"object"},
		"Search":{"properties":{
			"query":{"type":"string"},
			"state":{"anyOf":[{"$ref":"#/$defs/State"},{"type":"null"}],"default":null},
			"labels":{"items":{"$ref":"#/$defs/Label"},"type":"array"}},"required":["query"],"type":"object"},
		"Pair":{"anyOf":[{"type":"string"},{"type":"number"}]},
		"Pairs":{"anyOf":[{"$ref":"#/$defs/Pair","anyOf":[{"type":"number"}]},{"$ref":"#/$defs/Pair"}]},
		"Lists":{"properties":{"a":{"type":"array"}},"type":"object"},
		"Order":{"enum":["asc","desc"],"type":"string"},
		"Mixed":{"type":["integer","string"],"enum":["auto"]},
		"Loose":{"properties":{"a":true,"b":{"type":"string"}},"required":["a","b"]},
		"Null":{"enum":[null]},
		"Nothing":{"$ref":"#/$defs/Null"},
		"Loop":{"$ref":"#/$defs/Loop"},
		"Count":{"$ref":"#/$defs/Number"},
		"Number":{"type":"integer"},
		"Text":{"$ref":"#/$defs/Number","type":"string"},
		"Point":{"properties":{"at":{"type":"array","prefixItems":[{"type":"integer"},{"type":"integer"}]}},"type":"object"},
		"a/b c":{"type":"boolean"}}}`
	const label = `"properties":{"name":{"type":"string"}},"required":["name"]`

	for _, test := range []struct{ name, parameter, want string }{
		{"optional number", `{"anyOf":[{"type":"integer","minimum":1},{"type":"null"}],"default":10,"description":"How many"}`,
			`{"type":"integer","description":"How many","default":10,"minimum":1}`},
		{"optional list, null first", `{"anyOf":[{"type":"null"},{"items":{"type":"string"},"type":"array"}]}`,
			`{"type":"array","items":{"type":"string"}}`},
		{"optional object", `{"oneOf":[{"additionalProperties":true,"type":"object"},{"type":"null"}]}`, `{"type":"object"}`},
		{"allowed values", `{"$ref":"#/$defs/State","default":"open"}`, `{"type":"string","enum":["open","closed"],"default":"open"}`},
		{"one parameter for everything", `{"$ref":"#/$defs/Search"}`,
			`{"type":"object","properties":{` +
				`"labels":{"type":"array","items":{"type":"object","description":"A label of an issue.",` + label + `}},` +
				`"query":{"type":"string"},"state":{"type":"string","enum":["open","closed"]}},"required":["query"]}`},
		{"description of its own", `{"$ref":"#/$defs/Label","description":"The new label"}`,
			`{"type":"object","description":"The new label",` + label + `}`},
		{"empty description", `{"$ref":"#/$defs/Label","description":""}`,
			`{"type":"object","description":"A label of an issue.",` + label + `}`},
		{"wrapped reference", `{"allOf":[{"$ref":"#/$defs/State"}],"description":"Filter"}`,
			`{"type":"string","description":"Filter","enum":["open","closed"]}`},
		{"required fields of both", `{"type":"object","required":["kind"],"oneOf":[{"properties":{"kind":{"type":"string"},"x":{"type":"integer"}},"required":["x"]},{"$ref":"#/$defs/User"}]}`,
			`{"type":"object","description":"(also accepts object User)","properties":{"kind":{"type":"string"},"x":{"type":"integer"}},"required":["x","kind"]}`},

		{"several types", `{"type":["null","integer","string"],"description":"Id"}`,
			`{"type":"integer","description":"Id (also accepts string)"}`},
		{"several alternatives", `{"anyOf":[{"type":"string"},{"type":"integer"},{"items":{"$ref":"#/$defs/Label"},"type":"array"},{"type":"integer"}]}`,
			`{"type":"string","description":"(also accepts integer, array of object Label)"}`},
		{"several objects", `{"oneOf":[{"$ref":"#/$defs/Label"},{"$ref":"#/$defs/User"}]}`,
			`{"type":"object","description":"A label of an issue. (also accepts object User)",` + label + `}`},
		{"object that is one of several", `{"type":"object","oneOf":[{"$ref":"#/$defs/User"},{"$ref":"#/$defs/Label"}]}`,
			`{"type":"object","description":"(also accepts object Label)","properties":{"id":{"type":"integer"}}}`},
		{"allowed values beside a nested choice", `{"anyOf":[{"$ref":"#/$defs/State"},{"$ref":"#/$defs/Pair"}]}`,
			`{"type":"string","description":"(also accepts string or number Pair)"}`},
		{"allowed values twice", `{"anyOf":[{"$ref":"#/$defs/Order"},{"enum":["none","asc"],"type":"string"}]}`,
			`{"type":"string","enum":["asc","desc","none"]}`},
		{"allowed values beside a number", `{"anyOf":[{"$ref":"#/$defs/Order"},{"type":"integer"}]}`,
			`{"type":"string","description":"(also accepts integer)","enum":["asc","desc"]}`},
		{"two ranges", `{"anyOf":[{"type":"integer","minimum":1,"maximum":5},{"type":"integer","minimum":10,"maximum":50}]}`, `{"type":"integer"}`},
		{"range beside any number", `{"anyOf":[{"type":"integer","minimum":1},{"type":"number"}]}`,
			`{"type":"integer","description":"(also accepts number)"}`},
		{"range beside a string", `{"anyOf":[{"type":"integer","minimum":1},{"type":"string"}]}`,
			`{"type":"integer","description":"(also accepts string)","minimum":1}`},
		{"range of the parameter", `{"minimum":0,"anyOf":[{"type":"integer","minimum":1},{"type":"integer"}]}`, `{"type":"integer","minimum":0}`},
		{"range too large for an int", `{"anyOf":[{"type":"integer","minimum":-1e300,"maximum":9223372036854775807},{"type":"null"}]}`, `{"type":"integer"}`},
		{"allowed values beside allowed numbers", `{"anyOf":[{"$ref":"#/$defs/Order"},{"enum":[1,2]}]}`,
			`{"type":"string","description":"(also accepts integer)","enum":["asc","desc"]}`},
		{"allowed values beside a reference to a reference to a number", `{"anyOf":[{"$ref":"#/$defs/Order"},{"$ref":"#/$defs/Count"}]}`,
			`{"type":"string","description":"(also accepts integer Count)","enum":["asc","desc"]}`},
		{"allowed values beside a type that replaces another", `{"anyOf":[{"$ref":"#/$defs/Order"},{"$ref":"#/$defs/Text"}]}`,
			`{"type":"string","description":"(also accepts string Text)"}`},
		{"allowed values beside a list without a string", `{"anyOf":[{"$ref":"#/$defs/Order"},{"type":["string","integer"],"enum":[1,2]}]}`,
			`{"type":"string","description":"(also accepts string or integer)","enum":["asc","desc"]}`},
		{"allowed values beside fields without a type", `{"anyOf":[{"$ref":"#/$defs/Order"},{"properties":{"x":{"type":"integer"}}}]}`,
			`{"type":"string","description":"(also accepts object {x})"}`},
		{"allowed values beside an object", `{"anyOf":[{"$ref":"#/$defs/Order"},{"type":"object","properties":{"x":{"type":"integer"}}}]}`,
			`{"type":"string","description":"(also accepts object {x})","enum":["asc","desc"]}`},
		{"range beside entries without a type", `{"anyOf":[{"type":"integer","minimum":5},{"items":{"type":"integer"}}]}`,
			`{"type":"integer","description":"(also accepts array of integer)"}`},
		{"allowed values beside anything", `{"anyOf":[{"$ref":"#/$defs/Order"},true]}`, `{"type":"string"}`},
		{"anything before allowed values", `{"oneOf":[true,{"$ref":"#/$defs/Order"}]}`, `{"type":"string"}`},
		{"allowed values beside nothing", `{"anyOf":[false,{"$ref":"#/$defs/Order"},{"not":true}]}`, `{"type":"string","enum":["asc","desc"]}`},
		{"fields after a description", `{"anyOf":[{"title":"Any"},{"type":"object","properties":{"x":{"type":"integer"}}}]}`,
			`{"type":"object","properties":{"x":{"type":"integer"}}}`},
		{"allowed numbers beside any number", `{"anyOf":[{"enum":[1,2]},{"type":"integer"}]}`, `{"type":"integer"}`},
		{"allowed values with spaces", `{"anyOf":[{"enum":[",","\t"," | "],"type":"string"},{"enum":["| "],"type":"string"}]}`,
			`{"type":"string","enum":[",","\t"," | ","| "]}`},
		{"empty allowed value", `{"anyOf":[{"enum":["","asc"],"type":"string"},{"type":"null"}]}`, `{"type":"string"}`},
		{"empty allowed value of another alternative", `{"anyOf":[{"$ref":"#/$defs/Order"},{"enum":[""],"type":"string"}]}`, `{"type":"string"}`},
		{"null as an allowed value", `{"oneOf":[{"$ref":"#/$defs/Null"},{"$ref":"#/$defs/State"}]}`, `{"type":"string","enum":["open","closed"]}`},
		{"alternative without a value", `{"anyOf":[{"not":true},{"const":null},{"anyOf":[{"not":{}},{"type":"number"}]},{"type":"null"}]}`, `{"type":"number"}`},
		{"reference to a reference to null", `{"anyOf":[{"$ref":"#/$defs/Nothing"},{"type":"integer"}]}`, `{"type":"integer"}`},
		{"nested choice of null", `{"anyOf":[{"oneOf":[{"$ref":"#/$defs/Nothing"},{"type":"null"},false]},{"type":"integer"}]}`, `{"type":"integer"}`},
		{"wrapped null", `{"anyOf":[{"allOf":[{"type":"null"}]},{"allOf":[{"type":"string"},false]},{"type":"integer"}]}`, `{"type":"integer"}`},
		{"wrapped reference to null", `{"anyOf":[{"allOf":[{"title":"Nothing"},{"$ref":"#/$defs/Nothing"}]},{"type":"integer"}]}`, `{"type":"integer"}`},
		{"wrapped choice with null", `{"anyOf":[{"allOf":[{"anyOf":[{"type":"null"},{"type":"string"}]}]},{"type":"integer"}]}`,
			`{"type":"string","description":"(also accepts integer)"}`},
		{"reference to itself", `{"anyOf":[{"$ref":"#/$defs/Loop"},{"type":"integer"}]}`, `{"type":"string","description":"(also accepts integer)"}`},
		{"null before the type of a choice", `{"type":["null","object"],"anyOf":[{"properties":{"id":{"type":"integer"}}}]}`,
			`{"type":"object","properties":{"id":{"type":"integer"}}}`},
		{"choice that restricts null", `{"type":"null","anyOf":[{"$ref":"#/$defs/User"}]}`, `{"type":"null"}`},
		{"list item without a value", `{"items":{"anyOf":[{"not":{}},{"$ref":"#/$defs/User"}]},"type":"array"}`,
			`{"type":"array","items":{"type":"object","properties":{"id":{"type":"integer"}}}}`},

		{"objects without a name", `{"type":"object","oneOf":[{"properties":{"path":{"type":"string"}},"required":["path"]},{"properties":{"as":{},"url":{}},"required":["url"]}]}`,
			`{"type":"object","description":"(also accepts object {url, as})","properties":{"path":{"type":"string"}},"required":["path"]}`},
		{"list of objects without a name", `{"items":{"anyOf":[{"properties":{"a":{"type":"string"}}},{"properties":{"b":{},"` + strings.Repeat("c", 60) + `":{}}}]},"type":"array"}`,
			`{"type":"array","items":{"type":"object","description":"(also accepts object {b, ...})","properties":{"a":{"type":"string"}}}}`},
		{"object or any object", `{"anyOf":[{"$ref":"#/$defs/User"},{"additionalProperties":true,"type":"object"}]}`,
			`{"type":"object","description":"(also accepts any object)","properties":{"id":{"type":"integer"}}}`},
		{"lists of lists", `{"anyOf":[{"type":"string"},{"type":"array","items":{"type":"array","items":{"properties":{"x":{}}}}}]}`,
			`{"type":"string","description":"(also accepts array of array of object {x})"}`},
		{"choice inside a choice", `{"anyOf":[{"type":"string"},{"oneOf":[{"$ref":"#/$defs/Label"},{"type":"string"},{"allOf":[{"$ref":"#/$defs/User"}]}]}]}`,
			`{"type":"string","description":"(also accepts object Label, object User)"}`},
		{"list of a choice", `{"anyOf":[{"type":"string"},{"type":"array","items":{"anyOf":[{"$ref":"#/$defs/Label"},{"type":"integer"}]}}]}`,
			`{"type":"string","description":"(also accepts array of object or integer)"}`},
		{"restricted reference before the whole one", `{"anyOf":[{"type":"boolean"},{"$ref":"#/$defs/Pair","anyOf":[{"type":"number"}]},{"$ref":"#/$defs/Pair"}]}`,
			`{"type":"boolean","description":"(also accepts number Pair, string or number Pair)"}`},
		{"restricted reference after the whole one", `{"anyOf":[{"type":"boolean"},{"$ref":"#/$defs/Pair"},{"$ref":"#/$defs/Pair","anyOf":[{"type":"number"}]}]}`,
			`{"type":"boolean","description":"(also accepts string or number Pair, number Pair)"}`},
		{"restricted reference inside another one", `{"anyOf":[{"type":"boolean"},{"$ref":"#/$defs/Pairs"}]}`,
			`{"type":"boolean","description":"(also accepts number or string Pairs)"}`},
		{"reference restricted to null", `{"anyOf":[{"type":"boolean"},{"$ref":"#/$defs/Pair","enum":[null]}]}`, `{"type":"boolean"}`},
		{"reference restricted to null before the whole one", `{"anyOf":[{"$ref":"#/$defs/Order","enum":[null]},{"$ref":"#/$defs/Order"},{"type":"integer"}]}`,
			`{"type":"string","description":"(also accepts integer)","enum":["asc","desc"]}`},

		// Some providers refuse a schema whose keywords do not fit its type.
		{"allowed values of another type", `{"$ref":"#/$defs/Mixed"}`, `{"type":"integer","description":"(also accepts string)"}`},
		{"required field that is not shown", `{"$ref":"#/$defs/Loose"}`,
			`{"type":"object","properties":{"b":{"type":"string"}},"required":["b"]}`},
		{"default of another type", `{"anyOf":[{"type":"integer"},{"type":"string"}],"default":"auto"}`, `{"type":"integer","description":"(also accepts string)"}`},
		{"fraction as default of an integer", `{"anyOf":[{"type":"integer"},{"type":"null"}],"default":1.5}`, `{"type":"integer"}`},
		{"whole number as default of a number", `{"anyOf":[{"type":"number"},{"type":"null"}],"default":2}`, `{"type":"number","default":2}`},
		{"list as default", `{"anyOf":[{"type":"array","items":{"type":"string"}},{"type":"null"}],"default":["a"]}`,
			`{"type":"array","default":["a"],"items":{"type":"string"}}`},
		{"tuple", `{"$ref":"#/$defs/Point"}`,
			`{"type":"object","properties":{"at":{"type":"array","items":{"type":"integer"}}}}`},
		{"tuple of two types", `{"anyOf":[{"type":"array","items":[{"type":"number","minimum":0},{"type":"number"},{"type":"string"}]},{"type":"null"}]}`,
			`{"type":"array","items":{"type":"number","description":"(also accepts string)"}}`},
		{"tuple with more entries", `{"anyOf":[{"type":"array","prefixItems":[{"type":"integer"}],"items":{"type":"string"}},{"type":"null"}]}`,
			`{"type":"array","items":{"type":"integer","description":"(also accepts string)"}}`},
		{"tuple without more entries", `{"anyOf":[{"type":"array","prefixItems":[{"type":"integer"}],"items":false},{"type":"null"}]}`,
			`{"type":"array","items":{"type":"integer"}}`},
		{"list without items", `{"anyOf":[{"type":"array"},{"type":"null"}]}`, `{"type":"array","items":{"type":"string"}}`},
		{"list without items in an object", `{"$ref":"#/$defs/Lists"}`,
			`{"type":"object","properties":{"a":{"type":"array","items":{"type":"string"}}}}`},
		{"list without items in an optional object", `{"anyOf":[{"properties":{"a":{"type":"array"}},"type":"object"},{"type":"null"}]}`,
			`{"type":"object","properties":{"a":{"type":"array","items":{"type":"string"}}}}`},

		{"escaped reference", `{"$ref":"#/$defs/a~1b%20c"}`, `{"type":"boolean"}`},
		{"reference into a list", `{"$ref":"#/$defs/Pair/anyOf/1"}`, `{"type":"number"}`},

		// Shown as before.
		{"one type and null", `{"type":["string","null"],"description":"Name"}`, `{"type":"string","description":"Name"}`},
		{"plain list without items", `{"type":["array","null"]}`, `{"type":"array"}`},
		{"plain tuple", `{"type":"array","prefixItems":[{"type":"integer"}]}`, `{"type":"array"}`},
		{"plain tuple with more entries", `{"type":"array","prefixItems":[{"type":"integer"}],"items":{"type":"string"}}`,
			`{"type":"array","items":{"type":"string"}}`},
		{"plain allowed values with spaces", `{"type":"string","enum":[""," a"]}`, `{"type":"string","enum":["a"]}`},
		{"only null", `{"type":"null"}`, `{"type":"null"}`},
		{"anything", `{"anyOf":[{},{"type":"null"}],"title":"P"}`, `{"type":"string"}`},
		{"missing target", `{"$ref":"#/$defs/Missing","description":"Who"}`, `{"type":"string","description":"Who"}`},
		{"target in another file", `{"$ref":"other.json#/$defs/Label"}`, `{"type":"string"}`},
		{"named target", `{"$ref":"#label"}`, `{"type":"string"}`},
		{"list index out of range", `{"$ref":"#/$defs/Pair/anyOf/2"}`, `{"type":"string"}`},
		{"restriction of a string", `{"type":"string","anyOf":[{"enum":["a"]},{"pattern":"^b"}]}`, `{"type":"string"}`},
		{"restriction of an object", `{"type":"object","properties":{"a":{"type":"string"}},"anyOf":[{"required":["a"]},{"required":["b"]}]}`,
			`{"type":"object","properties":{"a":{"type":"string"}}}`},
		{"allowed values beside any string", `{"anyOf":[{"enum":["small","large"],"type":"string"},{"type":"string"}],"description":"Size"}`,
			`{"type":"string","description":"Size"}`},
		{"referenced values beside any string", `{"anyOf":[{"$ref":"#/$defs/State"},{"type":"string"},{"type":"null"}]}`, `{"type":"string"}`},
		{"object that needs one of two fields", `{"type":"object","additionalProperties":true,"anyOf":[{"required":["a"]},{"required":["b"]}]}`, `{"type":"object"}`},
		{"object that needs one of two fields, with types", `{"type":"object","anyOf":[{"type":"object","required":["a"]},{"type":"object","required":["b"]}]}`, `{"type":"object"}`},
		{"plain form that does not fit together", `{"type":"integer","enum":["1"]}`, `{"type":"integer","enum":["1"]}`},
		{"restriction without a type", `{"properties":{"a":{"type":"string"}},"oneOf":[{"required":["a"]},{"required":["b"]}]}`,
			`{"type":"string","properties":{"a":{"type":"string"}}}`},
		{"several parts", `{"allOf":[{"$ref":"#/$defs/Label"},{"$ref":"#/$defs/User"}]}`, `{"type":"string"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			shown := parametersOf(t, `{"type":"object","properties":{"p":`+test.parameter+`}`+defs)
			if want := `{"p":` + test.want + `}`; shown != want {
				t.Fatalf("the model is shown\n %s\nwant\n %s", shown, want)
			}
		})
	}
}

func TestSchemaFromMCPShowsOnlyTheTypeOfAnOversizedReference(t *testing.T) {
	shown := parametersOf(t, `{"properties":{"p":{"$ref":"#/$defs/Big","description":"Report"}},"$defs":{"Big":{"type":"object","properties":{"a":{"type":"string","description":"`+
		strings.Repeat("x", 40_000)+`"}}}}}`)
	if want := `{"p":{"type":"object","description":"Report"}}`; shown != want {
		t.Fatalf("the model is shown %.200s, want %s", shown, want)
	}

	shown = parametersOf(t, `{"properties":{"p":{"type":"array","items":{"$ref":"#/$defs/Block"}}},"$defs":{"Text":{"type":"object"},"Block":{"anyOf":[{"$ref":"#/$defs/Text"},{"type":"object","description":"`+
		strings.Repeat("x", 40_000)+`"}]}}}`)
	if want := `{"p":{"type":"array","items":{"type":"object"}}}`; shown != want {
		t.Fatalf("the model is shown %.200s, want %s", shown, want)
	}

	// What stands beside the reference still counts.
	shown = parametersOf(t, `{"properties":{"p":{"$ref":"#/$defs/Either","anyOf":[{"type":"integer"}]}},"$defs":{"Either":{"anyOf":[{"type":"string","description":"`+
		strings.Repeat("x", 40_000)+`"},{"type":"integer"}]}}}`)
	if want := `{"p":{"type":"integer"}}`; shown != want {
		t.Fatalf("the model is shown %.200s, want %s", shown, want)
	}
}

func TestSchemaFromMCPEndsForASchemaThatRefersToItself(t *testing.T) {
	for name, test := range map[string]struct{ schema, want string }{
		"tree": {`{"properties":{"root":{"$ref":"#/$defs/Node"}},"$defs":{"Node":{"type":"object","properties":{
			"name":{"type":"string"},"next":{"anyOf":[{"$ref":"#/$defs/Node"},{"type":"null"}]},"children":{"type":"array","items":{"$ref":"#/$defs/Node"}}}}}}`,
			`{"root":{"type":"object","properties":{"children":{"type":"array","items":{"type":"object"}},"name":{"type":"string"},"next":{"type":"object"}}}}`},
		"reference to a reference": {`{"properties":{"p":{"$ref":"#/$defs/A"}},"$defs":{"A":{"$ref":"#/$defs/B"},"B":{"$ref":"#/$defs/A"}}}`,
			`{"p":{"type":"string"}}`},
		"list of itself": {`{"properties":{"p":{"$ref":"#/$defs/A"}},"$defs":{"A":{"type":"array","items":{"$ref":"#/$defs/A"}}}}`,
			`{"p":{"type":"array","items":{"type":"array","items":{"type":"string"}}}}`},
		"whole schema": {`{"type":"object","properties":{"p":{"$ref":"#"}}}`, `{"p":{"type":"object","properties":{"p":{"type":"object"}}}}`},
		"tree with several kinds of nodes": {`{"properties":{"p":{"$ref":"#/$defs/Expr"}},"$defs":{"Expr":{"anyOf":[{"$ref":"#/$defs/Not"},{"$ref":"#/$defs/Leaf"}]},
			"Not":{"type":"object","properties":{"of":{"$ref":"#/$defs/Expr"}}},"Leaf":{"type":"string"}}}`,
			`{"p":{"type":"object","description":"(also accepts string Leaf)","properties":{"of":{"type":"object","description":"(also accepts string)"}}}}`},
		"tree behind another name": {`{"properties":{"p":{"$ref":"#/$defs/Alias"}},"$defs":{"Alias":{"$ref":"#/$defs/Node"},"Node":{"type":"object","properties":{"child":{"$ref":"#/$defs/Alias"}}}}}`,
			`{"p":{"type":"object","properties":{"child":{"type":"object"}}}}`},
		"parameter that refers to itself": {`{"properties":{"p":{"anyOf":[{"type":"object","properties":{"and":{"type":"array","items":{"$ref":"#/properties/p"}}}},{"type":"null"}]}}}`,
			`{"p":{"type":"object","properties":{"and":{"type":"array","items":{"type":"object","properties":{"and":{"type":"array","items":{"type":"object"}}}}}}}}`},
		"choice of itself": {`{"properties":{"p":{"$ref":"#/$defs/A"}},"$defs":{"A":{"anyOf":[{"$ref":"#/$defs/B"},{"$ref":"#/$defs/A"}]},"B":{"anyOf":[{"$ref":"#/$defs/A"},{"type":"integer"}]}}}`,
			`{"p":{"type":"integer","description":"(also accepts integer A)"}}`},
		"alternatives that refer to each other": {`{"properties":{"p":{"anyOf":[{"type":"string"},{"$ref":"#/$defs/A"},{"$ref":"#/$defs/B"}]}},
			"$defs":{"A":{"anyOf":[{"$ref":"#/$defs/B"},{"type":"boolean"}]},"B":{"anyOf":[{"$ref":"#/$defs/A"},{"type":"integer"}]}}}`,
			`{"p":{"type":"string","description":"(also accepts integer or boolean A, boolean or integer B)"}}`},
		"null that leads back to itself": {`{"properties":{"p":{"anyOf":[{"$ref":"#/$defs/A"},{"type":"integer"}]},"q":{"anyOf":[{"$ref":"#/$defs/B"},{"type":"integer"}]}},
			"$defs":{"A":{"type":"null","anyOf":[{"$ref":"#/$defs/B"}]},"B":{"anyOf":[{"$ref":"#/$defs/A"}]}}}`,
			`{"p":{"type":"integer"},"q":{"type":"integer"}}`},
	} {
		// Parameters are read in the order of a map, which must not show.
		for range 20 {
			if shown := parametersOf(t, test.schema); shown != test.want {
				t.Errorf("%s: the model is shown\n %s\nwant\n %s", name, shown, test.want)
				break
			}
		}
	}
}

// The references of a tool may add 32 KiB. What is too much for that must not
// take the fields from the parameters beside it.
func TestSchemaFromMCPLimitsEachParameterForItself(t *testing.T) {
	const small = `"State":{"type":"string","enum":["open","closed"]}`
	const smallShown = `{"type":"string","enum":["open","closed"]}`
	object := func(size int) string {
		return `{"type":"object","properties":{"a":{"type":"string","description":"` + strings.Repeat("x", size) + `"}}}`
	}

	for name, test := range map[string]struct{ schema, want string }{
		"definition above the limit": {`{"properties":{"big":{"$ref":"#/$defs/Big"},"state":{"$ref":"#/$defs/State"}},"$defs":{"Big":` + object(33_000) + `,` + small + `}}`,
			`{"big":{"type":"object"},"state":` + smallShown + `}`},
		"in an object": {`{"properties":{"p":{"$ref":"#/$defs/All"}},"$defs":{"All":{"type":"object","properties":{"big":{"$ref":"#/$defs/Big"},"state":{"$ref":"#/$defs/State"}}},"Big":` + object(33_000) + `,` + small + `}}`,
			`{"p":{"type":"object","properties":{"big":{"type":"object"},"state":` + smallShown + `}}}`},
		"two that fit only alone": {`{"properties":{"a":{"$ref":"#/$defs/Big"},"b":{"$ref":"#/$defs/Big"},"state":{"$ref":"#/$defs/State"}},"$defs":{"Big":` + object(20_000) + `,` + small + `}}`,
			`{"a":{"type":"object"},"b":` + object(20_000) + `,"state":` + smallShown + `}`},
	} {
		if shown := parametersOf(t, test.schema); shown != test.want {
			t.Errorf("%s: the model is shown\n %.300s\nwant\n %.300s", name, shown, test.want)
		}
	}

	var parameters []string
	for number := range 40 {
		parameters = append(parameters, fmt.Sprintf(`"p%02d":{"$ref":"#/$defs/Part"}`, number))
	}
	schema := `{"properties":{` + strings.Join(parameters, ",") + `},"$defs":{"Part":` + object(850) + `}}`
	shown := parametersOf(t, schema)
	if fields := strings.Count(shown, `"properties"`); fields < 30 || fields == 40 {
		t.Errorf("%d of 40 parameters have their fields, want as many as fit", fields)
	}
	for range 5 {
		if parametersOf(t, schema) != shown {
			t.Fatal("the same schema is shown in different ways")
		}
	}
}

// Every level refers to the next one six times, so 20 levels would be far more
// than fits in memory. The small parameter beside it must still be complete.
func TestSchemaFromMCPLimitsReferencesThatMultiply(t *testing.T) {
	var defs strings.Builder
	for level := range 20 {
		fmt.Fprintf(&defs, `"L%d":{"type":"object","properties":{`, level)
		for field := range 6 {
			fmt.Fprintf(&defs, `"f%d":{"$ref":"#/$defs/L%d"},`, field, level+1)
		}
		defs.WriteString(`"end":{"type":"integer"}}},`)
	}
	schema := `{"properties":{"big":{"$ref":"#/$defs/L0"},"state":{"$ref":"#/$defs/State"}},"$defs":{` + defs.String() +
		`"L20":{"type":"object"},"State":{"type":"string","enum":["open","closed"]}}}`

	shown := parametersOf(t, schema)
	if len(shown) < 1000 || len(shown) > 100_000 {
		t.Fatalf("the model is shown %d bytes", len(shown))
	}
	if !strings.HasSuffix(shown, `"state":{"type":"string","enum":["open","closed"]}}`) {
		t.Fatalf("the small parameter lost its values: %s", shown[len(shown)-200:])
	}
	for range 5 {
		if parametersOf(t, schema) != shown {
			t.Fatal("the same schema is shown in different ways")
		}
	}
}
