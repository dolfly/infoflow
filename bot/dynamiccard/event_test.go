package dynamiccard

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

const cardEventFrame = `{
  "EventType": "INTERACTIVE_MSG_CARD_EVENT",
  "DeliverType": "EVENT",
  "EventId": "evt_0001",
  "LogId": "log_0001",
  "CreateTime": "1792744774000",
  "EventData": {
    "card_id": "card_evt_001",
    "current_sequence": 3,
    "current_msg_content": {"scheme": "1", "body": {"children": []}},
    "msg_sbasemsgid": 1879549251012710400,
    "msg_msgid2": 123456789,
    "session_id": "sess_001",
    "chat_id": 7001,
    "chat_type": 2,
    "from_id": 9001,
    "from_user_id": "user_1001",
    "from_user_name": "张三",
    "element_id": "ok",
    "action": {
      "type": "data_submit",
      "value": "ok",
      "extra": {"client_context": [{"remark": "补充说明"}, {"tags": ["fast", "stable"]}]}
    }
  }
}`

func decodeCardEventFrame(t *testing.T) map[string]any {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(cardEventFrame))
	decoder.UseNumber()
	var payload map[string]any
	if err := decoder.Decode(&payload); err != nil {
		t.Fatalf("decode frame: %v", err)
	}
	return payload
}

func TestNormalizeCardEvent(t *testing.T) {
	payload := decodeCardEventFrame(t)
	event, err := NormalizeCardEvent(payload, []byte(cardEventFrame))
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if event.EventType != CardEventType || event.EventID != "evt_0001" || event.LogID != "log_0001" {
		t.Fatalf("outer frame = %+v", event)
	}
	if event.DeliverType != "EVENT" || event.CreateTime != "1792744774000" {
		t.Fatalf("outer frame = %+v", event)
	}
	if event.CardID != "card_evt_001" || event.CurrentSequence != 3 {
		t.Fatalf("event data = %+v", event)
	}
	if event.CurrentContent == nil || event.CurrentContent.Scheme != SchemeV1 {
		t.Fatalf("current content = %+v", event.CurrentContent)
	}
	if event.MsgBaseMsgID != "1879549251012710400" {
		t.Fatalf("msg base msg id = %q", event.MsgBaseMsgID)
	}
	if event.MsgMsgID2 != "123456789" || event.SessionID != "sess_001" {
		t.Fatalf("event data = %+v", event)
	}
	if event.ChatID != "7001" || event.ChatType != 2 || event.FromID != "9001" {
		t.Fatalf("chat/from = %+v", event)
	}
	if event.FromUserID != "user_1001" || event.FromUserName != "张三" || event.ElementID != "ok" {
		t.Fatalf("user/element = %+v", event)
	}
	if event.ActionType != "data_submit" || event.ActionValue != "ok" {
		t.Fatalf("action = %+v", event)
	}
	if len(event.ClientContext) != 2 {
		t.Fatalf("client context = %+v", event.ClientContext)
	}
	if event.ClientContext[0]["remark"].Text != "补充说明" {
		t.Fatalf("string client context = %+v", event.ClientContext[0])
	}
	tags := event.ClientContext[1]["tags"]
	if tags.Text != "" || len(tags.Values) != 2 || tags.Values[0] != "fast" || tags.Values[1] != "stable" {
		t.Fatalf("array client context = %+v", tags)
	}
	if !bytes.Equal(event.RawJSON(), []byte(cardEventFrame)) {
		t.Fatalf("raw frame changed")
	}
}

func TestNormalizeCardEventDefaults(t *testing.T) {
	payload := map[string]any{
		"EventType": CardEventType,
		"EventId":   "evt_min",
		"EventData": map[string]any{"card_id": "card_min"},
	}
	event, err := NormalizeCardEvent(payload, nil)
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if event.ClientContext == nil || len(event.ClientContext) != 0 {
		t.Fatalf("client context = %+v, want empty", event.ClientContext)
	}
	if event.CurrentContent != nil {
		t.Fatalf("current content = %+v, want nil", event.CurrentContent)
	}
	if event.MsgBaseMsgID != "" || event.ChatID != "" || event.FromID != "" || event.ChatType != 0 {
		t.Fatalf("defaults = %+v", event)
	}
	if len(event.RawJSON()) == 0 {
		t.Fatal("raw frame must be retained when raw is nil")
	}
}

func TestNormalizeCardEventRejectsInvalidFrames(t *testing.T) {
	cases := []struct {
		name    string
		payload map[string]any
		field   string
	}{
		{"nil payload", nil, ""},
		{"wrong type", map[string]any{"EventType": "MESSAGE_RECEIVE", "EventData": map[string]any{"card_id": "c"}}, "EventType"},
		{"lowercase type", map[string]any{"EventType": "interactive_msg_card_event", "EventData": map[string]any{"card_id": "c"}}, "EventType"},
		{"missing event data", map[string]any{"EventType": CardEventType}, "EventData"},
		{"event data not object", map[string]any{"EventType": CardEventType, "EventData": "x"}, "EventData"},
		{"missing card id", map[string]any{"EventType": CardEventType, "EventData": map[string]any{}}, "EventData.card_id"},
		{"blank card id", map[string]any{"EventType": CardEventType, "EventData": map[string]any{"card_id": "  "}}, "EventData.card_id"},
		{"bad current content", map[string]any{"EventType": CardEventType,
			"EventData": map[string]any{"card_id": "c", "current_msg_content": "x"}}, "EventData.current_msg_content"},
		{"bad client context", map[string]any{"EventType": CardEventType,
			"EventData": map[string]any{"card_id": "c", "action": map[string]any{
				"extra": map[string]any{"client_context": []any{map[string]any{"a": 1}}},
			}}}, "EventData.action.extra.client_context"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			_, err := NormalizeCardEvent(testCase.payload, nil)
			var eventErr *CardEventError
			if !errors.As(err, &eventErr) {
				t.Fatalf("error = %v, want CardEventError", err)
			}
			if testCase.field != "" && eventErr.Field != testCase.field {
				t.Fatalf("field = %q, want %q", eventErr.Field, testCase.field)
			}
			if strings.Contains(err.Error(), "card_evt_001") {
				t.Fatalf("error leaked payload data: %v", err)
			}
		})
	}
}

func TestIsCardEventIsCaseSensitive(t *testing.T) {
	if !IsCardEvent(map[string]any{"EventType": CardEventType}) {
		t.Fatal("exact type must be a card event")
	}
	if IsCardEvent(map[string]any{"EventType": "interactive_msg_card_event"}) {
		t.Fatal("lowercase type must not match")
	}
	if IsCardEvent(map[string]any{"eventType": CardEventType}) {
		t.Fatal("only the exact EventType key is recognized by the helper")
	}
}

func TestClientContextValueRoundTrip(t *testing.T) {
	raw, err := json.Marshal(map[string]ClientContextValue{
		"text":  {Text: "x"},
		"array": {Values: []string{"a", "b"}},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !bytes.Contains(raw, []byte(`"text":"x"`)) || !bytes.Contains(raw, []byte(`"array":["a","b"]`)) {
		t.Fatalf("encoded = %s", raw)
	}
}
