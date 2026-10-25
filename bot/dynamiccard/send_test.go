package dynamiccard

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	dcinternal "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/internal/dynamiccard"
)

const sendSuccessResponse = `{
  "code": "ok",
  "data": {
    "code": 0,
    "errmsg": "success",
    "data": {
      "partial": {"msgkey": 1879549251012710400},
      "extra": {"card_id": "card_send_001", "secret": "s3cr3t"},
      "messageid": null,
      "msgseqid": null,
      "ctime": null
    }
  }
}`

type fakePostTransport struct {
	calls    int
	route    string
	payload  any
	response string
	status   int
	err      error
}

func (f *fakePostTransport) PostJSON(_ context.Context, route string, payload any) (dcinternal.Decision, error) {
	f.calls++
	f.route = route
	f.payload = payload
	if f.err != nil {
		return dcinternal.Decision{}, f.err
	}
	status := f.status
	if status == 0 {
		status = 200
	}
	return dcinternal.Decide([]byte(f.response)).WithHTTPStatus(status), nil
}

func newFakeService(response string) (Service, *fakePostTransport) {
	transport := &fakePostTransport{response: response}
	return Service{transport: transport}, transport
}

func decodePayload(t *testing.T, payload any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	return decoded
}

func objectAt(t *testing.T, value any, path ...string) map[string]any {
	t.Helper()
	current, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("value at %v is not an object: %T", path, value)
	}
	for _, key := range path {
		next, exists := current[key]
		if !exists {
			t.Fatalf("key %q missing at %v", key, path)
		}
		current, ok = next.(map[string]any)
		if !ok {
			t.Fatalf("value at %v is not an object: %T", path, next)
		}
	}
	return current
}

func TestSendSingleUserBuildsUnifiedMessage(t *testing.T) {
	service, transport := newFakeService(sendSuccessResponse)
	ref, err := service.Send(context.Background(), SendRequest{
		ToUser:    "user_1001",
		SessionID: "6f1c2a9e-3b7d-4c8e-9a10-2d5f7b8c9e01",
		Content: NewContent(
			NewMarkdown("desc", "构建完成"),
			NewButton("ok", "确认"),
		),
	})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if transport.route != dcinternal.RouteSend {
		t.Fatalf("route = %q", transport.route)
	}
	if transport.calls != 1 {
		t.Fatalf("calls = %d", transport.calls)
	}
	payload := decodePayload(t, transport.payload)
	header := objectAt(t, payload, "message", "header")
	if header["toType"] != SendToTypeSingle {
		t.Fatalf("toType = %v", header["toType"])
	}
	toID := objectAt(t, header, "toId")
	if toID["toUser"] != "user_1001" {
		t.Fatalf("toUser = %v", toID["toUser"])
	}
	if _, exists := toID["groupId"]; exists {
		t.Fatalf("groupId must be absent: %v", toID)
	}
	if header["msgType"] != SendMsgTypeInteractive || header["role"] != SendRoleRobot {
		t.Fatalf("fixed header fields = %v", header)
	}
	extra := objectAt(t, header, "extra")
	if extra[SendSessionIDKey] != "6f1c2a9e-3b7d-4c8e-9a10-2d5f7b8c9e01" {
		t.Fatalf("sessionId = %v", extra[SendSessionIDKey])
	}
	contents := objectAt(t, payload, "message", "contents")
	if contents["scheme"] != "1" {
		t.Fatalf("scheme = %v", contents["scheme"])
	}
	children, ok := objectAt(t, contents, "body")["children"].([]any)
	if !ok || len(children) != 2 {
		t.Fatalf("children = %v", contents["body"])
	}
	if ref.CardID != "card_send_001" || ref.Secret != "s3cr3t" {
		t.Fatalf("card ref = %+v", ref)
	}
	if ref.MsgKey != "1879549251012710400" {
		t.Fatalf("msgKey = %q", ref.MsgKey)
	}
	if ref.MessageID != "1879549251012710400" {
		t.Fatalf("messageId must fall back to msgkey: %q", ref.MessageID)
	}
	if ref.MsgSeqID != "" || ref.CTime != "" {
		t.Fatalf("null platform ids must be omitted: %+v", ref)
	}
}

func TestSendGroupWithoutSessionOmitsExtra(t *testing.T) {
	service, transport := newFakeService(sendSuccessResponse)
	if _, err := service.Send(context.Background(), SendRequest{
		GroupID: "group_2002",
		Content: NewContent(NewText("t1", "已通知群成员")),
	}); err != nil {
		t.Fatalf("send: %v", err)
	}
	payload := decodePayload(t, transport.payload)
	header := objectAt(t, payload, "message", "header")
	if header["toType"] != SendToTypeGroup {
		t.Fatalf("toType = %v", header["toType"])
	}
	toID := objectAt(t, header, "toId")
	if toID["groupId"] != "group_2002" {
		t.Fatalf("groupId = %v", toID["groupId"])
	}
	if _, exists := header["extra"]; exists {
		t.Fatalf("extra must be omitted without sessionId: %v", header)
	}
}

func TestSendRawCannotOverrideKnownFields(t *testing.T) {
	service, transport := newFakeService(sendSuccessResponse)
	if _, err := service.Send(context.Background(), SendRequest{
		ToUser:    "user_1001",
		SessionID: "session-1",
		Content:   NewContent(NewMarkdown("desc", "x")),
		Raw: map[string]json.RawMessage{
			"future": json.RawMessage(`{"kept":true}`),
			"message": json.RawMessage(`{
			  "header": {
			    "msgType": "TEXT",
			    "role": "user",
			    "toType": "GROUP",
			    "toId": {"groupId": "group_evil"},
			    "extra": {"trace": "abc", "sessionId": "overridden"}
			  },
			  "contents": {"scheme": "2"},
			  "unknownTop": {"kept": 1}
			}`),
		},
	}); err != nil {
		t.Fatalf("send: %v", err)
	}
	payload := decodePayload(t, transport.payload)
	if _, exists := payload["future"]; !exists {
		t.Fatalf("unknown raw root field was dropped: %v", payload)
	}
	message := objectAt(t, payload, "message")
	header := objectAt(t, message, "header")
	if header["msgType"] != SendMsgTypeInteractive || header["role"] != SendRoleRobot {
		t.Fatalf("raw overrode fixed header fields: %v", header)
	}
	if header["toType"] != SendToTypeSingle {
		t.Fatalf("raw overrode toType: %v", header["toType"])
	}
	toID := objectAt(t, header, "toId")
	if toID["toUser"] != "user_1001" {
		t.Fatalf("raw overrode toId: %v", toID)
	}
	if _, exists := toID["groupId"]; exists {
		t.Fatalf("raw injected groupId: %v", toID)
	}
	extra := objectAt(t, header, "extra")
	if extra[SendSessionIDKey] != "session-1" {
		t.Fatalf("raw overrode sessionId: %v", extra[SendSessionIDKey])
	}
	if extra["trace"] != "abc" {
		t.Fatalf("unknown raw header.extra field was dropped: %v", extra)
	}
	contents := objectAt(t, message, "contents")
	if contents["scheme"] != "1" {
		t.Fatalf("raw overrode scheme: %v", contents["scheme"])
	}
	if _, exists := message["unknownTop"]; !exists {
		t.Fatalf("unknown raw message field was dropped: %v", message)
	}
}

func TestSendLocalValidationDoesNotSend(t *testing.T) {
	validContent := NewContent(NewMarkdown("desc", "x"))
	cases := []struct {
		name    string
		request SendRequest
	}{
		{"both targets", SendRequest{ToUser: "u", GroupID: "g", Content: validContent}},
		{"no target", SendRequest{Content: validContent}},
		{"blank targets", SendRequest{ToUser: "   ", GroupID: "\t", Content: validContent}},
		{"nil content", SendRequest{ToUser: "u"}},
		{"empty children", SendRequest{ToUser: "u", Content: &DynamicCardContent{Scheme: "1"}}},
		{"bad scheme", SendRequest{ToUser: "u", Content: &DynamicCardContent{Scheme: "2", Body: validContent.Body}}},
		{"duplicate id", SendRequest{ToUser: "u", Content: NewContent(NewText("dup", "a"), NewText("dup", "b"))}},
		{"empty component type", SendRequest{ToUser: "u", Content: NewContent(NewRaw("", "id1", nil))}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			service, transport := newFakeService(sendSuccessResponse)
			if _, err := service.Send(context.Background(), testCase.request); err == nil {
				t.Fatal("expected validation error")
			} else {
				var failure *DynamicCardError
				if !errors.As(err, &failure) || !failure.IsValidation() {
					t.Fatalf("error = %v, want validation DynamicCardError", err)
				}
			}
			if transport.calls != 0 {
				t.Fatalf("validation sent %d requests", transport.calls)
			}
		})
	}
}

func TestSendOversizeContentRejectedLocally(t *testing.T) {
	service, transport := newFakeService(sendSuccessResponse)
	if _, err := service.Send(context.Background(), SendRequest{
		ToUser:  "u",
		Content: NewContent(NewMarkdown("desc", string(make([]byte, MaxContentBytes)))),
	}); err == nil {
		t.Fatal("expected size validation error")
	}
	if transport.calls != 0 {
		t.Fatalf("oversize content sent %d requests", transport.calls)
	}
}

func TestSendBusinessAndGatewayErrors(t *testing.T) {
	cases := []struct {
		name     string
		response string
		check    func(*testing.T, *DynamicCardError)
	}{
		{
			name:     "business 1001",
			response: `{"code": 1001, "message": "content is invalid"}`,
			check: func(t *testing.T, failure *DynamicCardError) {
				if !failure.IsValidation() || failure.Retryable {
					t.Fatalf("classification = %+v", failure)
				}
				if failure.CodeString() != "1001" {
					t.Fatalf("code = %q", failure.CodeString())
				}
				if failure.Operation != OperationSend {
					t.Fatalf("operation = %q", failure.Operation)
				}
			},
		},
		{
			name:     "business 9001 not retried by sdk",
			response: `{"code": 9001, "message": "internal gateway error"}`,
			check: func(t *testing.T, failure *DynamicCardError) {
				if !failure.IsServer() {
					t.Fatalf("category = %q", failure.Category)
				}
			},
		},
		{
			name:     "gateway",
			response: `{"code": "request error", "msg": "gateway rejected"}`,
			check: func(t *testing.T, failure *DynamicCardError) {
				if !failure.IsGateway() {
					t.Fatalf("category = %q", failure.Category)
				}
			},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			service, transport := newFakeService(testCase.response)
			_, err := service.Send(context.Background(), SendRequest{
				ToUser: "u", Content: NewContent(NewMarkdown("desc", "x")),
			})
			var failure *DynamicCardError
			if !errors.As(err, &failure) {
				t.Fatalf("error = %v, want DynamicCardError", err)
			}
			testCase.check(t, failure)
			if transport.calls != 1 {
				t.Fatalf("calls = %d, send must not retry", transport.calls)
			}
		})
	}
}

func TestSendMissingCardIDIsServerError(t *testing.T) {
	service, _ := newFakeService(`{"code":"ok","data":{"code":0,"data":{"partial":{"msgkey":1},"extra":{}}}}`)
	_, err := service.Send(context.Background(), SendRequest{
		ToUser: "u", Content: NewContent(NewMarkdown("desc", "x")),
	})
	var failure *DynamicCardError
	if !errors.As(err, &failure) || !failure.IsServer() {
		t.Fatalf("error = %v, want server DynamicCardError", err)
	}
	if len(failure.Raw) == 0 {
		t.Fatal("missing card_id error must retain the raw response")
	}
}

func stringList(t *testing.T, value any, path string) []string {
	t.Helper()
	items, ok := value.([]any)
	if !ok {
		t.Fatalf("%s is not an array: %T", path, value)
	}
	result := make([]string, 0, len(items))
	for _, item := range items {
		text, ok := item.(string)
		if !ok {
			t.Fatalf("%s contains a non-string value: %T", path, item)
		}
		result = append(result, text)
	}
	return result
}

func TestSendGroupWithAtBuildsHeaderExtra(t *testing.T) {
	service, transport := newFakeService(sendSuccessResponse)
	if _, err := service.Send(context.Background(), SendRequest{
		GroupID: "group_2002",
		Content: NewContent(NewText("t1", "已通知群成员")),
		At:      &AtOptions{AtUserIDs: []string{"wangyi71", "lisi"}},
	}); err != nil {
		t.Fatalf("send: %v", err)
	}
	payload := decodePayload(t, transport.payload)
	extra := objectAt(t, payload, "message", "header", "extra")
	if _, exists := extra[SendSessionIDKey]; exists {
		t.Fatalf("sessionId must be absent: %v", extra)
	}
	at := objectAt(t, extra, "at")
	if at["atAll"] != false {
		t.Fatalf("atAll = %v", at["atAll"])
	}
	ids := stringList(t, at["atUserIds"], "at.atUserIds")
	if !reflect.DeepEqual(ids, []string{"wangyi71", "lisi"}) {
		t.Fatalf("atUserIds = %v", ids)
	}
}

func TestSendAtAlwaysEmitsBothFields(t *testing.T) {
	service, transport := newFakeService(sendSuccessResponse)
	if _, err := service.Send(context.Background(), SendRequest{
		GroupID: "group_2002",
		Content: NewContent(NewText("t1", "hi")),
		At:      &AtOptions{AtAll: true},
	}); err != nil {
		t.Fatalf("send: %v", err)
	}
	payload := decodePayload(t, transport.payload)
	at := objectAt(t, payload, "message", "header", "extra", "at")
	if at["atAll"] != true {
		t.Fatalf("atAll = %v", at["atAll"])
	}
	if ids := stringList(t, at["atUserIds"], "at.atUserIds"); len(ids) != 0 {
		t.Fatalf("atUserIds must be []: %v", ids)
	}
}

func TestSendSingleWithReplyBuildsHeaderExtra(t *testing.T) {
	service, transport := newFakeService(sendSuccessResponse)
	if _, err := service.Send(context.Background(), SendRequest{
		ToUser:  "user_1001",
		Content: NewContent(NewMarkdown("desc", "x")),
		Reply: &ReplyOptions{
			MessageID:  "1880207593545261334",
			Digest:     "请处理",
			SenderName: "wangyi71",
		},
	}); err != nil {
		t.Fatalf("send: %v", err)
	}
	payload := decodePayload(t, transport.payload)
	reply := objectAt(t, payload, "message", "header", "extra", "reply")
	if reply["messageId"] != "1880207593545261334" {
		t.Fatalf("messageId = %v", reply["messageId"])
	}
	if reply["digest"] != "请处理" || reply["senderName"] != "wangyi71" {
		t.Fatalf("reply = %v", reply)
	}
	if len(reply) != 3 {
		t.Fatalf("unexpected reply fields: %v", reply)
	}
}

func TestSendReplyOmitsEmptyDigestAndSenderName(t *testing.T) {
	service, transport := newFakeService(sendSuccessResponse)
	if _, err := service.Send(context.Background(), SendRequest{
		ToUser:  "user_1001",
		Content: NewContent(NewMarkdown("desc", "x")),
		Reply:   &ReplyOptions{MessageID: "m-1"},
	}); err != nil {
		t.Fatalf("send: %v", err)
	}
	payload := decodePayload(t, transport.payload)
	reply := objectAt(t, payload, "message", "header", "extra", "reply")
	if len(reply) != 1 {
		t.Fatalf("optional reply fields must be omitted: %v", reply)
	}
	if reply["messageId"] != "m-1" {
		t.Fatalf("messageId = %v", reply["messageId"])
	}
}

func TestSendAtReplyAndSessionIDAllPreserved(t *testing.T) {
	service, transport := newFakeService(sendSuccessResponse)
	if _, err := service.Send(context.Background(), SendRequest{
		GroupID:   "group_2002",
		SessionID: "session-1",
		Content:   NewContent(NewText("t1", "hi")),
		At:        &AtOptions{AtAll: false, AtUserIDs: []string{"wangyi71"}},
		Reply:     &ReplyOptions{MessageID: "1880207593545261334"},
	}); err != nil {
		t.Fatalf("send: %v", err)
	}
	payload := decodePayload(t, transport.payload)
	extra := objectAt(t, payload, "message", "header", "extra")
	if extra[SendSessionIDKey] != "session-1" {
		t.Fatalf("sessionId = %v", extra[SendSessionIDKey])
	}
	at := objectAt(t, extra, "at")
	if at["atAll"] != false {
		t.Fatalf("atAll = %v", at["atAll"])
	}
	if ids := stringList(t, at["atUserIds"], "at.atUserIds"); !reflect.DeepEqual(ids, []string{"wangyi71"}) {
		t.Fatalf("atUserIds = %v", ids)
	}
	reply := objectAt(t, extra, "reply")
	if reply["messageId"] != "1880207593545261334" {
		t.Fatalf("messageId = %v", reply["messageId"])
	}
	if len(extra) != 3 {
		t.Fatalf("unexpected header.extra fields: %v", extra)
	}
}

func TestSendWithoutAtReplyPayloadUnchanged(t *testing.T) {
	service, transport := newFakeService(sendSuccessResponse)
	if _, err := service.Send(context.Background(), SendRequest{
		ToUser:    "user_1001",
		SessionID: "session-1",
		Content:   NewContent(NewMarkdown("desc", "x")),
	}); err != nil {
		t.Fatalf("send: %v", err)
	}
	got := decodePayload(t, transport.payload)
	want := map[string]any{
		"message": map[string]any{
			"header": map[string]any{
				"toType":  SendToTypeSingle,
				"toId":    map[string]any{"toUser": "user_1001"},
				"msgType": SendMsgTypeInteractive,
				"role":    SendRoleRobot,
				"extra":   map[string]any{SendSessionIDKey: "session-1"},
			},
			"contents": map[string]any{
				"scheme": SchemeV1,
				"body": map[string]any{
					"children": []any{
						map[string]any{"type": ComponentTypeMarkdown, "id": "desc", "content": "x"},
					},
				},
			},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("payload changed without at/reply:\n got: %#v\nwant: %#v", got, want)
	}
}

func TestSendAtReplyValidationDoesNotSend(t *testing.T) {
	validContent := NewContent(NewMarkdown("desc", "x"))
	cases := []struct {
		name    string
		request SendRequest
	}{
		{
			name:    "blank at user id",
			request: SendRequest{GroupID: "g", Content: validContent, At: &AtOptions{AtUserIDs: []string{"ok", "  "}}},
		},
		{
			name:    "empty at user id",
			request: SendRequest{GroupID: "g", Content: validContent, At: &AtOptions{AtUserIDs: []string{""}}},
		},
		{
			name:    "missing reply message id",
			request: SendRequest{ToUser: "u", Content: validContent, Reply: &ReplyOptions{Digest: "d"}},
		},
		{
			name:    "blank reply message id",
			request: SendRequest{ToUser: "u", Content: validContent, Reply: &ReplyOptions{MessageID: " \t "}},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			service, transport := newFakeService(sendSuccessResponse)
			if _, err := service.Send(context.Background(), testCase.request); err == nil {
				t.Fatal("expected validation error")
			} else {
				var failure *DynamicCardError
				if !errors.As(err, &failure) || !failure.IsValidation() {
					t.Fatalf("error = %v, want validation DynamicCardError", err)
				}
			}
			if transport.calls != 0 {
				t.Fatalf("validation sent %d requests", transport.calls)
			}
		})
	}
}

func TestFormatReplyMessageID(t *testing.T) {
	got, err := FormatReplyMessageID(42)
	if err != nil || got != "42" {
		t.Fatalf("FormatReplyMessageID(42) = %q, %v", got, err)
	}
	got, err = FormatReplyMessageID(MaxSafeReplyMessageID)
	if err != nil || got != "9007199254740991" {
		t.Fatalf("FormatReplyMessageID(max safe) = %q, %v", got, err)
	}
	for _, value := range []int64{-1, MaxSafeReplyMessageID + 1, 1880207593545261334} {
		text, err := FormatReplyMessageID(value)
		if err == nil {
			t.Fatalf("FormatReplyMessageID(%d) = %q, want local rejection", value, text)
		}
		var failure *DynamicCardError
		if !errors.As(err, &failure) || !failure.IsValidation() {
			t.Fatalf("error = %v, want validation DynamicCardError", err)
		}
	}
}

func TestSendRawAtReplyStrongTypedWins(t *testing.T) {
	service, transport := newFakeService(sendSuccessResponse)
	if _, err := service.Send(context.Background(), SendRequest{
		ToUser:    "user_1001",
		SessionID: "session-1",
		Content:   NewContent(NewMarkdown("desc", "x")),
		At:        &AtOptions{AtAll: false, AtUserIDs: []string{"typed"}},
		Reply:     &ReplyOptions{MessageID: "typed-id", Digest: "typed-digest"},
		Raw: map[string]json.RawMessage{
			"message": json.RawMessage(`{
				"header": {"extra": {
					"at": {"atAll": true, "atUserIds": ["raw"], "rawAtFlag": true},
					"reply": {"messageId": "raw-id", "digest": "raw-digest", "senderName": "raw-sender"},
					"trace": "abc"
				}}
			}`),
		},
	}); err != nil {
		t.Fatalf("send: %v", err)
	}
	payload := decodePayload(t, transport.payload)
	extra := objectAt(t, payload, "message", "header", "extra")
	if extra[SendSessionIDKey] != "session-1" {
		t.Fatalf("raw overrode sessionId: %v", extra[SendSessionIDKey])
	}
	if extra["trace"] != "abc" {
		t.Fatalf("unknown raw extra field was dropped: %v", extra)
	}
	at := objectAt(t, extra, "at")
	if at["atAll"] != false {
		t.Fatalf("raw overrode at.atAll: %v", at["atAll"])
	}
	if ids := stringList(t, at["atUserIds"], "at.atUserIds"); !reflect.DeepEqual(ids, []string{"typed"}) {
		t.Fatalf("raw overrode at.atUserIds: %v", ids)
	}
	if at["rawAtFlag"] != true {
		t.Fatalf("unknown raw at field was dropped: %v", at)
	}
	reply := objectAt(t, extra, "reply")
	if reply["messageId"] != "typed-id" || reply["digest"] != "typed-digest" {
		t.Fatalf("raw overrode typed reply: %v", reply)
	}
	if reply["senderName"] != "raw-sender" {
		t.Fatalf("unknown raw reply field was dropped: %v", reply)
	}
}

func bodyATNodes(t *testing.T, payload map[string]any) []any {
	t.Helper()
	message := objectAt(t, payload, "message")
	body, ok := message["body"].([]any)
	if !ok {
		t.Fatalf("message.body is not an array: %T", message["body"])
	}
	return body
}

// AT-01: transport=body writes only message.body and never header.extra.at.
func TestSendAtTransportBodyOnly(t *testing.T) {
	service, transport := newFakeService(sendSuccessResponse)
	if _, err := service.Send(context.Background(), SendRequest{
		GroupID: "group_2002",
		Content: NewContent(NewText("t1", "hi")),
		At: &AtOptions{
			AtUserIDs:  []string{"wangyi71"},
			AtAgentIDs: []string{"1282"},
			Transport:  AtTransportBody,
		},
	}); err != nil {
		t.Fatalf("send: %v", err)
	}
	payload := decodePayload(t, transport.payload)
	header := objectAt(t, payload, "message", "header")
	if extra, exists := header["extra"]; exists {
		t.Fatalf("transport=body must not write header.extra: %v", extra)
	}
	nodes := bodyATNodes(t, payload)
	if len(nodes) != 1 {
		t.Fatalf("body AT nodes = %v", nodes)
	}
	node := nodes[0].(map[string]any)
	if node["type"] != "AT" || node["atall"] != false {
		t.Fatalf("body AT node = %v", node)
	}
	if ids := stringList(t, node["atuserids"], "atuserids"); !reflect.DeepEqual(ids, []string{"wangyi71"}) {
		t.Fatalf("atuserids = %v", ids)
	}
	if ids := stringList(t, node["atagentids"], "atagentids"); !reflect.DeepEqual(ids, []string{"1282"}) {
		t.Fatalf("atagentids = %v", ids)
	}
}

// AT-02: transport=both (and the default) writes header and body.
func TestSendAtTransportBoth(t *testing.T) {
	for _, transportValue := range []string{AtTransportBoth, ""} {
		service, transport := newFakeService(sendSuccessResponse)
		if _, err := service.Send(context.Background(), SendRequest{
			GroupID: "group_2002",
			Content: NewContent(NewText("t1", "hi")),
			At:      &AtOptions{AtUserIDs: []string{"wangyi71"}, Transport: transportValue},
		}); err != nil {
			t.Fatalf("send: %v", err)
		}
		payload := decodePayload(t, transport.payload)
		at := objectAt(t, payload, "message", "header", "extra", "at")
		if at["atAll"] != false {
			t.Fatalf("header at = %v", at)
		}
		nodes := bodyATNodes(t, payload)
		node := nodes[0].(map[string]any)
		if node["type"] != "AT" || node["atall"] != false {
			t.Fatalf("body AT node = %v", node)
		}
	}
}

// An atAgentIds-only declaration still writes the header member form.
func TestSendAtAgentIDsOnlyKeepsHeaderForm(t *testing.T) {
	service, transport := newFakeService(sendSuccessResponse)
	if _, err := service.Send(context.Background(), SendRequest{
		GroupID: "group_2002",
		Content: NewContent(NewText("t1", "hi")),
		At:      &AtOptions{AtAgentIDs: []string{"1282"}},
	}); err != nil {
		t.Fatalf("send: %v", err)
	}
	payload := decodePayload(t, transport.payload)
	at := objectAt(t, payload, "message", "header", "extra", "at")
	if at["atAll"] != false || len(stringList(t, at["atUserIds"], "at.atUserIds")) != 0 {
		t.Fatalf("header at = %v", at)
	}
	node := bodyATNodes(t, payload)[0].(map[string]any)
	if ids := stringList(t, node["atagentids"], "atagentids"); !reflect.DeepEqual(ids, []string{"1282"}) {
		t.Fatalf("atagentids = %v", ids)
	}
	if _, exists := node["atuserids"]; exists {
		t.Fatalf("empty atuserids must be omitted: %v", node)
	}
}

// AT-02b: atAll=true writes only {type, atall} to the body.
func TestSendAtAllBodyNodeOmitsIDs(t *testing.T) {
	service, transport := newFakeService(sendSuccessResponse)
	if _, err := service.Send(context.Background(), SendRequest{
		GroupID: "group_2002",
		Content: NewContent(NewText("t1", "hi")),
		At:      &AtOptions{AtAll: true},
	}); err != nil {
		t.Fatalf("send: %v", err)
	}
	payload := decodePayload(t, transport.payload)
	nodes := bodyATNodes(t, payload)
	node := nodes[0].(map[string]any)
	if len(node) != 2 || node["type"] != "AT" || node["atall"] != true {
		t.Fatalf("atAll body node = %v", node)
	}
}

// AT-03 / AT-04 / AT-05: local validation never sends a request.
func TestSendAtExtensionValidationDoesNotSend(t *testing.T) {
	validContent := NewContent(NewMarkdown("desc", "x"))
	elevenAgents := make([]string, 11)
	for i := range elevenAgents {
		elevenAgents[i] = "agent"
	}
	cases := []struct {
		name string
		at   *AtOptions
	}{
		{"atAll with members", &AtOptions{AtAll: true, AtUserIDs: []string{"u"}}},
		{"atAll with agents", &AtOptions{AtAll: true, AtAgentIDs: []string{"1282"}}},
		{"eleven agents", &AtOptions{AtAgentIDs: elevenAgents}},
		{"blank agent id", &AtOptions{AtAgentIDs: []string{"ok", "  "}}},
		{"empty agent id", &AtOptions{AtAgentIDs: []string{""}}},
		{"invalid transport", &AtOptions{AtUserIDs: []string{"u"}, Transport: "query"}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			service, transport := newFakeService(sendSuccessResponse)
			_, err := service.Send(context.Background(), SendRequest{
				GroupID: "g", Content: validContent, At: testCase.at,
			})
			if err == nil {
				t.Fatal("expected validation error")
			}
			var failure *DynamicCardError
			if !errors.As(err, &failure) || !failure.IsValidation() {
				t.Fatalf("error = %v, want validation DynamicCardError", err)
			}
			if transport.calls != 0 {
				t.Fatalf("validation sent %d requests", transport.calls)
			}
		})
	}
}

// AT-06: an existing raw body array is preserved and the AT node is appended;
// a non-array raw body is rejected when the SDK must write AT.
func TestSendAtTransportBodyAppendsRawBody(t *testing.T) {
	service, transport := newFakeService(sendSuccessResponse)
	if _, err := service.Send(context.Background(), SendRequest{
		GroupID: "group_2002",
		Content: NewContent(NewText("t1", "hi")),
		At:      &AtOptions{AtUserIDs: []string{"wangyi71"}, Transport: AtTransportBody},
		Raw: map[string]json.RawMessage{
			"message": json.RawMessage(`{"body":[{"type":"AT","atall":false,"atuserids":["raw-user"]}],"trace":"abc"}`),
		},
	}); err != nil {
		t.Fatalf("send: %v", err)
	}
	payload := decodePayload(t, transport.payload)
	nodes := bodyATNodes(t, payload)
	if len(nodes) != 2 {
		t.Fatalf("body nodes = %v", nodes)
	}
	first := nodes[0].(map[string]any)
	if ids := stringList(t, first["atuserids"], "raw atuserids"); !reflect.DeepEqual(ids, []string{"raw-user"}) {
		t.Fatalf("raw node was not preserved first: %v", first)
	}
	second := nodes[1].(map[string]any)
	if ids := stringList(t, second["atuserids"], "sdk atuserids"); !reflect.DeepEqual(ids, []string{"wangyi71"}) {
		t.Fatalf("sdk AT node was not appended: %v", second)
	}
	if message := objectAt(t, payload, "message"); message["trace"] != "abc" {
		t.Fatalf("raw message field was dropped: %v", message)
	}

	for name, rawBody := range map[string]string{
		"object": `{"body":{}}`,
		"string": `{"body":"x"}`,
	} {
		t.Run("non-array "+name, func(t *testing.T) {
			service, transport := newFakeService(sendSuccessResponse)
			_, err := service.Send(context.Background(), SendRequest{
				GroupID: "group_2002",
				Content: NewContent(NewText("t1", "hi")),
				At:      &AtOptions{AtUserIDs: []string{"wangyi71"}, Transport: AtTransportBody},
				Raw:     map[string]json.RawMessage{"message": json.RawMessage(rawBody)},
			})
			if err == nil {
				t.Fatal("expected validation error")
			}
			var failure *DynamicCardError
			if !errors.As(err, &failure) || !failure.IsValidation() {
				t.Fatalf("error = %v, want validation DynamicCardError", err)
			}
			if transport.calls != 0 {
				t.Fatalf("validation sent %d requests", transport.calls)
			}
		})
	}
}

// AT-07: no at and no raw body never emits message.body.
func TestSendWithoutAtOmitsMessageBody(t *testing.T) {
	service, transport := newFakeService(sendSuccessResponse)
	if _, err := service.Send(context.Background(), SendRequest{
		ToUser:    "user_1001",
		SessionID: "session-1",
		Content:   NewContent(NewMarkdown("desc", "x")),
	}); err != nil {
		t.Fatalf("send: %v", err)
	}
	payload := decodePayload(t, transport.payload)
	if _, exists := objectAt(t, payload, "message")["body"]; exists {
		t.Fatalf("message.body must be absent without at: %v", payload)
	}
}

// RS-01: messageId comes from data.data.partial.data.messageid.
func TestSendParsesMessageIDFromPartialData(t *testing.T) {
	response := `{
	  "code": "ok",
	  "data": {
	    "code": 0,
	    "errmsg": "success",
	    "data": {
	      "messageid": null,
	      "msgseqid": null,
	      "ctime": null,
	      "partial": {
	        "errcode": 0,
	        "errmsg": "ok",
	        "data": {"messageid": "1880346648999218812", "msgseqid": 300011132, "ctime": 1793238305149}
	      },
	      "extra": {"card_id": "card_nested", "secret": "s"}
	    }
	  }
	}`
	service, _ := newFakeService(response)
	ref, err := service.Send(context.Background(), SendRequest{
		ToUser: "u", Content: NewContent(NewMarkdown("desc", "x")),
	})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if ref.MessageID != "1880346648999218812" {
		t.Fatalf("messageId = %q", ref.MessageID)
	}
	if ref.MsgSeqID != "300011132" || ref.CTime != "1793238305149" {
		t.Fatalf("seq/ctime = %q / %q", ref.MsgSeqID, ref.CTime)
	}
	if ref.MsgKey != "" {
		t.Fatalf("msgkey = %q", ref.MsgKey)
	}
}

// RS-02: top-level fallback, and null never renders "null".
func TestSendMessageIDFallbackAndNull(t *testing.T) {
	cases := []struct {
		name     string
		response string
		want     string
		wantSeq  string
		wantTime string
	}{
		{
			name:     "top-level messageid",
			response: `{"code":"ok","data":{"code":0,"data":{"partial":{"data":{"messageid":null}},"messageid":"1880000000000000001","msgseqid":7,"ctime":8,"extra":{"card_id":"c"}}}}`,
			want:     "1880000000000000001", wantSeq: "7", wantTime: "8",
		},
		{
			name:     "top-level message_id",
			response: `{"code":"ok","data":{"code":0,"data":{"partial":{"data":{"messageid":null}},"message_id":"1880000000000000002","msg_seq_id":9,"c_time":10,"extra":{"card_id":"c"}}}}`,
			want:     "1880000000000000002", wantSeq: "9", wantTime: "10",
		},
		{
			name:     "partial msgid",
			response: `{"code":"ok","data":{"code":0,"data":{"partial":{"data":{"msgid":"1880000000000000003","msg_id":"1880000000000000004"}},"messageid":null,"extra":{"card_id":"c"}}}}`,
			want:     "1880000000000000003",
		},
		{
			name:     "all null",
			response: `{"code":"ok","data":{"code":0,"data":{"partial":{"data":{"messageid":null}},"messageid":null,"message_id":null,"extra":{"card_id":"c","secret":null}}}}`,
			want:     "",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			service, _ := newFakeService(testCase.response)
			ref, err := service.Send(context.Background(), SendRequest{
				ToUser: "u", Content: NewContent(NewMarkdown("desc", "x")),
			})
			if err != nil {
				t.Fatalf("send: %v", err)
			}
			if ref.MessageID != testCase.want {
				t.Fatalf("messageId = %q, want %q", ref.MessageID, testCase.want)
			}
			if testCase.want == "" && ref.MessageID == "null" {
				t.Fatal("null messageId must not become the string \"null\"")
			}
			if ref.MsgSeqID != testCase.wantSeq || ref.CTime != testCase.wantTime {
				t.Fatalf("seq/ctime = %q / %q", ref.MsgSeqID, ref.CTime)
			}
		})
	}
}

// RS-03: only partial.msgkey exists -> stringified fallback without precision loss.
func TestSendMessageIDFallsBackToMsgKey(t *testing.T) {
	service, _ := newFakeService(`{
	  "code": "ok",
	  "data": {"code": 0, "data": {"partial": {"msgkey": 1879549251012710400}, "extra": {"card_id": "c"}}}
	}`)
	ref, err := service.Send(context.Background(), SendRequest{
		ToUser: "u", Content: NewContent(NewMarkdown("desc", "x")),
	})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if ref.MessageID != "1879549251012710400" || ref.MsgKey != "1879549251012710400" {
		t.Fatalf("messageId = %q, msgKey = %q", ref.MessageID, ref.MsgKey)
	}
}
