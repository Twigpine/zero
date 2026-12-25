package mcp

import (
	"cmp"
	"encoding/json"
	"maps"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/Twigpine/zero/internal/tools"
)

const (
	// maxRefDepth is how many references and choices may be nested before
	// further references are not followed.
	maxRefDepth = 16
	// maxRefBytes is how much schema the references of one tool may add.
	maxRefBytes = 32 << 10
	// maxFieldBytes is how long the list of fields in the name of an object gets.
	maxFieldBytes = 60
	// maxNamedLists is how many lists inside each other a name looks into.
	maxNamedLists = 3
)

func SchemaFromMCP(input map[string]any) tools.Schema {
	schema := tools.Schema{
		Type:                 firstString(input["type"], "object"),
		AdditionalProperties: boolValue(input["additionalProperties"], false),
	}

	schema.Required = append(schema.Required, stringSlice(input["required"])...)

	reader := schemaReader{root: input, sizes: map[string]int{}, found: map[string][]string{}, empty: map[string]bool{}}
	parameters := map[string]map[string]any{}
	costs := map[string]int{}
	properties, _ := input["properties"].(map[string]any)
	for name, raw := range properties {
		if parameter, ok := raw.(map[string]any); ok {
			parameters[name] = parameter
			_, costs[name] = reader.parameter(parameter, maxRefDepth, maxRefBytes)
		}
	}
	if len(parameters) == 0 {
		return schema
	}

	// Parameters that need little come first, so a large one gets only what the
	// others leave. It is followed less deep until it fits: a limit that stops in
	// the middle would depend on the order of a map.
	names := slices.SortedFunc(maps.Keys(costs), func(a, b string) int {
		return cmp.Or(cmp.Compare(costs[a], costs[b]), cmp.Compare(a, b))
	})
	schema.Properties = make(map[string]tools.PropertySchema, len(names))
	left := maxRefBytes
	for index, name := range names {
		share := left / (len(names) - index)
		property, cost := reader.parameter(parameters[name], maxRefDepth, share)
		for depth := maxRefDepth - 1; cost > share; depth-- {
			property, cost = reader.parameter(parameters[name], depth, share)
		}
		schema.Properties[name] = property
		left -= cost
	}
	return schema
}

// schemaReader reads the parameters of one tool. References are looked up in root.
type schemaReader struct {
	root  map[string]any
	sizes map[string]int      // bytes of the targets seen so far, by reference
	found map[string][]string // types of the references seen so far, by refKey
	empty map[string]bool     // whether the targets seen so far allow no value but null, by reference
	depth int
	left  int // bytes that references may still add, negative once it was too much
}

// parameter reads one parameter and returns how many bytes its references add,
// or limit+1 when that is more than limit. Depth 0 follows none and adds nothing.
func (reader *schemaReader) parameter(declared map[string]any, depth, limit int) (tools.PropertySchema, int) {
	reader.depth, reader.left = depth, limit
	property := reader.property(declared, nil)
	return property, min(limit-reader.left, limit+1)
}

func SchemaToMCP(schema tools.Schema) map[string]any {
	schemaType := strings.TrimSpace(schema.Type)
	if schemaType == "" {
		schemaType = "object"
	}
	output := map[string]any{
		"type":                 schemaType,
		"additionalProperties": schema.AdditionalProperties,
	}
	if len(schema.Required) > 0 {
		output["required"] = append([]string{}, schema.Required...)
	}
	if len(schema.Properties) > 0 {
		properties := make(map[string]any, len(schema.Properties))
		for name, property := range schema.Properties {
			properties[name] = propertyToMCP(property)
		}
		output["properties"] = properties
	}
	return output
}

func propertyToMCP(property tools.PropertySchema) map[string]any {
	propertyType := strings.TrimSpace(property.Type)
	if propertyType == "" {
		propertyType = "string"
	}
	output := map[string]any{"type": propertyType}
	if property.Description != "" {
		output["description"] = property.Description
	}
	if len(property.Enum) > 0 {
		output["enum"] = append([]string{}, property.Enum...)
	}
	if property.Default != nil {
		output["default"] = property.Default
	}
	if property.Minimum != nil {
		output["minimum"] = *property.Minimum
	}
	if property.Maximum != nil {
		output["maximum"] = *property.Maximum
	}
	if property.Items != nil {
		output["items"] = propertyToMCP(*property.Items)
	}
	if len(property.Properties) > 0 {
		nested := make(map[string]any, len(property.Properties))
		for name, child := range property.Properties {
			nested[name] = propertyToMCP(child)
		}
		output["properties"] = nested
	}
	if len(property.Required) > 0 {
		output["required"] = append([]string{}, property.Required...)
	}
	return output
}

// property reads the schema of a parameter or of a part of one. path holds the
// references and choices that led to it.
func (reader *schemaReader) property(declared map[string]any, path []string) tools.PropertySchema {
	input, path, others := reader.resolve(declared, path)
	property := tools.PropertySchema{
		Type:        firstString(input["type"], "string"),
		Description: stringValue(input["description"]),
		Enum:        stringSlice(input["enum"]),
		Default:     input["default"],
	}
	types := realTypes(input["type"])
	if len(path) > 0 {
		property.Type = "string"
		types = schemaTypes(input)
	}
	if len(types) > 0 {
		property.Type = types[0]
		others = append(types[1:], others...)
	}
	// What the server declares in plain form is passed on as it is.
	plain := len(path) == 0 && firstString(declared["type"], "string") == property.Type
	if !plain {
		property.Enum = allowedTexts(input["enum"])
	}
	if min, ok := intValue(input["minimum"]); ok {
		property.Minimum = &min
	}
	if max, ok := intValue(input["maximum"]); ok {
		property.Maximum = &max
	}
	items, ok := input["items"].(map[string]any)
	if entries := tupleEntries(input); !plain && len(entries) > 0 {
		// Only one schema can be shown for all of them. A schema beside them is for
		// the entries that follow.
		if ok {
			entries = append(slices.Clip(entries), items)
		}
		items, ok = map[string]any{"anyOf": entries}, true
	}
	if ok {
		child := reader.property(items, path)
		property.Items = &child
	}
	if properties, ok := input["properties"].(map[string]any); ok {
		nested := make(map[string]tools.PropertySchema, len(properties))
		for name, raw := range properties {
			propertyMap, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			nested[name] = reader.property(propertyMap, path)
		}
		if len(nested) > 0 {
			property.Properties = nested
		}
	}
	property.Required = append(property.Required, stringSlice(input["required"])...)
	if !plain {
		fitToType(&property)
	}
	property.Description = withAlternatives(property, others)
	return property
}

// fitToType leaves out what does not belong to the type a property is shown
// with, and gives a list items. Some providers refuse the whole request otherwise.
func fitToType(property *tools.PropertySchema) {
	if property.Type != "string" {
		property.Enum = nil
	}
	if !isNumber(property.Type) {
		property.Minimum, property.Maximum = nil, nil
	}
	if name := jsonType(property.Default); name != property.Type && (name != "integer" || property.Type != "number") {
		property.Default = nil
	}
	if property.Type != "array" {
		property.Items = nil
	} else if property.Items == nil {
		property.Items = &tools.PropertySchema{Type: "string"}
	}
	if property.Type != "object" {
		property.Properties = nil
	}
	property.Required = slices.DeleteFunc(property.Required, func(name string) bool {
		_, shown := property.Properties[name]
		return !shown
	})
}

// resolve replaces a reference by what it refers to, and a choice of schemas by
// the first one that allows more than null, until neither is left. What the schema
// says itself wins over what it stands for. It also returns path with the
// references and choices it followed, and the names of the schemas it did not
// choose.
func (reader *schemaReader) resolve(input map[string]any, path []string) (map[string]any, []string, []string) {
	var others []string
	for {
		if ref := stringValue(input["$ref"]); ref != "" {
			target, ok := lookupRef(reader.root, ref)
			if !ok {
				return input, path, others
			}
			if reader.mayFollow(ref, target, path) {
				path = append(path, ref)
			} else {
				target = map[string]any{"type": reader.types(input, map[string]bool{})}
			}
			input = mergeSchema(target, input, "$ref")
			continue
		}
		key, choices := reader.choices(input)
		if len(choices) == 0 {
			return input, path, others
		}
		for _, other := range choices[1:] {
			others = append(others, reader.schemaNames(other)...)
		}
		path = append(path, key)
		chosen, followed, more := reader.resolve(choices[0], path)
		// Clip, or following the others would write into the path of the chosen one.
		chosen = reader.joinLimits(chosen, choices[1:], slices.Clip(path))
		input, path, others = mergeSchema(chosen, input, key), followed, append(others, more...)
	}
}

// joinLimits returns the chosen schema without the bounds that another one of
// the same type does not have. Allowed values are joined when all of that type
// list some, and left out otherwise.
func (reader *schemaReader) joinLimits(chosen map[string]any, others []map[string]any, path []string) map[string]any {
	enum, _ := chosen["enum"].([]any)
	if len(enum) == 0 && chosen["minimum"] == nil && chosen["maximum"] == nil {
		return chosen
	}
	shown := "string"
	types := schemaTypes(chosen)
	if len(types) > 0 {
		shown = types[0]
	}
	chosen = maps.Clone(chosen)
	if chosen["type"] == nil {
		// It may be known only from the allowed values, which may be left out.
		chosen["type"] = types
	}
	for _, other := range others {
		types := allowedTypes(reader.target(other))
		sameType := len(types) == 0 || slices.Contains(types, shown) || isNumber(shown) && slices.ContainsFunc(types, isNumber)
		if !sameType {
			continue
		}
		delete(chosen, "minimum")
		delete(chosen, "maximum")
		if len(enum) == 0 {
			continue
		}
		resolved, _, more := reader.resolve(other, path)
		values, _ := resolved["enum"].([]any)
		if len(values) == 0 || len(more) > 0 {
			enum = nil
			continue
		}
		enum = append(slices.Clip(enum), values...)
	}
	chosen["enum"] = enum
	return chosen
}

// mayFollow reports whether a reference may be replaced by its whole target. A
// reference inside itself is not, because it would add the same fields again.
func (reader *schemaReader) mayFollow(ref string, target map[string]any, path []string) bool {
	if reader.left < 0 || len(path) >= reader.depth || slices.Contains(path, ref) {
		return false
	}
	size, known := reader.sizes[ref]
	if !known {
		data, err := json.Marshal(target)
		if err != nil {
			return false
		}
		size = len(data)
		reader.sizes[ref] = size
	}
	// A target that never fits is not counted, so the fields beside it stay.
	if size > maxRefBytes {
		return false
	}
	reader.left -= size
	return reader.left >= 0
}

// target returns what a schema refers to, or the schema when it is no reference.
// A target that is a reference itself is followed too. What a schema says beside a
// reference wins over the target.
func (reader *schemaReader) target(schema map[string]any) map[string]any {
	// References that only lead to each other have no end.
	for range maxRefDepth {
		ref := stringValue(schema["$ref"])
		if ref == "" {
			break
		}
		target, ok := lookupRef(reader.root, ref)
		if !ok {
			return nil
		}
		schema = mergeSchema(target, schema, "$ref")
	}
	return schema
}

// types returns the JSON types of a schema. When it names none, they are those of
// what it refers to or can choose from. seen holds the references followed on the
// way, so that a loop ends.
func (reader *schemaReader) types(schema map[string]any, seen map[string]bool) []string {
	types := schemaTypes(schema)
	if len(types) > 0 {
		return types
	}
	if stringValue(schema["$ref"]) != "" {
		ref := refKey(schema)
		if seen[ref] {
			return nil
		}
		// Only the first reference is remembered. What a later one gives is cut
		// short where it leads back to an earlier one.
		first := len(seen) == 0
		if known, ok := reader.found[ref]; ok && first {
			return known
		}
		seen[ref] = true
		types = reader.types(reader.target(schema), seen)
		if first {
			reader.found[ref] = types
		}
		return types
	}
	_, choices := reader.choices(schema)
	for _, choice := range choices {
		for _, name := range reader.types(choice, seen) {
			if !slices.Contains(types, name) {
				types = append(types, name)
			}
		}
	}
	return types
}

// refKey names a reference in what is remembered about types. What stands beside
// it can restrict the types of the target, so that is a part of the name.
func refKey(schema map[string]any) string {
	ref := stringValue(schema["$ref"])
	beside := maps.Clone(schema)
	delete(beside, "$ref")
	if !saysForm(beside) {
		return ref
	}
	data, err := json.Marshal(beside)
	if err != nil {
		return ref
	}
	return ref + " " + string(data)
}

// lookupRef finds the target of a reference such as "#/$defs/Name" in root.
func lookupRef(root map[string]any, ref string) (map[string]any, bool) {
	if ref == "#" {
		return root, true
	}
	pointer, local := strings.CutPrefix(ref, "#/")
	pointer, err := url.PathUnescape(pointer)
	if !local || err != nil {
		return nil, false
	}
	var current any = root
	for _, token := range strings.Split(pointer, "/") {
		switch typed := current.(type) {
		case map[string]any:
			current = typed[strings.NewReplacer("~1", "/", "~0", "~").Replace(token)]
		case []any:
			index, err := strconv.Atoi(token)
			if err != nil || index < 0 || index >= len(typed) {
				return nil, false
			}
			current = typed[index]
		default:
			return nil, false
		}
	}
	target, ok := current.(map[string]any)
	return target, ok
}

// mergeSchema returns target with the keys of outer on top, except key. Fields
// that one of them requires are required.
func mergeSchema(target, outer map[string]any, key string) map[string]any {
	merged := maps.Clone(target)
	for name, value := range outer {
		if name == key || name == "description" && stringValue(value) == "" {
			continue
		}
		merged[name] = value
	}
	required := stringSlice(target["required"])
	for _, name := range stringSlice(outer["required"]) {
		if !slices.Contains(required, name) {
			required = append(required, name)
		}
	}
	if len(required) > 0 {
		merged["required"] = required
	}
	return merged
}

// choices returns the schemas a parameter can choose from, without those that
// allow no value but null, and the key they are listed under. Those that do not
// say what a value looks like, such as true, come last, because they allow any.
//
// A schema with a type other than object, or with fields of its own, uses such a
// list only to restrict them. A list whose entries only say which fields are
// required is a restriction too.
func (reader *schemaReader) choices(input map[string]any) (string, []map[string]any) {
	shown := firstString(input["type"], "object")
	if types := realTypes(input["type"]); len(types) > 0 {
		shown = types[0]
	}
	if shown != "object" || input["properties"] != nil {
		return "", nil
	}
	for _, key := range []string{"anyOf", "oneOf", "allOf"} {
		list, _ := input[key].([]any)
		if key == "allOf" && len(list) != 1 {
			continue
		}
		var choices, open []map[string]any
		for _, raw := range list {
			choice, ok := raw.(map[string]any)
			switch {
			case raw == true || ok && !saysForm(choice) && !reader.allowsNoValue(choice, map[string]bool{}):
				open = append(open, choice)
			case ok && !reader.allowsNoValue(choice, map[string]bool{}):
				choices = append(choices, choice)
			}
		}
		if len(choices) > 0 {
			return key, append(choices, open...)
		}
	}
	return "", nil
}

// allowsNoValue reports whether a schema allows no value but null. That can also
// follow from what it refers to or can choose from. A value has to fit both a
// reference and what stands beside it. seen holds the answers for the references
// followed on the way.
func (reader *schemaReader) allowsNoValue(schema map[string]any, seen map[string]bool) bool {
	if ref := stringValue(schema["$ref"]); ref != "" {
		// Only the first answer is remembered, as in types.
		first := len(seen) == 0
		empty, known := seen[ref]
		if first {
			empty, known = reader.empty[ref]
		}
		if !known {
			// A schema that leads back to itself counts as one that allows more.
			seen[ref] = false
			target, _ := lookupRef(reader.root, ref)
			empty = reader.allowsNoValue(target, seen)
			seen[ref] = empty
		}
		if first {
			reader.empty[ref] = empty
		}
		if empty {
			return true
		}
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		list, _ := schema[key].([]any)
		if len(list) > 0 && !slices.ContainsFunc(list, func(raw any) bool {
			choice, ok := raw.(map[string]any)
			return raw != false && (!ok || !reader.allowsNoValue(choice, seen))
		}) {
			return true
		}
	}
	// A value has to fit every entry of allOf, so one that allows none is enough.
	all, _ := schema["allOf"].([]any)
	if slices.ContainsFunc(all, func(raw any) bool {
		part, ok := raw.(map[string]any)
		return raw == false || ok && reader.allowsNoValue(part, seen)
	}) {
		return true
	}
	if not, ok := schema["not"].(map[string]any); ok && len(not) == 0 || schema["not"] == true {
		return true
	}
	enum, _ := schema["enum"].([]any)
	if only, ok := schema["const"]; ok {
		enum = []any{only}
	}
	if len(enum) > 0 && !slices.ContainsFunc(enum, func(value any) bool { return value != nil }) {
		return true
	}
	return firstString(schema["type"], "") == "null" && len(realTypes(schema["type"])) == 0
}

// saysForm reports whether a schema says what a value looks like.
func saysForm(schema map[string]any) bool {
	for _, key := range []string{"type", "$ref", "properties", "items", "prefixItems", "enum", "anyOf", "oneOf", "allOf"} {
		if schema[key] != nil {
			return true
		}
	}
	return false
}

// schemaNames names a schema, or each one it can choose from when the choice has
// no name of its own.
func (reader *schemaReader) schemaNames(schema map[string]any) []string {
	_, choices := reader.choices(schema)
	if len(choices) == 0 || schema["$ref"] != nil {
		return []string{reader.schemaName(schema, maxNamedLists)}
	}
	var names []string
	for _, choice := range choices {
		names = append(names, reader.schemaNames(choice)...)
	}
	return names
}

// schemaName names a schema in a few words, such as "array of object Label" or
// "object {path, url}". It looks into so many lists inside each other.
func (reader *schemaReader) schemaName(schema map[string]any, lists int) string {
	target := reader.target(schema)
	name := strings.Join(reader.types(schema, map[string]bool{}), " or ")
	for _, prefix := range []string{"#/$defs/", "#/definitions/"} {
		if defined, ok := strings.CutPrefix(stringValue(schema["$ref"]), prefix); ok {
			return strings.TrimSpace(name + " " + defined)
		}
	}
	if fields := fieldList(target); fields != "" && name == "object" {
		name += " {" + fields + "}"
	}
	if items, ok := target["items"].(map[string]any); ok && name == "array" && lists > 0 {
		if item := reader.schemaName(items, lists-1); item != "" {
			name += " of " + item
		}
	}
	return name
}

// fieldList names the fields of an object, the required ones first.
func fieldList(schema map[string]any) string {
	properties, _ := schema["properties"].(map[string]any)
	if len(properties) == 0 {
		return ""
	}
	fields := stringSlice(schema["required"])
	for _, name := range slices.Sorted(maps.Keys(properties)) {
		if !slices.Contains(fields, name) {
			fields = append(fields, name)
		}
	}
	size := 0
	for index, name := range fields {
		if size += len(name); size > maxFieldBytes {
			fields = append(fields[:index], "...")
			break
		}
	}
	return strings.Join(fields, ", ")
}

// withAlternatives returns the description of a property with what it accepts
// besides the form it is shown in.
func withAlternatives(property tools.PropertySchema, others []string) string {
	var names []string
	seen := map[string]bool{"": true}
	for _, name := range others {
		if name == property.Type {
			if property.Properties == nil && property.Items == nil {
				continue
			}
			name = "any " + name
		}
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return property.Description
	}
	return strings.TrimSpace(property.Description + " (also accepts " + strings.Join(names, ", ") + ")")
}

func isNumber(name string) bool {
	return name == "integer" || name == "number"
}

// schemaTypes returns the JSON types of a schema. When it names none, its other
// keywords tell the type.
func schemaTypes(schema map[string]any) []string {
	switch {
	case len(realTypes(schema["type"])) > 0:
	case schema["properties"] != nil:
		return []string{"object"}
	case schema["items"] != nil || schema["prefixItems"] != nil:
		return []string{"array"}
	}
	return allowedTypes(schema)
}

// allowedTypes returns the only JSON types a schema allows, or nil when it allows
// every one. Fields and entries alone do not exclude a value of another type.
func allowedTypes(schema map[string]any) []string {
	types := realTypes(schema["type"])
	if len(types) > 0 {
		return types
	}
	enum, _ := schema["enum"].([]any)
	for _, value := range enum {
		if name := jsonType(value); name != "" && !slices.Contains(types, name) {
			types = append(types, name)
		}
	}
	return types
}

// jsonType returns the JSON type of a value, or "" for null.
func jsonType(value any) string {
	switch typed := value.(type) {
	case string:
		return "string"
	case bool:
		return "boolean"
	case int, int64:
		return "integer"
	case float64:
		if math.Trunc(typed) == typed {
			return "integer"
		}
		return "number"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return ""
}

// allowedTexts returns the strings among allowed values as the server writes
// them. An empty one is not shown because some providers refuse it. A list without
// it would forbid it, so then there is no list.
func allowedTexts(value any) []string {
	values, _ := value.([]any)
	var texts []string
	for _, value := range values {
		text, ok := value.(string)
		if ok && text == "" {
			return nil
		}
		if ok && !slices.Contains(texts, text) {
			texts = append(texts, text)
		}
	}
	return texts
}

// tupleEntries returns the schemas of the entries of a list that describes them
// one by one.
func tupleEntries(schema map[string]any) []any {
	if entries, ok := schema["prefixItems"].([]any); ok {
		return entries
	}
	entries, _ := schema["items"].([]any)
	return entries
}

// realTypes returns the JSON types a schema names, each once and without "null".
func realTypes(value any) []string {
	var types []string
	for _, name := range append(stringSlice(value), stringValue(value)) {
		switch name {
		case "string", "number", "integer", "boolean", "object", "array":
			if !slices.Contains(types, name) {
				types = append(types, name)
			}
		}
	}
	return types
}

func firstString(value any, fallback string) string {
	if text := stringValue(value); text != "" {
		return text
	}
	if values, ok := value.([]any); ok {
		for _, item := range values {
			if text := stringValue(item); text != "" {
				return text
			}
		}
	}
	return fallback
}

func stringValue(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	default:
		return ""
	}
}

func stringSlice(value any) []string {
	switch typed := value.(type) {
	case []string:
		return append([]string{}, typed...)
	case []any:
		values := make([]string, 0, len(typed))
		for _, item := range typed {
			if text := stringValue(item); text != "" {
				values = append(values, text)
			}
		}
		return values
	default:
		return nil
	}
}

func boolValue(value any, fallback bool) bool {
	if typed, ok := value.(bool); ok {
		return typed
	}
	return fallback
}

func intValue(value any) (int, bool) {
	switch typed := value.(type) {
	case int:
		return typed, true
	case int64:
		return int(typed), true
	case float64:
		if math.Trunc(typed) == typed && typed >= math.MinInt && typed < -math.MinInt {
			return int(typed), true
		}
	}
	return 0, false
}
