package im

import (
	"context"
	"net/http"
	"testing"
	"time"

	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/internal/auth"
	internalruntime "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/internal/runtime"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/internal/testkit"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/internal/transport"
)

func TestSendGroupMessageLinkAndCommandRequestShapes(t *testing.T) {
	tests := []struct {
		name        string
		messageType string
		body        []GroupBody
		want        string
	}{
		{
			name:        "link",
			messageType: "TEXT",
			body:        []GroupBody{{Type: "LINK", Href: "https://example.test/docs", Label: "Open docs"}},
			want:        `{"message":{"header":{"toid":13222036,"totype":"GROUP","msgtype":"TEXT","clientmsgid":123,"role":"robot"},"body":[{"type":"LINK","href":"https://example.test/docs","label":"Open docs"}]}}`,
		},
		{
			name:        "command",
			messageType: "TEXT",
			body:        []GroupBody{{Type: "CMD", CommandName: "help", TargetAgentID: 2712}},
			want:        `{"message":{"header":{"toid":13222036,"totype":"GROUP","msgtype":"TEXT","clientmsgid":123,"role":"robot"},"body":[{"type":"CMD","commandname":"help","targetAgentId":2712}]}}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var requestBody []byte
			service := newMessageOperationsTestService(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/robot/msg/groupmsgsend" {
					t.Fatalf("route = %s", r.URL.Path)
				}
				requestBody = testkit.ReadRequestBody(t, r)
				testkit.WriteJSON(w, http.StatusOK, `{"code":"ok","data":{"errcode":0,"data":{"messageid":4,"msgseqid":5,"ctime":6}}}`)
			})

			result, err := service.SendGroupMessage(context.Background(), SendGroupMessageRequest{
				GroupID:         13222036,
				Type:            tt.messageType,
				Body:            tt.body,
				ClientMessageID: 123,
			})
			if err != nil {
				t.Fatalf("SendGroupMessage() error = %v", err)
			}
			if result.MessageID != 4 || result.MessageSequenceID != 5 || result.CreatedAtMillis != 6 {
				t.Fatalf("result = %#v", result)
			}
			testkit.AssertJSONEqual(t, requestBody, tt.want)
		})
	}
}

func TestSendGroupMessageRejectsInvalidLinkAndCommandBodies(t *testing.T) {
	tests := []struct {
		name    string
		request SendGroupMessageRequest
	}{
		{
			name: "link without href",
			request: SendGroupMessageRequest{
				GroupID: 1,
				Type:    "TEXT",
				Body:    []GroupBody{{Type: "LINK", Label: "missing URL"}},
			},
		},
		{
			name: "command without name",
			request: SendGroupMessageRequest{
				GroupID: 1,
				Type:    "TEXT",
				Body:    []GroupBody{{Type: "CMD", TargetAgentID: 2712}},
			},
		},
		{
			name: "command without target",
			request: SendGroupMessageRequest{
				GroupID: 1,
				Type:    "TEXT",
				Body:    []GroupBody{{Type: "CMD", CommandName: "help"}},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			service := newMessageOperationsTestService(t, func(w http.ResponseWriter, r *http.Request) {
				t.Fatalf("unexpected network request to %s", r.URL.Path)
			})
			if _, err := service.SendGroupMessage(context.Background(), tt.request); err == nil {
				t.Fatal("SendGroupMessage() error = nil, want validation error")
			}
		})
	}
}

func newMessageOperationsTestService(t *testing.T, handler http.HandlerFunc) *MessageService {
	t.Helper()
	server := testkit.ExtendedServer(handler)
	t.Cleanup(server.Close)
	now := func() time.Time { return time.UnixMilli(1700000000000) }
	client := transport.New(server.URL+"/api/v1", time.Second, time.Second, server.Client(), "sdk")
	tokens := auth.NewTokenManager(client, testkit.AppKey, testkit.Secret, 0, now)
	returnService := NewMessageService(client, tokens, internalruntime.NewMessageIDGenerator(now))
	return &returnService
}
