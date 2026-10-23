package dynamiccard

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

func mustMarshal(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return raw
}

func decodeObject(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var value map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return value
}

// T-10: all seven components serialize with their wire names and discriminators.
func TestComponentsSerialize(t *testing.T) {
	button := NewButton("btn", "Go")
	button.Style = ButtonStylePrimary
	button.Width = ButtonWidthWrap
	button.Enabled = Bool(true)
	button.Action = &ButtonAction{Method: ButtonMethodDataSubmit, Views: []string{"inp"}, Silent: Bool(false)}

	input := NewInput("inp")
	input.Placeholder = "type here"
	input.Max = Int(200)
	input.Lines = Int(1)
	input.Enabled = Bool(true)

	radio := NewRadioGroup("rg",
		RadioOption{Text: "A", Value: "a", Enabled: Bool(true)},
		RadioOption{Text: "B"},
	)
	radio.Multiple = Bool(false)
	radio.Value = &RadioValue{Multiple: []string{"a"}}
	radio.Direction = DirectionRow
	radio.Enabled = Bool(true)

	row := NewRow("row", NewText("t1", "x"))
	row.MainAxis = "center"
	row.CrossAxis = "stretch"
	row.Spacing = Int(0)
	row.Wrap = Bool(true)

	column := NewColumn("col", NewText("t2", "y"))
	column.MainAxis = "start"
	column.CrossAxis = "start"
	column.Spacing = Int(4)

	content := NewContent(
		NewMarkdown("md", "# hi"),
		NewText("txt", "plain"),
		button,
		input,
		radio,
		row,
		column,
	)

	decoded := decodeObject(t, mustMarshal(t, content))
	if decoded["scheme"] != SchemeV1 {
		t.Fatalf("scheme = %v, want %q", decoded["scheme"], SchemeV1)
	}
	body := decoded["body"].(map[string]any)
	children := body["children"].([]any)
	if len(children) != 7 {
		t.Fatalf("children = %d, want 7", len(children))
	}
	wantTypes := []string{
		ComponentTypeMarkdown, ComponentTypeText, ComponentTypeButton, ComponentTypeInput,
		ComponentTypeRadioGroup, ComponentTypeRow, ComponentTypeColumn,
	}
	for index, want := range wantTypes {
		if got := children[index].(map[string]any)["type"]; got != want {
			t.Fatalf("child %d type = %v, want %q", index, got, want)
		}
	}

	markdown := children[0].(map[string]any)
	if markdown["content"] != "# hi" || markdown["id"] != "md" {
		t.Fatalf("markdown = %v", markdown)
	}
	buttonObject := children[2].(map[string]any)
	action := buttonObject["action"].(map[string]any)
	if action["method"] != ButtonMethodDataSubmit {
		t.Fatalf("action.method = %v", action["method"])
	}
	if views := action["views"].([]any); len(views) != 1 || views[0] != "inp" {
		t.Fatalf("action.views = %v", action["views"])
	}
	if silent, ok := action["silent"].(bool); !ok || silent {
		t.Fatalf("action.silent = %v, want explicit false", action["silent"])
	}
	if width := buttonObject["width"]; width != ButtonWidthWrap {
		t.Fatalf("button.width = %v", width)
	}

	inputObject := children[3].(map[string]any)
	if _, ok := inputObject["max"]; !ok {
		t.Fatal("input.max missing")
	}
	if _, ok := inputObject["lines"]; !ok {
		t.Fatal("input.lines missing")
	}

	radioObject := children[4].(map[string]any)
	options := radioObject["options"].([]any)
	if len(options) != 2 {
		t.Fatalf("options = %d, want 2", len(options))
	}
	if value := radioObject["value"].([]any); len(value) != 1 || value[0] != "a" {
		t.Fatalf("radio value = %v", radioObject["value"])
	}
	if direction := radioObject["direction"]; direction != DirectionRow {
		t.Fatalf("direction = %v", direction)
	}

	rowObject := children[5].(map[string]any)
	if _, ok := rowObject["main_axis"]; !ok {
		t.Fatalf("row missing snake_case main_axis: %v", rowObject)
	}
	if _, ok := rowObject["mainAxis"]; ok {
		t.Fatal("row emitted camelCase mainAxis")
	}
	if wrap, ok := rowObject["wrap"].(bool); !ok || !wrap {
		t.Fatalf("row wrap = %v", rowObject["wrap"])
	}

	columnObject := children[6].(map[string]any)
	if _, ok := columnObject["wrap"]; ok {
		t.Fatalf("column emitted wrap: %v", columnObject)
	}
}

// T-11: extra fields pass through and known fields win on collision.
func TestComponentExtraPassthrough(t *testing.T) {
	button := NewButton("btn", "real")
	button.Extra = map[string]json.RawMessage{
		"text":    json.RawMessage(`"override"`),
		"style":   json.RawMessage(`"danger"`),
		"custom":  json.RawMessage(`{"nested":[1,2]}`),
		"ignored": json.RawMessage(` `),
	}
	decoded := decodeObject(t, mustMarshal(t, button))
	if decoded["text"] != "real" {
		t.Fatalf("text = %v, want the known field to win", decoded["text"])
	}
	if decoded["style"] != "danger" {
		t.Fatalf("style = %v, want the extra value for an unset known field", decoded["style"])
	}
	custom, ok := decoded["custom"].(map[string]any)
	if !ok {
		t.Fatalf("custom = %v, want a passthrough object", decoded["custom"])
	}
	if nested := custom["nested"].([]any); len(nested) != 2 {
		t.Fatalf("custom.nested = %v", custom["nested"])
	}
	if _, ok := decoded["ignored"]; ok {
		t.Fatal("blank extra value was emitted")
	}
}

// T-12: unknown components round-trip through RawComponent untouched.
func TestRawComponentRoundTrip(t *testing.T) {
	const wire = `{"type":"chart","id":"c1","series":[1,2],"nested":{"x":true}}`
	var list ComponentList
	if err := json.Unmarshal([]byte(`[`+wire+`]`), &list); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("components = %d, want 1", len(list))
	}
	raw, ok := list[0].(*RawComponent)
	if !ok {
		t.Fatalf("component = %T, want *RawComponent", list[0])
	}
	if raw.Type != "chart" || raw.ID != "c1" {
		t.Fatalf("raw = %+v", raw)
	}
	if raw.ComponentType() != "chart" {
		t.Fatalf("ComponentType() = %q", raw.ComponentType())
	}

	var decoded []map[string]any
	if err := json.Unmarshal(mustMarshal(t, list), &decoded); err != nil {
		t.Fatalf("re-decode: %v", err)
	}
	var want []map[string]any
	if err := json.Unmarshal([]byte(`[`+wire+`]`), &want); err != nil {
		t.Fatalf("decode want: %v", err)
	}
	if !reflect.DeepEqual(decoded, want) {
		t.Fatalf("round trip = %v, want %v", decoded, want)
	}

	overridden := RawComponent{
		Type:  "chart",
		ID:    "c2",
		Extra: map[string]json.RawMessage{"type": json.RawMessage(`"series"`), "id": json.RawMessage(`"x"`)},
	}
	object := decodeObject(t, mustMarshal(t, overridden))
	if object["type"] != "chart" || object["id"] != "c2" {
		t.Fatalf("explicit fields did not win: %v", object)
	}
}

// T-13: unset fields are omitted and explicit false/0/"" survive.
func TestComponentOptionalFieldSemantics(t *testing.T) {
	emptyInput := NewInput("inp")
	object := decodeObject(t, mustMarshal(t, emptyInput))
	for _, field := range []string{"value", "placeholder", "max", "lines", "enabled"} {
		if _, ok := object[field]; ok {
			t.Fatalf("unset field %q was serialized: %v", field, object)
		}
	}
	if object["id"] != "inp" || object["type"] != ComponentTypeInput {
		t.Fatalf("required fields = %v", object)
	}

	explicit := NewInput("inp")
	explicit.Enabled = Bool(false)
	explicit.Max = Int(0)
	explicit.Lines = Int(0)
	explicit.Value = ""
	object = decodeObject(t, mustMarshal(t, explicit))
	if enabled, ok := object["enabled"].(bool); !ok || enabled {
		t.Fatalf("enabled = %v, want explicit false", object["enabled"])
	}
	if max, ok := object["max"].(json.Number); !ok || max.String() != "0" {
		t.Fatalf("max = %v, want explicit 0", object["max"])
	}
	if lines, ok := object["lines"].(json.Number); !ok || lines.String() != "0" {
		t.Fatalf("lines = %v, want explicit 0", object["lines"])
	}

	markdown := NewMarkdown("md", "")
	object = decodeObject(t, mustMarshal(t, markdown))
	if value, ok := object["content"].(string); !ok || value != "" {
		t.Fatalf("markdown content = %v, want explicit empty string", object["content"])
	}
}

func TestEmptyContentUsesEmptyChildrenArray(t *testing.T) {
	raw := string(mustMarshal(t, NewContent()))
	if raw != `{"scheme":"1","body":{"children":[]}}` {
		t.Fatalf("empty content = %s", raw)
	}
	if raw := string(mustMarshal(t, DynamicCardContent{})); raw != `{"scheme":"1","body":{"children":[]}}` {
		t.Fatalf("zero-value content = %s (scheme must be injected)", raw)
	}
}

func TestComponentListUnmarshalDispatch(t *testing.T) {
	payload := `[
		{"type":"markdown","id":"m","content":"x"},
		{"type":"text","id":"t","content":"y"},
		{"type":"button","id":"b","text":"go","action":{"method":"query","views":"single"}},
		{"type":"input","id":"i","max":10},
		{"type":"radio_group","id":"r","options":[{"text":"A"}],"value":"A"},
		{"type":"row","id":"rw","children":[{"type":"text","id":"n","content":"z"}]},
		{"type":"column","id":"c","children":[],"wrap":true},
		{"type":"future","id":"f","payload":1}
	]`
	var list ComponentList
	if err := json.Unmarshal([]byte(payload), &list); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	want := []any{
		&MarkdownComponent{}, &TextComponent{}, &ButtonComponent{}, &InputComponent{},
		&RadioGroupComponent{}, &RowComponent{}, &ColumnComponent{}, &RawComponent{},
	}
	for index, expected := range want {
		if reflect.TypeOf(list[index]) != reflect.TypeOf(expected) {
			t.Fatalf("component %d = %T, want %T", index, list[index], expected)
		}
	}
	button := list[2].(*ButtonComponent)
	if button.Action == nil || len(button.Action.Views) != 1 || button.Action.Views[0] != "single" {
		t.Fatalf("single-string views were not normalized: %+v", button.Action)
	}
	row := list[5].(*RowComponent)
	if len(row.Children) != 1 {
		t.Fatalf("row children = %d, want 1", len(row.Children))
	}
	column := list[6].(*ColumnComponent)
	if _, exists := column.Extra["wrap"]; exists {
		t.Fatalf("column wrap stayed in extra: %v", column.Extra)
	}
	if len(column.Children) != 0 {
		t.Fatalf("column children = %d, want 0", len(column.Children))
	}
	if future, ok := list[7].(*RawComponent); !ok || future.Extra["payload"] == nil {
		t.Fatalf("unknown component = %+v", list[7])
	}
}

func TestMarkdownContentMustBeString(t *testing.T) {
	var list ComponentList
	if err := json.Unmarshal([]byte(`[{"type":"markdown","id":"m","content":123}]`), &list); err == nil {
		t.Fatal("numeric markdown content was accepted")
	}
}

func TestComponentUnmarshalKeepsExtra(t *testing.T) {
	var button ButtonComponent
	if err := json.Unmarshal([]byte(`{"type":"button","id":"b","text":"go","trace":"abc"}`), &button); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if string(button.Extra["trace"]) != `"abc"` {
		t.Fatalf("extra = %v", button.Extra)
	}
	if button.Type != ComponentTypeButton {
		t.Fatalf("type = %q", button.Type)
	}
}
