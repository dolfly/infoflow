package dynamiccard

import (
	"context"
	"encoding/json"
	"errors"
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
	if ref.MessageID != "" || ref.MsgSeqID != "" || ref.CTime != "" {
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
