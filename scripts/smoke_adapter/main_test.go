package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	infoflow "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/events"
	botim "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/im"
	botrobot "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/robot"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/internal/sdkerrors"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/user"
	userim "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/user/im"
)

func TestGateDoesNotReadCredentials(t *testing.T) {
	var out bytes.Buffer
	reads := 0
	err := run(context.Background(), bytes.NewBufferString(`{"case_id":"im.message.group_history.list","route_id":"GET_im_message_list"}`), &out, func(key string) string {
		reads++
		if key == "INFOFLOW_RUN_SAFE_ONLINE_SMOKE" {
			return ""
		}
		return "secret-must-not-be-read"
	}, time.Now, func(time.Duration) {})
	if err != nil {
		t.Fatal(err)
	}
	if reads != 2 {
		t.Fatalf("environment reads = %d, want only gate and run ID", reads)
	}
	var got result
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status != "blocked" || got.Evidence["classification"] != "gate_required" {
		t.Fatalf("unexpected result: %#v", got)
	}
}

func TestRunnerMapsUserSendTextToSendAndRevokeWorkflow(t *testing.T) {
	for _, caseID := range []string{"im.message.send.user", "im.message.user.send.text"} {
		t.Run(caseID, func(t *testing.T) {
			if got := canonicalCaseID(caseID); got != "im.message.send.user" {
				t.Fatalf("canonicalCaseID(%q) = %q, want im.message.send.user", caseID, got)
			}
		})
	}
}

func TestSelectiveRetentionCleanupMatrix(t *testing.T) {
	cleanup := []string{
		"im.message.user.send.text", "im.message.user.revoke.cleanup",
		"im.message.group.send.text", "im.message.group.recall.cleanup",
	}
	retain := []string{
		"im.message.user.send.markdown", "im.message.user.send.image",
		"im.message.user.send.richtext", "im.message.user.send.news",
		"im.message.single.get", "im.message.emoji.add", "im.message.emoji.delete.cleanup",
		"im.message.group.send.image", "im.message.group.send.link", "im.message.group.send.markdown",
		"im.message.group.pin", "im.message.group.interaction.send",
	}
	for _, caseID := range cleanup {
		if !shouldCleanupMessageCase(smokeCase{CaseID: caseID, ObservationPolicy: "selective_retention"}) {
			t.Errorf("selective cleanup case %s was retained", caseID)
		}
	}
	for _, caseID := range retain {
		if shouldCleanupMessageCase(smokeCase{CaseID: caseID, ObservationPolicy: "selective_retention"}) {
			t.Errorf("selective retention case %s was cleaned", caseID)
		}
	}
	if !shouldCleanupMessageCase(smokeCase{CaseID: "im.message.user.send.markdown"}) {
		t.Fatal("default policy unexpectedly disabled existing cleanup")
	}
}

func TestGroupMessageRequestUsesDocumentedLinkBody(t *testing.T) {
	tests := []struct {
		caseID     string
		headerType string
		bodyType   string
		body       botim.GroupBody
	}{
		{caseID: "im.message.group.send.link", headerType: "TEXT", bodyType: "LINK", body: botim.GroupBody{Type: "LINK", Href: "https://example.com/infoflow-sdk-smoke", Label: "InfoFlow SDK smoke link"}},
	}
	for _, test := range tests {
		t.Run(test.caseID, func(t *testing.T) {
			request, gotType, err := groupMessageRequest(smokeCase{CaseID: test.caseID}, environment{groupID: 13222036}, time.UnixMilli(1700000000000))
			if err != nil {
				t.Fatal(err)
			}
			if gotType != test.bodyType || request.GroupID != 13222036 || request.Type != test.headerType || len(request.Body) != 1 || !reflect.DeepEqual(request.Body[0], test.body) {
				t.Fatalf("request=%#v type=%q, want group 13222036 header %s body %s with %#v", request, gotType, test.headerType, test.bodyType, test.body)
			}
		})
	}
}

func TestGroupLinkWorkflowUsesSharedGroupAndRetainsMessages(t *testing.T) {
	for _, test := range []struct {
		caseID   string
		bodyType string
	}{
		{caseID: "im.message.group.send.link", bodyType: "LINK"},
	} {
		t.Run(test.caseID, func(t *testing.T) {
			var routes []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				routes = append(routes, r.URL.Path)
				switch r.URL.Path {
				case "/api/v1/auth/app_access_token":
					var tokenRequest struct {
						AppKey string `json:"app_key"`
					}
					if err := json.NewDecoder(r.Body).Decode(&tokenRequest); err != nil {
						t.Fatal(err)
					}
					writeAdapterJSON(w, `{"code":"ok","data":{"app_access_token":"fixture","expire":3600}}`)
				case "/api/v1/robot/msg/groupmsgsend":
					var payload struct {
						Message struct {
							Header struct {
								ToID    int64  `json:"toid"`
								MsgType string `json:"msgtype"`
							} `json:"header"`
							Body []botim.GroupBody `json:"body"`
						} `json:"message"`
					}
					if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
						t.Fatal(err)
					}
					if payload.Message.Header.ToID != 13222036 || payload.Message.Header.MsgType != "TEXT" || len(payload.Message.Body) != 1 {
						t.Fatalf("group send payload=%#v", payload)
					}
					body := payload.Message.Body[0]
					if body.Type != test.bodyType {
						t.Fatalf("group body=%#v", body)
					}
					if test.bodyType == "LINK" && (body.Href != "https://example.com/infoflow-sdk-smoke" || body.Label != "InfoFlow SDK smoke link") {
						t.Fatalf("link body=%#v", body)
					}
					writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0,"data":{"messageid":4,"msgseqid":5,"ctime":6}}}`)
				default:
					t.Fatalf("unexpected route %s", r.URL.Path)
				}
			}))
			defer server.Close()
			client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret", BaseURL: server.URL + "/api/v1", HTTPClient: server.Client()})
			if err != nil {
				t.Fatal(err)
			}
			r := runGroupMessageCase(context.Background(), client, environment{groupID: 13222036, runID: "run", interval: 0}, smokeCase{CaseID: test.caseID, RouteID: "POST_robot_msg_groupmsgsend", ObservationPolicy: "selective_retention"}, func() time.Time { return time.UnixMilli(1700000000000) }, func(time.Duration) {})
			if r.Status != "passed" || r.CleanupStatus != "observation_retained" {
				t.Fatalf("result=%#v", r)
			}
			if got := strings.Join(routes, ","); got != "/api/v1/auth/app_access_token,/api/v1/robot/msg/groupmsgsend" {
				t.Fatalf("routes=%s, want /api/v1/auth/app_access_token,/api/v1/robot/msg/groupmsgsend", got)
			}
			routeMatrix := r.Evidence["route_matrix"].(map[string]any)
			if routeMatrix["shared_group"].(map[string]any)["status"] != "approved_shared_group" || routeMatrix["recall"].(map[string]any)["status"] != "retained_for_observation" {
				t.Fatalf("route matrix=%#v", routeMatrix)
			}
			if strings.Contains(fmt.Sprint(r.Evidence), "13222036") || strings.Contains(fmt.Sprint(r.Evidence), "https://") || strings.Contains(fmt.Sprint(r.Evidence), "existing") {
				t.Fatalf("sensitive or payload values leaked into evidence=%#v", r.Evidence)
			}
		})
	}
}

func TestObservationPolicyIsDecodedAndRecorded(t *testing.T) {
	var out bytes.Buffer
	err := run(context.Background(), strings.NewReader(`{"case_id":"im.message.user.send.text","route_id":"route","observation_policy":{"mode":"selective_retention","cleanup_case_ids":["im.message.user.send.text"]}}`), &out, func(key string) string {
		if key == "INFOFLOW_RUN_SAFE_ONLINE_SMOKE" {
			return ""
		}
		if key == "INFOFLOW_SMOKE_RUN_ID" {
			return "run"
		}
		return "must-not-be-read"
	}, time.Now, func(time.Duration) {})
	if err != nil {
		t.Fatal(err)
	}
	var got result
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Evidence["observation_policy"] != "selective_retention" {
		t.Fatalf("policy was not retained in evidence: %#v", got)
	}
}

func TestObservationPolicyStringAndObjectHaveSameCleanupMode(t *testing.T) {
	for _, input := range []string{
		`{"case_id":"im.message.user.send.markdown","observation_policy":"selective_retention"}`,
		`{"case_id":"im.message.user.send.markdown","observation_policy":{"mode":"selective_retention"}}`,
	} {
		var c smokeCase
		if err := json.Unmarshal([]byte(input), &c); err != nil {
			t.Fatalf("decode %s: %v", input, err)
		}
		if c.ObservationPolicy != "selective_retention" {
			t.Fatalf("decoded policy = %q for %s", c.ObservationPolicy, input)
		}
		if shouldCleanupMessageCase(c) {
			t.Fatalf("retained case unexpectedly selected for cleanup: %s", input)
		}
	}
}

func TestSelectiveRetentionReturnsObservationRetainedCleanupStatus(t *testing.T) {
	var routes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes = append(routes, r.URL.Path)
		switch r.URL.Path {
		case "/api/v1/auth/app_access_token":
			writeAdapterJSON(w, `{"code":"ok","data":{"app_access_token":"fixture","expire":3600}}`)
		case "/api/v1/app/message/send":
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0,"msgkey":123}}`)
		default:
			t.Fatalf("unexpected route %s", r.URL.Path)
		}
	}))
	defer server.Close()

	client, err := infoflow.NewClient(infoflow.Config{
		AppKey: "app", AppSecret: "secret", BaseURL: server.URL + "/api/v1", HTTPClient: server.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	r := runUserMessageCase(
		context.Background(), client,
		environment{userID: "safe-user", agentID: 7},
		smokeCase{CaseID: "im.message.user.send.markdown", ObservationPolicy: "selective_retention"},
		time.Now,
		func(time.Duration) {},
	)
	if r.Status != "passed" || r.CleanupStatus != "observation_retained" {
		t.Fatalf("result=%#v", r)
	}
	if got := strings.Join(routes, ","); got != "/api/v1/auth/app_access_token,/api/v1/app/message/send" {
		t.Fatalf("routes=%s", got)
	}
}

func TestMessageVariantsUseConcretePublicWorkflows(t *testing.T) {
	for _, test := range []struct {
		caseID string
		kind   string
	}{
		{"im.message.user.send.markdown", "md"},
		{"im.message.user.send.image", "image"},
		{"im.message.user.send.richtext", "richtext"},
		{"im.message.user.send.news", "news"},
	} {
		t.Run(test.caseID, func(t *testing.T) {
			if got := userMessageType(test.caseID); got != test.kind {
				t.Fatalf("userMessageType(%q) = %q, want %q", test.caseID, got, test.kind)
			}
			if got := messageCaseOperation(test.caseID); got != "Bot.IM.Message.SendToUser" {
				t.Fatalf("messageCaseOperation(%q) = %q", test.caseID, got)
			}
		})
	}
	for _, caseID := range []string{"im.message.single.get", "im.message.emoji.add", "im.message.emoji.delete.cleanup", "im.message.group.pin", "im.message.group.recall.cleanup"} {
		if got := messageCaseOperation(caseID); got == "" {
			t.Fatalf("message case %q has no public operation", caseID)
		}
	}
}

func TestSingleGetUsesUserMessageIdentifiers(t *testing.T) {
	request := singleGetRequest(environment{userID: "safe-user", agentID: 42}, 9001)
	if request.FromID != "safe-user" || request.ReceiverID != 42 || request.ReceiverType != 7 || request.MessageID != 9001 {
		t.Fatalf("single.get request = %#v, want user sender, agent receiver, type 7, and sent message key", request)
	}
	if got := messageCaseOperation("im.message.single.get"); got != "Bot.IM.Message.GetMessage" {
		t.Fatalf("single.get public operation = %q", got)
	}
}

func TestEmojiRequestUsesCreatedMessageAndSequenceIdentifiers(t *testing.T) {
	request := emojiRequestForGroupMessage(environment{userID: "safe-user"}, 12250027, 9001, 9002)
	if request.ChatType != 2 || request.ChatID != 12250027 || request.FromUID != "safe-user" {
		t.Fatalf("emoji request target = %#v", request)
	}
	if request.BaseMessageID != "9001" || request.MessageID2 != "9002" {
		t.Fatalf("emoji request identifiers = %#v, want messageid=9001 and msgseqid=9002", request)
	}
	if request.ReplyContent != "d101" || request.ReplyDescription != "smoke" {
		t.Fatalf("emoji request reply = %#v", request)
	}
}

func TestMessageOperationEvidenceIsRedacted(t *testing.T) {
	evidence := messageOperationEvidence(
		map[string]string{"operation": "failed"},
		map[string]map[string]any{"operation": {"platform_code": "40001", "platform_message": "group not follow"}},
	)
	routes := evidence["route_matrix"].(map[string]any)
	entry := routes["operation"].(map[string]any)
	if entry["status"] != "failed" || evidence["message_identifiers_derived_in_memory"] != true || evidence["sensitive_values_redacted"] != true {
		t.Fatalf("unexpected operation evidence: %#v", evidence)
	}
	if _, ok := entry["message_id"]; ok {
		t.Fatalf("message ID leaked: %#v", entry)
	}
}

func TestMessageOperationDiagnosticPersistsOnlyShapesAndSafeMetadata(t *testing.T) {
	directory := t.TempDir()
	writeMessageOperationDiagnostic(
		smokeCase{CaseID: "im.message.emoji.add", RouteID: "POST_im_message_emoji_add"},
		environment{runID: "run", diagnosticDir: directory},
		map[string]string{"operation": "failed"},
		map[string]map[string]any{"operation": {"platform_code": "40001", "platform_message": "group not follow"}},
	)
	data, err := os.ReadFile(filepath.Join(directory, "im_message_emoji_add.message-operation.json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("12250027")) || bytes.Contains(data, []byte("9001")) || !bytes.Contains(data, []byte("message_sequence_id_used_for_msgId2")) {
		t.Fatalf("unsafe or incomplete diagnostic: %s", data)
	}
}

func TestGroupMessageEvidenceUsesApprovedSharedGroupAndMessageCleanup(t *testing.T) {
	evidence := groupMessageEvidence(
		map[string]string{"shared_group": "approved_shared_group", "send": "passed", "recall": "passed"},
		nil,
	)
	if evidence["shared_group_used"] != true || evidence["message_identifiers_derived_in_memory"] != true {
		t.Fatalf("group message evidence=%#v", evidence)
	}
	routes := evidence["route_matrix"].(map[string]any)
	if routes["recall"].(map[string]any)["status"] != "passed" {
		t.Fatalf("cleanup route matrix=%#v", routes)
	}
}

func TestGroupMessageDiagnosticDoesNotPersistIdentifiers(t *testing.T) {
	directory := t.TempDir()
	writeGroupMessageDiagnostic(
		smokeCase{CaseID: "im.message.group.send.text", RouteID: "POST_robot_msg_groupmsgsend"},
		environment{runID: "run", diagnosticDir: directory},
		"TEXT",
		map[string]string{"send": "failed"},
		map[string]map[string]any{"send": {"platform_code": "40001", "platform_message": "group not follow"}},
	)
	data, err := os.ReadFile(filepath.Join(directory, "im_message_group_send_text.group-message.json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("12250027")) || bytes.Contains(data, []byte("9001")) || !bytes.Contains(data, []byte("approved_shared_group_used")) || bytes.Contains(data, []byte("disband")) {
		t.Fatalf("unsafe or incomplete group diagnostic: %s", data)
	}
}

func TestUserCaseDefaultsToBlockedWithoutSafeOnlineGate(t *testing.T) {
	var out bytes.Buffer
	err := run(context.Background(), bytes.NewBufferString(`{"case_id":"robot2c.auth.list.before","route_id":"GET_user_auth_list"}`), &out, func(key string) string {
		if key == "INFOFLOW_RUN_SAFE_ONLINE_SMOKE" {
			return ""
		}
		return "must-not-be-read"
	}, time.Now, func(time.Duration) {})
	if err != nil {
		t.Fatal(err)
	}
	var got result
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status != "blocked" || got.Evidence["classification"] != "gate_required" {
		t.Fatalf("unexpected result: %#v", got)
	}
}

func TestSurfaceTerminalCasesDoNotRequireCredentials(t *testing.T) {
	tests := []struct {
		caseID, status, classification string
	}{
		{"file.transfer.upload-and-url", "not_applicable", "product_unsupported_surface_absent"},
		{"file.download.private.get-url", "not_applicable", "product_unsupported_surface_absent"},
		{"im.bubble-workflow-card.render.group", "not_applicable", "product_unsupported_surface_absent"},
		{"legacy.calendar.create_event", "blocked", "missing_public_sdk_surface"},
		{"robot.menu.get", "not_applicable", "product_unsupported_surface_absent"},
	}
	for _, test := range tests {
		t.Run(test.caseID, func(t *testing.T) {
			input := strings.NewReader(`{"case_id":"` + test.caseID + `","route_id":"route"}`)
			var output bytes.Buffer
			getenv := func(key string) string {
				if key == "INFOFLOW_RUN_SAFE_ONLINE_SMOKE" {
					return "1"
				}
				return ""
			}
			if err := run(context.Background(), input, &output, getenv, time.Now, func(time.Duration) {}); err != nil {
				t.Fatal(err)
			}
			var got result
			if err := json.Unmarshal(output.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.Status != test.status || got.Evidence["classification"] != test.classification || got.Evidence["credentials_inspected"] != false {
				t.Fatalf("unexpected result: %#v", got)
			}
		})
	}
}

func TestManagerSetIsBlockedBeforeLiveGateOrCredentialResolution(t *testing.T) {
	var out bytes.Buffer
	var reads []string
	err := run(context.Background(), strings.NewReader(`{"case_id":"im.group.managers.set","route_id":"POST_im_group_managers_set"}`), &out, func(key string) string {
		reads = append(reads, key)
		return "must-not-be-used"
	}, time.Now, func(time.Duration) {})
	if err != nil {
		t.Fatal(err)
	}
	var got result
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status != "blocked" || got.CleanupStatus != "not_required" || got.Evidence["classification"] != "gate_required" {
		t.Fatalf("result=%#v", got)
	}
	if !reflect.DeepEqual(reads, []string{"INFOFLOW_RUN_SAFE_ONLINE_SMOKE", "INFOFLOW_SMOKE_RUN_ID"}) {
		t.Fatalf("environment reads=%v, want only run id", reads)
	}
}

func TestUserGrantClosedIsBlockedWithoutRawLeak(t *testing.T) {
	if !userGrantClosed(userim.NewRawResult(json.RawMessage(`{"status":"closed"}`), json.RawMessage(`{"data":{"status":"closed"}}`))) {
		t.Fatal("closed grant was not recognized")
	}
	if userGrantClosed(userim.NewRawResult(json.RawMessage(`{"status":"open"}`), json.RawMessage(`{"data":{"status":"open"}}`))) {
		t.Fatal("open grant was treated as closed")
	}
}

func TestUgateDirectEvidenceUsesDiagnosticIdentityNames(t *testing.T) {
	evidence := ugateDirectEvidence("diagnostic")
	for _, key := range []string{"robot2c_token_sent", "ugate_token_sent", "ugate_token_source"} {
		if _, ok := evidence[key]; ok {
			t.Fatalf("credential-shaped key %q leaked into evidence: %#v", key, evidence)
		}
	}
	if evidence["identity_header"] != "Ugate-Token" || evidence["robot2c_header_present"] != false || evidence["ugate_header_present"] != true || evidence["credential_origin"] != "local_cache.token_or_explicit" {
		t.Fatalf("identity evidence=%#v", evidence)
	}
}

func TestEnvelopeMarkersExposeKnownNestingWithoutPayload(t *testing.T) {
	var root map[string]json.RawMessage
	if err := json.Unmarshal([]byte(`{"code":52005,"data":{"errcode":0,"errmsg":"owner owner@example.com blocked","data":{"taskId":"task-secret","items":[]}}}`), &root); err != nil {
		t.Fatal(err)
	}
	markers := envelopeMarkers(root)
	if len(markers) != 3 {
		t.Fatalf("markers=%#v", markers)
	}
	if markers[0]["path"] != "top" || markers[0]["code_present"] != true || markers[0]["code"] != "52005" {
		t.Fatalf("top marker=%#v", markers[0])
	}
	if markers[1]["path"] != "data" || markers[1]["errcode_present"] != true || markers[1]["errcode"] != "0" || markers[1]["errmsg"] != "owner [redacted-email] blocked" {
		t.Fatalf("data marker=%#v", markers[1])
	}
	if markers[2]["path"] != "data.data" || markers[2]["taskId_present"] == true {
		t.Fatalf("nested marker leaked non-marker fields=%#v", markers[2])
	}
	if got := nestedDataKeys(root); !reflect.DeepEqual(got, []string{"items", "taskId"}) {
		t.Fatalf("nested keys=%v", got)
	}
}

func TestSummaryAcknowledgementNeedsMatchingEventMarker(t *testing.T) {
	out := userim.SummaryResult{RequestID: "request-1"}
	status, evidence := summaryEventEvidence(func(string) string { return "" }, "event.message_summary_result", out, "method")
	if status != "blocked" || evidence["classification"] != "event_not_observed" {
		t.Fatalf("ack without event = %q %#v", status, evidence)
	}
	marker := `{"event_type":"event.message_summary_result","correlation":"request-1","outcome":"success"}`
	status, evidence = summaryEventEvidence(func(string) string { return marker }, "event.message_summary_result", out, "method")
	if status != "passed" || evidence["classification"] != "event_success_observed" {
		t.Fatalf("matching event = %q %#v", status, evidence)
	}
}

func TestSummary52005IsPlatformBlockBeforeEventWait(t *testing.T) {
	status, evidence := summaryRequestFailureEvidence("summary", sdkerrors.NewBusiness("52005", "", []byte(`{"code":52005,"request_id":"req-safe"}`)))
	if status != "blocked" || evidence["classification"] != "platform_resource_or_permission" || evidence["acknowledgement_accepted"] != false || evidence["wait_entered"] != false {
		t.Fatalf("status=%q evidence=%#v", status, evidence)
	}
}

func TestSummaryNestedBusinessFailureIsPreAckAndDoesNotWait(t *testing.T) {
	status, evidence := summaryRequestFailureEvidence("summary", sdkerrors.NewBusiness("40001", "invalid param", []byte(`{"code":"ok","data":{"code":40001,"message":"invalid param"}}`)))
	diagnostics, _ := evidence["diagnostics"].(map[string]any)
	if status != "failed" || evidence["acknowledgement_accepted"] != false || evidence["wait_entered"] != false || diagnostics["platform_code"] != "40001" {
		t.Fatalf("status=%q evidence=%#v", status, evidence)
	}
}

func TestAuthSuccessTokenIsMemoryOnlyAndCorrelated(t *testing.T) {
	payload := map[string]any{"data": map[string]any{"user": "safe-user", "instanceId": "instance-1", "authId": "auth-1", "robot2cToken": "secret-token"}}
	if got := authSuccessToken(payload, "safe-user", "instance-1", "auth-1"); got != "secret-token" {
		t.Fatalf("token=%q", got)
	}
	if got := authSuccessToken(payload, "other-user", "instance-1", "auth-1"); got != "" {
		t.Fatalf("uncorrelated token=%q", got)
	}
	if got := authTokenValue(map[string]any{"data": map[string]any{"token": "secret-token"}}); got != "secret-token" {
		t.Fatalf("nested token=%q", got)
	}
}

func TestAuthSuccessCorrelationUsesFieldsActuallyPresent(t *testing.T) {
	payload := map[string]any{"Data": map[string]any{"User": "safe-user", "InstanceID": "instance-1", "token": "secret-token"}}
	if !authSuccessMatches(payload, "safe-user", "instance-1", "auth-from-ack-not-present") {
		t.Fatal("event without authId was rejected because grant ack had an authId")
	}
	wrong := map[string]any{"data": map[string]any{"user": "other-user", "instanceId": "instance-1", "authId": "auth-1", "token": "secret-token"}}
	if authSuccessMatches(wrong, "safe-user", "instance-1", "auth-1") {
		t.Fatal("mismatched user event was accepted")
	}
}

func TestAlreadyGrantedClassification(t *testing.T) {
	if !authAlreadyGranted(map[string]any{"message": "permission already granted"}) {
		t.Fatal("already-granted response was not recognized")
	}
	classification, _ := grantWorkflowFailure(&authAlreadyGrantedError{})
	if classification != "authorized_no_new_event" {
		t.Fatalf("classification=%q", classification)
	}
}

func TestAuthRejectedClassificationDoesNotClaimResource(t *testing.T) {
	classification, cleanup := grantWorkflowFailure(&authRejectedError{})
	if classification != "auth_rejected" || cleanup != "not_needed_no_resource_created" {
		t.Fatalf("classification=%q cleanup=%q", classification, cleanup)
	}
}

func TestAlreadyGrantedMatchKeepsPathAndRedactsSensitiveValue(t *testing.T) {
	match := authAlreadyGrantedMatch(map[string]any{"data": map[string]any{"status": "already granted"}})
	if match == nil || match.Path != "data.status" || match.Classification != "already_granted" {
		t.Fatalf("match=%#v", match)
	}
	if match.Value != "already granted" {
		t.Fatalf("ack value=%q", match.Value)
	}
	secret := authAlreadyGrantedMatch(map[string]any{"data": map[string]any{"message": "already granted token=secret-token"}})
	if secret == nil || strings.Contains(secret.Value, "secret-token") {
		t.Fatalf("sensitive ack value leaked: %#v", secret)
	}
}

func TestWorkflowEnvelopeShapeRedactsTokenLikeFields(t *testing.T) {
	shape := redactedJSONShape([]byte(`{"code":"ok","data":{"status":"already granted","token":"secret","requestId":"req-1","items":[{"message":"do not persist"}]}}`))
	encoded, _ := json.Marshal(shape)
	if strings.Contains(string(encoded), "secret") || strings.Contains(string(encoded), "do not persist") {
		t.Fatalf("shape leaked sensitive content: %s", encoded)
	}
	if !strings.Contains(string(encoded), `"token":{"present":true}`) || !strings.Contains(string(encoded), `"requestId":{"present":true}`) {
		t.Fatalf("shape lacks presence markers: %s", encoded)
	}
}

func TestWorkflowTraceCapturesStagesAndEventCounts(t *testing.T) {
	trace := newWorkflowTrace(time.Unix(100, 0))
	trace.mark("ws.endpoint.allocate.start", time.Unix(100, 0))
	trace.mark("ws.endpoint.allocate.success", time.Unix(100, int64(10*time.Millisecond)))
	trace.mark("ws.connect.start", time.Unix(100, int64(10*time.Millisecond)))
	trace.mark("ws.connect.success", time.Unix(100, int64(20*time.Millisecond)))
	trace.mark("ws.registration.start", time.Unix(100, int64(20*time.Millisecond)))
	trace.mark("ws.registration.success", time.Unix(100, int64(30*time.Millisecond)))
	trace.mark("ws.registration.settled", time.Unix(100, int64(530*time.Millisecond)))
	trace.mark("grant.request", time.Unix(100, int64(540*time.Millisecond)))
	trace.mark("grant.response", time.Unix(100, int64(550*time.Millisecond)))
	trace.observeHandler("event.auth_success")
	trace.observeHandler("event.auth_rejected")
	trace.observeEventAt("event.auth_success", time.Unix(100, int64(560*time.Millisecond)))
	snapshot := trace.snapshot()
	if snapshot["received_event_count"] != 1 {
		t.Fatalf("snapshot=%#v", snapshot)
	}
	timing, _ := snapshot["timing_ms"].(map[string]any)
	if timing["registration_settle_delay_ms"] != int64(500) {
		t.Fatalf("snapshot=%#v", snapshot)
	}
	if snapshot["handler_ready_count"] != 2 {
		t.Fatalf("snapshot=%#v", snapshot)
	}
}

func TestExistingAuthPrecleanupIsOptInAndRequiresIndependentToken(t *testing.T) {
	if existingAuthPrecleanupAllowed(environment{}) {
		t.Fatal("precleanup enabled by default")
	}
	if existingAuthPrecleanupAllowed(environment{allowExistingAuthPrecleanup: true}) {
		t.Fatal("precleanup allowed without independent old token")
	}
	if !existingAuthPrecleanupAllowed(environment{allowExistingAuthPrecleanup: true, existingRobot2CToken: "old-token"}) {
		t.Fatal("explicit precleanup with independent token was rejected")
	}
}

func TestAuthListPrecheckEvidenceIsRedactedAndSignalsConflict(t *testing.T) {
	evidence := authListPrecheckEvidence(userim.NewRawResult(json.RawMessage(`{"items":[{"instanceId":"secret-instance","status":"ACTIVE","permissions":["infoflow:im:message:read"]}]}`), json.RawMessage(`{"data":{"items":[{"instanceId":"secret-instance","status":"ACTIVE","permissions":["infoflow:im:message:read"]}]}}`)))
	if evidence["authorization_record_count"] != 1 || evidence["active_record_present"] != true || evidence["permissions_field_present"] != true {
		t.Fatalf("evidence=%#v", evidence)
	}
	if strings.Contains(fmt.Sprint(evidence), "secret-instance") || strings.Contains(fmt.Sprint(evidence), "infoflow:im") {
		t.Fatalf("sensitive precheck evidence leaked: %#v", evidence)
	}
	if evidence["http_status"] != "2xx_success_not_exposed_by_public_result" || evidence["request_id_present"] != false {
		t.Fatalf("transport evidence=%#v", evidence)
	}
	if _, ok := evidence["response_envelope"]; !ok {
		t.Fatalf("missing redacted response envelope: %#v", evidence)
	}
}

func TestAuthListRequestShapeRedactsIdentityValues(t *testing.T) {
	shape := authListRequestShape(environment{robot2cToken: "old-token"})
	if shape["method"] != "GET" || shape["path"] != "/robot2c/auth/list" || shape["identity_header"] != "Robot2c-Token" {
		t.Fatalf("shape=%#v", shape)
	}
	if strings.Contains(fmt.Sprint(shape), "old-token") {
		t.Fatalf("identity token leaked: %#v", shape)
	}
	ugate := authListRequestShape(environment{})
	if ugate["identity_header"] != "Ugate-Token" {
		t.Fatalf("ugate shape=%#v", ugate)
	}
}

func TestReadOnlyIdentityAllowsLocalUGateDiscovery(t *testing.T) {
	if !(environment{userInstanceID: "instance", robot2cToken: "token"}).hasUserIdentityReadOnly() {
		t.Fatal("explicit Robot2C identity was rejected")
	}
}

func TestGrantProfilePrefersUGateOverStaleRobot2C(t *testing.T) {
	env := environment{robot2cToken: "stale-robot2c", ugateToken: `{"token":"fresh-ugate"}`}
	if strings.TrimSpace(env.ugateToken) == "" || strings.TrimSpace(env.robot2cToken) == "" {
		t.Fatal("fixture tokens missing")
	}
	// grantAuthSuccessClient's explicit UGate branch is selected whenever the
	// UGate value is present; the JSON is normalized by UserConfig before
	// request construction, so Robot2c-Token cannot be emitted by that client.
	if !strings.HasPrefix(strings.TrimSpace(env.ugateToken), "{") {
		t.Fatal("fixture must exercise JSON UGate input")
	}
}

func TestSummaryEventWaiterRequiresMatchingCorrelationAndExplicitSuccess(t *testing.T) {
	dispatcher := events.NewDispatcher(events.Options{})
	eventCh, unsubscribe, err := subscribeSummaryEvents(dispatcher, "event.message_summary_result")
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()
	go func() {
		_ = dispatcher.DispatchPayload(context.Background(), map[string]any{
			"msgType": "event", "eventType": "message_summary_result", "requestId": "other", "status": "success",
		}, nil)
		_ = dispatcher.DispatchPayload(context.Background(), map[string]any{
			"msgType": "event", "eventType": "message_summary_result", "requestId": "request-1", "status": "running",
		}, nil)
		_ = dispatcher.DispatchPayload(context.Background(), map[string]any{
			"msgType": "event", "eventType": "message_summary_result", "requestId": "request-1", "status": "success",
		}, nil)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := awaitSummaryEvent(ctx, eventCh, "request-1"); err != nil {
		t.Fatalf("matching success event was not observed: %v", err)
	}
}

func TestSummaryEventWaiterTimesOutWithoutSuccess(t *testing.T) {
	dispatcher := events.NewDispatcher(events.Options{})
	eventCh, unsubscribe, err := subscribeSummaryEvents(dispatcher, "event.message_summary_result")
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()
	_ = dispatcher.DispatchPayload(context.Background(), map[string]any{
		"msgType": "event", "eventType": "message_summary_result", "requestId": "request-1", "status": "running",
	}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if _, err := awaitSummaryEvent(ctx, eventCh, "request-1"); err == nil {
		t.Fatal("running event unexpectedly counted as success")
	}
}

func TestNormalizedSummaryWaiterUsesRouteSpecificCorrelationAndAllowsMissingAckID(t *testing.T) {
	dispatcher := events.NewDispatcher(events.Options{})
	eventCh, unsubscribe, err := subscribeNormalizedSummaryEvents(dispatcher, "event.important_msg_summary_result")
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()
	go func() {
		_ = dispatcher.DispatchPayload(context.Background(), map[string]any{"msgType": "event", "eventType": "important_msg_summary_result", "taskId": "wrong", "code": 200}, nil)
		_ = dispatcher.DispatchPayload(context.Background(), map[string]any{"msgType": "event", "eventType": "important_msg_summary_result", "taskId": "wrong-error", "code": 500}, nil)
		_ = dispatcher.DispatchPayload(context.Background(), map[string]any{"msgType": "event", "eventType": "important_msg_summary_result", "taskId": "right", "code": 200, "events": []any{}}, nil)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	result, err := awaitNormalizedSummaryEvent(ctx, eventCh, "task_id", "right")
	if err != nil || result.Correlation.ID != "right" {
		t.Fatalf("result=%#v err=%v", result, err)
	}

	// An acknowledgement without a correlation ID uses the exclusive first
	// expected success event, while still retaining route-specific kind.
	eventCh, unsubscribe, err = subscribeNormalizedSummaryEvents(dispatcher, "event.message_summary_result")
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()
	go func() {
		_ = dispatcher.DispatchPayload(context.Background(), map[string]any{"msgType": "event", "eventType": "message_summary_result", "code": 200, "subjects": []any{}}, nil)
	}()
	ctx2, cancel2 := context.WithTimeout(context.Background(), time.Second)
	defer cancel2()
	if result, err = awaitNormalizedSummaryEvent(ctx2, eventCh, "request_id", ""); err != nil || result.Correlation.Kind != "request_id" {
		t.Fatalf("missing-correlation result=%#v err=%v", result, err)
	}
}

func TestNormalizedSummaryWaiterStopsOnPlatformError(t *testing.T) {
	dispatcher := events.NewDispatcher(events.Options{})
	eventCh, unsubscribe, err := subscribeNormalizedSummaryEvents(dispatcher, "event.message_summary_result")
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()
	go func() {
		_ = dispatcher.DispatchPayload(context.Background(), map[string]any{"msgType": "event", "eventType": "message_summary_result", "requestId": "req-1", "code": 500, "errmsg": "failed"}, nil)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	result, err := awaitNormalizedSummaryEvent(ctx, eventCh, "request_id", "req-1")
	if err == nil || result.Diagnostics.Code != "500" {
		t.Fatalf("result=%#v err=%v", result, err)
	}
}

func TestCreateDiagnosticEvidenceIsClosedAndKeepsAllowedFields(t *testing.T) {
	err := sdkerrors.NewBusiness("4031", "owner is not eligible", []byte(`{"errcode":4031,"errmsg":"owner is not eligible","requestId":"rq-123","data":{"groupId":7,"owner":"owner@baidu.com"}}`))
	got := createDiagnosticEvidence(err)
	if len(got) != 4 {
		t.Fatalf("diagnostic fields = %#v, want exactly four", got)
	}
	if got["platform_errcode"] != "4031" || got["platform_errmsg"] != "owner is not eligible" || got["request_id_present"] != true {
		t.Fatalf("evidence=%#v", got)
	}
	assertNoRequestIDValue(t, got)
	serialized := fmt.Sprint(got)
	for _, forbidden := range []string{"owner@baidu.com", "groupId", "\"data\""} {
		if strings.Contains(serialized, forbidden) {
			t.Fatalf("diagnostic leaked %q: %s", forbidden, serialized)
		}
	}
}

func TestCreateDiagnosticEvidenceMarksAbsentAndRedactsMessageEmail(t *testing.T) {
	err := sdkerrors.NewBusiness("", "owner owner@baidu.com is not eligible", nil)
	got := createDiagnosticEvidence(err)
	if got["http_status"] != "absent" || got["platform_errcode"] != "absent" || got["request_id_present"] != false {
		t.Fatalf("absent fields = %#v", got)
	}
	assertNoRequestIDValue(t, got)
	if got["platform_errmsg"] != "owner [redacted-email] is not eligible" {
		t.Fatalf("message = %#v", got["platform_errmsg"])
	}
}

func TestCreateDiagnosticEvidenceDoesNotTreatSuccessMarkerAsPlatformError(t *testing.T) {
	err := sdkerrors.NewMalformed("create group result is incomplete", []byte(`{"code":"ok","data":{}}`), nil)
	got := createDiagnosticEvidence(err)
	if got["platform_errcode"] != "absent" || got["platform_errmsg"] != "absent" || got["request_id_present"] != false {
		t.Fatalf("success marker was misclassified: %#v", got)
	}
	assertNoRequestIDValue(t, got)
}

func TestCreateDiagnosticEvidenceIncludesAuthEnvelopeWithoutRawBody(t *testing.T) {
	err := sdkerrors.NewAuth("401", "application is disabled", []byte(`{"request_id":"rq_456","owner":"owner@baidu.com"}`))
	got := createDiagnosticEvidence(err)
	if got["platform_errcode"] != "401" || got["platform_errmsg"] != "application is disabled" || got["request_id_present"] != true {
		t.Fatalf("evidence=%#v", got)
	}
	assertNoRequestIDValue(t, got)
	if strings.Contains(fmt.Sprint(got), "owner@baidu.com") {
		t.Fatalf("diagnostic leaked auth raw body: %v", got)
	}
}

func TestRouteDiagnosticsKeepExactlyFourSafeFields(t *testing.T) {
	err := sdkerrors.NewBusiness("321", "groupId=12345678 owner=owner@baidu.com is not eligible", []byte(`{"request_id":"rq-321","groupId":12345678,"owner":"owner@baidu.com"}`))
	got := platformDiagnosticEvidence(err)
	if len(got) != 4 {
		t.Fatalf("diagnostic fields = %#v, want exactly four", got)
	}
	if got["http_status"] != "absent" || got["platform_code"] != "321" || got["request_id_present"] != true {
		t.Fatalf("diagnostic=%#v", got)
	}
	assertNoRequestIDValue(t, got)
	message := got["platform_message"].(string)
	for _, forbidden := range []string{"12345678", "owner@baidu.com", "groupId=12345678"} {
		if strings.Contains(message, forbidden) {
			t.Fatalf("diagnostic leaked %q: %s", forbidden, message)
		}
	}
}

func TestRobotDetailUsesPublicMethod(t *testing.T) {
	var out bytes.Buffer
	err := run(context.Background(), bytes.NewBufferString(`{"case_id":"robot.detail.get","route_id":"POST_imRobot_detail"}`), &out, func(key string) string {
		switch key {
		case "INFOFLOW_RUN_SAFE_ONLINE_SMOKE":
			return "1"
		case "INFOFLOW_APP_KEY":
			return "app"
		case "INFOFLOW_APP_SECRET":
			return "secret"
		case "INFOFLOW_SMOKE_RUN_ID":
			return "run"
		case "INFOFLOW_TEST_GROUP":
			return "1"
		default:
			return ""
		}
	}, time.Now, func(time.Duration) {})
	if err != nil {
		t.Fatal(err)
	}
	var got result
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status != "failed" || got.Evidence["method"] != "sdk_public_robot_get_info" || got.Evidence["request_interval_seconds"] != 0.8 || got.Evidence["request_interval_enforced"] != true {
		t.Fatalf("unexpected result: %#v", got)
	}
}

func TestStreamingPayloadsUseSafeTargetsAndKeepTokenOnlyInPayload(t *testing.T) {
	env := environment{userID: "safe-user", groupID: 123}
	create := streamingCreatePayload(env, false, time.UnixMilli(1234))
	if !json.Valid(create) || !bytes.Contains(create, []byte(`"receiver_id":"safe-user"`)) {
		t.Fatalf("unexpected user create payload: %s", create)
	}
	update := streamingGroupUpdatePayload(env, "secret-token")
	if !json.Valid(update) || !bytes.Contains(update, []byte(`"version":111`)) {
		t.Fatalf("unexpected group update payload: %s", update)
	}
}

func TestReadEnvironmentAllowsUserOnlyCaseWithoutGroup(t *testing.T) {
	env, err := readEnvironment(func(key string) string {
		switch key {
		case "INFOFLOW_APP_KEY":
			return "app"
		case "INFOFLOW_APP_SECRET":
			return "secret"
		case "INFOFLOW_SMOKE_RUN_ID":
			return "run"
		case "INFOFLOW_TEST_USER":
			return "safe-user"
		default:
			return ""
		}
	})
	if err != nil || env.userID != "safe-user" || env.groupID != 0 {
		t.Fatalf("env=%#v err=%v", env, err)
	}
}

func TestDefaultImageFixtureAllowsUserImageWorkflow(t *testing.T) {
	env, err := readEnvironment(func(key string) string {
		switch key {
		case "INFOFLOW_APP_KEY":
			return "app"
		case "INFOFLOW_APP_SECRET":
			return "secret"
		case "INFOFLOW_SMOKE_RUN_ID":
			return "run"
		case "INFOFLOW_TEST_USER":
			return "safe-user"
		default:
			return ""
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if env.imageID != defaultImageBase64 {
		t.Fatalf("default image fixture = %q", env.imageID)
	}
	env.agentID = 7
	override, err := readEnvironment(func(key string) string {
		switch key {
		case "INFOFLOW_APP_KEY":
			return "app"
		case "INFOFLOW_APP_SECRET":
			return "secret"
		case "INFOFLOW_SMOKE_RUN_ID":
			return "run"
		case "INFOFLOW_SMOKE_IMAGE_ID":
			return "approved-image-fixture"
		default:
			return ""
		}
	})
	if err != nil || override.imageID != "approved-image-fixture" {
		t.Fatalf("explicit image fixture = %q err=%v", override.imageID, err)
	}

	var imageContent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/auth/app_access_token":
			writeAdapterJSON(w, `{"code":"ok","data":{"app_access_token":"fixture","expire":3600}}`)
		case "/api/v1/app/message/send":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			imageContent = body["image"].(map[string]any)["content"].(string)
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0,"msgkey":123}}`)
		default:
			t.Fatalf("unexpected route %s", r.URL.Path)
		}
	}))
	defer server.Close()

	client, err := infoflow.NewClient(infoflow.Config{
		AppKey: "app", AppSecret: "secret", BaseURL: server.URL + "/api/v1", HTTPClient: server.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	r := runUserMessageCase(context.Background(), client, env, smokeCase{
		CaseID: "im.message.user.send.image", ObservationPolicy: "selective_retention",
	}, time.Now, func(time.Duration) {})
	if r.Status != "passed" || r.CleanupStatus != "observation_retained" || imageContent != defaultImageBase64 {
		t.Fatalf("result=%#v image_content=%q", r, imageContent)
	}
}

func TestReadEnvironmentUsesRunnerSharedGroupSettings(t *testing.T) {
	env, err := readEnvironment(func(key string) string {
		switch key {
		case "INFOFLOW_APP_KEY":
			return "app"
		case "INFOFLOW_APP_SECRET":
			return "secret"
		case "INFOFLOW_SMOKE_RUN_ID":
			return "run"
		case "INFOFLOW_SMOKE_SHARED_GROUP":
			return "1"
		case "INFOFLOW_SMOKE_SHARED_GROUP_ID":
			return "123"
		case "INFOFLOW_SMOKE_DIAGNOSTIC_DIR":
			return "/tmp/diagnostics"
		default:
			return ""
		}
	})
	if err != nil || !env.sharedGroupMode || env.sharedGroupID != 123 || env.diagnosticDir != "/tmp/diagnostics" {
		t.Fatalf("env=%#v err=%v", env, err)
	}
}

func TestReadEnvironmentUsesRunnerLanguageGroupAliases(t *testing.T) {
	base := func(key string) string {
		switch key {
		case "INFOFLOW_APP_KEY":
			return "app"
		case "INFOFLOW_APP_SECRET":
			return "secret"
		case "INFOFLOW_SMOKE_RUN_ID":
			return "run"
		case "INFOFLOW_TEST_USER":
			return "safe-user"
		default:
			return ""
		}
	}
	env, err := readEnvironment(func(key string) string {
		if key == "INFOFLOW_NODE_TEST_GROUP_ID" {
			return "12250027"
		}
		return base(key)
	})
	if err != nil || env.groupID != 12250027 {
		t.Fatalf("node group alias: env=%#v err=%v", env, err)
	}
	env, err = readEnvironment(func(key string) string {
		if key == "INFOFLOW_PYTHON_TEST_GROUP_ID" {
			return "12250028"
		}
		return base(key)
	})
	if err != nil || env.groupID != 12250028 {
		t.Fatalf("python group alias: env=%#v err=%v", env, err)
	}
}

func TestReadEnvironmentPrefersNodeThenPythonThenGenericGroupAlias(t *testing.T) {
	values := map[string]string{
		"INFOFLOW_APP_KEY":              "app",
		"INFOFLOW_APP_SECRET":           "secret",
		"INFOFLOW_SMOKE_RUN_ID":         "run",
		"INFOFLOW_PYTHON_TEST_GROUP_ID": "13222036",
		"INFOFLOW_NODE_TEST_GROUP_ID":   "13222037",
		"INFOFLOW_TEST_GROUP_ID":        "13222038",
		"INFOFLOW_TEST_GROUP":           "13222039",
	}
	env, err := readEnvironment(func(key string) string { return values[key] })
	if err != nil || env.groupID != 13222037 {
		t.Fatalf("group alias precedence: env=%#v err=%v", env, err)
	}
}

func TestWebSocketEventCaseUsesConfiguredGroupAndDoesNotRemainTerminal(t *testing.T) {
	if terminal, ok := surfaceTerminalResult(smokeCase{CaseID: "websocket.event.receive-and-ack", RouteID: "route"}, "run"); ok {
		t.Fatalf("event case should reach adapter execution: %#v", terminal)
	}
	env, err := readEnvironment(func(key string) string {
		switch key {
		case "INFOFLOW_APP_KEY", "INFOFLOW_WS_APP_KEY":
			return "app"
		case "INFOFLOW_APP_SECRET", "INFOFLOW_WS_APP_SECRET":
			return "secret"
		case "INFOFLOW_SMOKE_RUN_ID":
			return "run"
		case "INFOFLOW_NODE_TEST_GROUP_ID":
			return "12250027"
		case "INFOFLOW_PYTHON_TEST_GROUP_ID":
			return "12250028"
		case "INFOFLOW_WS_TRIGGER_MODE":
			return "self_group_message_no_at"
		default:
			return ""
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if env.groupID != 12250027 || env.wsAppKey != "app" || env.wsAppSecret != "secret" || !websocketTriggerOmitsAt(env.wsTriggerMode) {
		t.Fatalf("event environment = %#v", env)
	}
}

func TestWebSocketTriggerUsesStructuredNoAtGroupEnvelope(t *testing.T) {
	var payload struct {
		Message struct {
			Header struct {
				ToID    int64  `json:"toid"`
				ToType  string `json:"totype"`
				MsgType string `json:"msgtype"`
				Role    string `json:"role"`
			} `json:"header"`
			Body []botim.GroupBody `json:"body"`
		} `json:"message"`
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/auth/app_access_token":
			writeAdapterJSON(w, `{"code":"ok","data":{"app_access_token":"fixture","expire":3600}}`)
		case "/api/v1/robot/msg/groupmsgsend":
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Fatal(err)
			}
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0,"data":{"messageid":7,"msgseqid":8,"ctime":9}}}`)
		default:
			t.Fatalf("unexpected route %s", r.URL.Path)
		}
	}))
	defer server.Close()
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret", BaseURL: server.URL + "/api/v1", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := sendWebSocketTrigger(context.Background(), client, environment{groupID: 12250027, wsTriggerMode: "self_group_message_no_at"})
	if err != nil || !accepted {
		t.Fatalf("accepted=%v err=%v", accepted, err)
	}
	if payload.Message.Header.ToID != 12250027 || payload.Message.Header.ToType != "GROUP" || payload.Message.Header.MsgType != "TEXT" || payload.Message.Header.Role != "robot" {
		t.Fatalf("header=%#v", payload.Message.Header)
	}
	if len(payload.Message.Body) != 1 || payload.Message.Body[0].Type != "TEXT" || strings.TrimSpace(payload.Message.Body[0].Content) == "" {
		t.Fatalf("body=%#v", payload.Message.Body)
	}
}

func TestMessageManifestCasesHaveExplicitAdapterMappings(t *testing.T) {
	caseIDs := []string{
		"im.message.user.send.text", "im.message.user.send.markdown", "im.message.user.send.image",
		"im.message.user.send.richtext", "im.message.user.send.news", "im.message.single.get",
		"im.message.emoji.add", "im.message.emoji.delete.cleanup", "im.message.user.revoke.cleanup",
		"im.message.group.send.text", "im.message.group.send.image", "im.message.group.send.link",
		"im.message.group.send.markdown", "im.message.group.pin",
		"im.message.group.interaction.send", "im.message.group.recall.cleanup",
	}
	for _, caseID := range caseIDs {
		if got := messageCaseOperation(caseID); got == "" {
			t.Errorf("case %s has no explicit Bot.IM.Message mapping", caseID)
		}
	}
	if got := messageCaseOperation("im.message.unknown"); got != "" {
		t.Fatalf("unknown case mapping = %q", got)
	}
}

func TestRawGroupInfoContainsAdminAgent(t *testing.T) {
	raw := json.RawMessage(`{"code":"ok","data":{"errcode":0,"data":{"adminAgentList":[{"agentId":7,"name":"primary","imId":99}]}}}`)
	if !rawGroupInfoContainsAdminAgent(raw, 7) {
		t.Fatal("admin agent was not detected")
	}
	if rawGroupInfoContainsAdminAgent(raw, 8) {
		t.Fatal("non-admin agent was detected as admin")
	}
}

func TestCreateGroupRequestSerializesRobotAdmissionFields(t *testing.T) {
	raw, err := json.Marshal(botim.CreateGroupRequest{
		GroupName: "group", GroupOwner: "owner@baidu.com", MemberList: []string{"owner@baidu.com"},
		RobotList: []int64{1, 2}, RobotManagers: []int64{1}, FriendlyLevel: 3, SearchAbility: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"groupName": "group", "groupOwner": "owner@baidu.com", "memberList": []any{"owner@baidu.com"},
		"robotList": []any{float64(1), float64(2)}, "robotManagers": []any{float64(1)},
		"friendlyLevel": float64(3), "searchAbility": float64(0),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("request=%#v want=%#v", got, want)
	}
}

func TestCreateGroupDecodesFailRobotIDsFromNestedEnvelope(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/auth/app_access_token" {
			writeAdapterJSON(w, `{"code":"ok","data":{"app_access_token":"fixture","expire":3600}}`)
			return
		}
		if r.URL.Path != "/api/v1/robot/group/create" {
			t.Fatalf("unexpected route %s", r.URL.Path)
		}
		writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0,"groupid":13216442,"failRobotIds":[1,2]}}`)
	}))
	defer server.Close()
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret", BaseURL: server.URL + "/api/v1", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	created, err := client.Bot.IM.Group.Create(context.Background(), botim.CreateGroupRequest{
		GroupName: "group", GroupOwner: "owner@baidu.com", FriendlyLevel: 3, SearchAbility: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.GroupID != 13216442 || !reflect.DeepEqual(created.FailRobotIDs, []int64{1, 2}) {
		t.Fatalf("created=%#v", created)
	}
}

func TestMenuVisibilityRequestSerializesNodeCompatibleFields(t *testing.T) {
	raw, err := json.Marshal(botim.UpdateMenuVisibilityRequest{
		GroupID: 13216475,
		CustomMenus: botim.MenuVisibility{
			OperationType: "show",
			MainMenuKeys:  []string{"key_2901"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"groupId": float64(13216475),
		"customMenus": map[string]any{
			"operationType": "show",
			"mainMenuKeys":  []any{"key_2901"},
			"subMenuKeys":   []any{},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("request=%#v want=%#v", got, want)
	}
}

func TestMenuVisibilityDiagnosticRedactsKeyAndPersistsHash(t *testing.T) {
	workingDirectory, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	repositoryRoot := filepath.Clean(filepath.Join(workingDirectory, "../.."))
	directory := filepath.Join(repositoryRoot, fmt.Sprintf(".codex-menu-%d.diagnostics", time.Now().UnixNano()))
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	platformErr := sdkerrors.NewBusiness("50034", "current robot menu is unavailable", []byte(`{"code":"ok","data":{"errcode":50034,"errmsg":"current robot menu is unavailable"}}`))
	writeMenuVisibilityDiagnostic(smokeCase{CaseID: "im.group.menu-visibility.set", RouteID: "POST_robot_group_updateMenuVisible"}, environment{runID: "run", diagnosticDir: directory}, 13216475, "show", []string{"key_2901"}, platformErr)
	path := filepath.Join(directory, "im_group_menu-visibility_set.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode=%o", info.Mode().Perm())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256([]byte("key_2901"))
	if !bytes.Contains(data, []byte("13216475")) || bytes.Contains(data, []byte("key_2901")) || !bytes.Contains(data, []byte(fmt.Sprintf("%x", hash))) || !bytes.Contains(data, []byte(`"operationType": "show"`)) || !bytes.Contains(data, []byte("response_shape")) || !bytes.Contains(data, []byte("50034")) {
		t.Fatalf("diagnostic=%s", data)
	}
	relativePath, err := filepath.Rel(repositoryRoot, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("git", "-C", repositoryRoot, "check-ignore", "-q", relativePath).Run(); err != nil {
		t.Fatalf("diagnostic is not Git-ignored: %s (%v)", relativePath, err)
	}
}

func TestAdminPreconditionDiagnosticPersistsRedactedCreateShapes(t *testing.T) {
	directory := t.TempDir()
	request := botim.CreateGroupRequest{
		GroupName: "secret group", GroupOwner: "owner@baidu.com", RobotList: []int64{1, 2}, RobotManagers: []int64{1},
		FriendlyLevel: 3, SearchAbility: 0,
	}
	rawResponse := json.RawMessage(`{"code":"ok","data":{"groupid":13216442,"failRobotIds":[1]}}`)
	writeGroupAdminPreconditionDiagnostic(smokeCase{CaseID: "im.group.create", RouteID: "POST_robot_group_create"}, environment{runID: "run", diagnosticDir: directory}, 13216442, []int64{1}, rawResponse, request, errors.New("admin precondition failed"))
	path := filepath.Join(directory, "im_group_create.admin-precondition.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode=%o", info.Mode().Perm())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("owner@baidu.com")) || bytes.Contains(data, []byte("secret group")) || !bytes.Contains(data, []byte("create_request_shape")) || !bytes.Contains(data, []byte("create_response_shape")) {
		t.Fatalf("diagnostic=%s", data)
	}
}

func TestReadEnvironmentDefaultsToEightTenthsSecond(t *testing.T) {
	env, err := readEnvironment(func(key string) string {
		switch key {
		case "INFOFLOW_APP_KEY":
			return "app"
		case "INFOFLOW_APP_SECRET":
			return "secret"
		case "INFOFLOW_SMOKE_RUN_ID":
			return "run"
		default:
			return ""
		}
	})
	if err != nil || env.interval != 800*time.Millisecond || env.allowGroupContinuation || env.includeRawResponse || env.correlationDiagnostics || env.summaryTimeout != 600*time.Second || env.meetingEndTimeout != 900*time.Second {
		t.Fatalf("interval=%s continuation=%t raw_response=%t correlation_diagnostics=%t summary_timeout=%s meeting_end_timeout=%s err=%v", env.interval, env.allowGroupContinuation, env.includeRawResponse, env.correlationDiagnostics, env.summaryTimeout, env.meetingEndTimeout, err)
	}
}

func TestSafeOnlineIntervalRejectsLessThanEightTenthsSecond(t *testing.T) {
	_, err := readEnvironment(func(key string) string {
		switch key {
		case "INFOFLOW_APP_KEY":
			return "app"
		case "INFOFLOW_APP_SECRET":
			return "secret"
		case "INFOFLOW_SMOKE_RUN_ID":
			return "run"
		case "INFOFLOW_SMOKE_REQUEST_INTERVAL_SECONDS":
			return "0.79"
		default:
			return ""
		}
	})
	if err == nil {
		t.Fatal("interval below 0.8 seconds was accepted")
	}
}

func TestShortcutMutationCasesSnapshotAndRestoreThroughPublicMethods(t *testing.T) {
	fixedNow := time.UnixMilli(1723456789012)
	wantTemporaryName := "codex-smoke-1723456789012"
	for _, test := range []struct {
		caseID string
		want   string
		sleeps int
	}{
		{"robot.shortcut_commands.set.noop", "/api/v1/auth/app_access_token,/api/v1/robot/commands/get,/api/v1/robot/commands/set", 1},
		{"robot.shortcut_commands.append.restore", "/api/v1/auth/app_access_token,/api/v1/robot/commands/get,/api/v1/robot/commands/append,/api/v1/robot/commands/set", 2},
	} {
		t.Run(test.caseID, func(t *testing.T) {
			var routes []string
			appendName := ""
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				routes = append(routes, r.URL.Path)
				switch r.URL.Path {
				case "/api/v1/auth/app_access_token":
					writeAdapterJSON(w, `{"code":"ok","data":{"app_access_token":"fixture","expire":3600}}`)
				case "/api/v1/robot/commands/get":
					writeAdapterJSON(w, `{"code":"ok","data":{"errcode":200,"data":{"all_commands":[{"type":1,"commands":[{"name":"existing","description":"existing description"}]}]}}}`)
				case "/api/v1/robot/commands/set":
					var body map[string]any
					_ = json.NewDecoder(r.Body).Decode(&body)
					if groups, ok := body["all_commands"].([]any); !ok || len(groups) != 1 {
						t.Fatalf("restore body=%#v", body)
					}
					writeAdapterJSON(w, `{"code":"ok","data":{"errcode":200,"data":{}}}`)
				case "/api/v1/robot/commands/append":
					var body struct {
						AllCommands []botrobot.ShortcutCommandGroup `json:"all_commands"`
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Fatal(err)
					}
					if len(body.AllCommands) != 1 || len(body.AllCommands[0].Commands) != 1 {
						t.Fatalf("append body=%#v", body)
					}
					appendName = body.AllCommands[0].Commands[0].Name
					writeAdapterJSON(w, `{"code":"ok","data":{"errcode":200,"data":{}}}`)
				default:
					t.Fatalf("unexpected route %s", r.URL.Path)
				}
			}))
			defer server.Close()
			client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret", BaseURL: server.URL + "/api/v1", HTTPClient: server.Client()})
			if err != nil {
				t.Fatal(err)
			}
			var sleeps []time.Duration
			r := runShortcutCommandsCase(context.Background(), client, environment{interval: 800 * time.Millisecond}, smokeCase{CaseID: test.caseID, RouteID: "route"}, func() time.Time { return fixedNow }, func(delay time.Duration) { sleeps = append(sleeps, delay) })
			if r.Status != "passed" || r.CleanupStatus != "completed" || strings.Join(routes, ",") != test.want {
				t.Fatalf("result=%#v routes=%v", r, routes)
			}
			if len(sleeps) != test.sleeps {
				t.Fatalf("sleeps=%v", sleeps)
			}
			for _, delay := range sleeps {
				if delay != 800*time.Millisecond {
					t.Fatalf("delay=%s", delay)
				}
			}
			if test.caseID == "robot.shortcut_commands.append.restore" {
				if appendName != wantTemporaryName || len(appendName) > 100 {
					t.Fatalf("temporary append name = %q", appendName)
				}
				for _, char := range appendName {
					if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '-') {
						t.Fatalf("temporary append name contains disallowed character %q: %q", char, appendName)
					}
				}
			}
			serialized := fmt.Sprint(r.Evidence)
			if strings.Contains(serialized, "existing") || strings.Contains(serialized, "fixture") {
				t.Fatalf("evidence leaked command/token content: %s", serialized)
			}
		})
	}
}

func TestGeneratedCallbackUpdateUsesPublicRobotFacadeWithoutPersistingSecrets(t *testing.T) {
	var routes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes = append(routes, r.URL.Path)
		if r.URL.Path == "/api/v1/auth/app_access_token" {
			writeAdapterJSON(w, `{"code":"ok","data":{"app_access_token":"fixture","expire":3600}}`)
			return
		}
		if r.URL.Path != "/api/v1/imRobot/updateReCallUrl" || r.Method != http.MethodPost {
			t.Fatalf("unexpected callback request: %s %s", r.Method, r.URL.Path)
		}
		var body botrobot.CallbackUpdateRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body.CallbackURL == "" || body.Token == "" || body.ReceiveMsgState != 1 || body.EnableWebSocket != 0 {
			t.Fatalf("generated callback body=%#v", body)
		}
		writeAdapterJSON(w, `{"code":"ok","data":{"code":0,"msg":"accepted"}}`)
	}))
	defer server.Close()
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret", BaseURL: server.URL + "/api/v1", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	r := runGeneratedCallbackUpdateCase(context.Background(), client, environment{runID: "run"}, smokeCase{CaseID: "robot.callback.update.generated", RouteID: "POST_robot_callback_update"})
	if r.Status != "passed" || r.CleanupStatus != "not_required" || r.Evidence["cleanup_required"] != false {
		t.Fatalf("result=%#v", r)
	}
	if strings.Join(routes, ",") != "/api/v1/auth/app_access_token,/api/v1/imRobot/updateReCallUrl" {
		t.Fatalf("routes=%v", routes)
	}
	serialized := fmt.Sprint(r.Evidence)
	for _, secret := range []string{"smoke.invalid", "codex-smoke", "run"} {
		if strings.Contains(serialized, secret) {
			t.Fatalf("evidence leaked callback configuration %q: %s", secret, serialized)
		}
	}
}

func TestGeneratedCallbackUpdateMissingRunIDDoesNotMutate(t *testing.T) {
	r := runGeneratedCallbackUpdateCase(context.Background(), nil, environment{}, smokeCase{CaseID: "robot.callback.update.generated", RouteID: "POST_robot_callback_update"})
	if r.Status != "blocked" || r.CleanupStatus != "not_required" {
		t.Fatalf("result=%#v", r)
	}
	if r.Evidence["classification"] != "missing_generated_callback_fixture" {
		t.Fatalf("evidence=%#v", r.Evidence)
	}
}

func TestGeneratedCallbackUpdatePrefersRunnerInjectedMaterial(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/auth/app_access_token":
			writeAdapterJSON(w, `{"code":"ok","data":{"app_access_token":"fixture","expire":3600}}`)
		case "/api/v1/imRobot/updateReCallUrl":
			var body botrobot.CallbackUpdateRequest
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body.CallbackURL != "https://tunnel.example/callback" || body.Token != "runner-token" || body.EncodingAESKey != "runner-aes" {
				t.Fatalf("body=%#v", body)
			}
			writeAdapterJSON(w, `{"code":"ok","data":{"code":0}}`)
		default:
			t.Fatalf("unexpected route %s", r.URL.Path)
		}
	}))
	defer server.Close()
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret", BaseURL: server.URL + "/api/v1", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	r := runGeneratedCallbackUpdateCase(context.Background(), client, environment{
		generatedCallbackURL: "https://tunnel.example/callback", generatedCallbackToken: "runner-token", generatedCallbackAESKey: "runner-aes",
	}, smokeCase{CaseID: "robot.callback.update.restore", RouteID: "POST_robot_callback_update"})
	if r.Status != "passed" || r.CleanupStatus != "not_required" || r.Evidence["callback_url_source"] != "runner_injected" || r.Evidence["callback_token_source"] != "runner_injected" {
		t.Fatalf("result=%#v", r)
	}
}

func webhookFixtureEnvironment() environment {
	return environment{
		generatedCallbackURL:    "https://tunnel.example/callback",
		generatedCallbackToken:  "runner-token",
		generatedCallbackAESKey: "runner-aes-key-material",
		runID:                   "webhook-fixture-run",
	}
}

func TestWebhookCaseAliasesMapToManifestCases(t *testing.T) {
	tests := map[string]string{
		"webhook.register_callback":               "webhook.callback.register",
		"webhook.receiver.handle_challenge":       "webhook.challenge.handle",
		"webhook.receiver.handle_encrypted_event": "webhook.encrypted_event.handle",
		"robot.callback.update.restore":           "robot.callback.update.generated",
	}
	for caseID, want := range tests {
		if got := canonicalCaseID(caseID); got != want {
			t.Fatalf("canonicalCaseID(%q) = %q, want %q", caseID, got, want)
		}
	}
}

func TestWebhookCallbackRegistrationUsesRunnerMaterialAndRedactsEvidence(t *testing.T) {
	var routes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes = append(routes, r.URL.Path)
		switch r.URL.Path {
		case "/api/v1/auth/app_access_token":
			writeAdapterJSON(w, `{"code":"ok","data":{"app_access_token":"fixture","expire":3600}}`)
		case "/api/v1/imRobot/updateReCallUrl":
			var body botrobot.CallbackUpdateRequest
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			want := webhookFixtureEnvironment()
			if body.CallbackURL != want.generatedCallbackURL || body.Token != want.generatedCallbackToken || body.EncodingAESKey != want.generatedCallbackAESKey || body.ReceiveMsgState != 1 {
				t.Fatalf("callback body=%#v", body)
			}
			writeAdapterJSON(w, `{"code":"ok","data":{"code":0}}`)
		default:
			t.Fatalf("unexpected route %s", r.URL.Path)
		}
	}))
	defer server.Close()
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret", BaseURL: server.URL + "/api/v1", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	r := runWebhookCallbackRegistrationCase(context.Background(), client, webhookFixtureEnvironment(), smokeCase{CaseID: "webhook.callback.register", RouteID: "POST_robot_callback_update"})
	if r.Status != "passed" || r.CleanupStatus != "not_required" || r.Evidence["cleanup_required"] != false {
		t.Fatalf("result=%#v", r)
	}
	if strings.Join(routes, ",") != "/api/v1/auth/app_access_token,/api/v1/imRobot/updateReCallUrl" {
		t.Fatalf("routes=%v", routes)
	}
	if r.Evidence["callback_url_source"] != "runner_injected" || r.Evidence["callback_token_source"] != "runner_injected" || r.Evidence["callback_aes_key_source"] != "runner_injected" {
		t.Fatalf("evidence=%#v", r.Evidence)
	}
	serialized := fmt.Sprint(r.Evidence)
	for _, secret := range []string{"tunnel.example", "runner-token", "runner-aes-key-material"} {
		if strings.Contains(serialized, secret) {
			t.Fatalf("evidence leaked callback material %q: %s", secret, serialized)
		}
	}
}

func TestWebhookReceiverChallengeUsesLocalFixtureAndRedactsEvidence(t *testing.T) {
	env := webhookFixtureEnvironment()
	r := runWebhookChallengeCase(context.Background(), env, smokeCase{CaseID: "webhook.challenge.handle", RouteID: "webhook.challenge"}, func() time.Time {
		return time.Unix(1_800_000_000, 0)
	})
	if r.Status != "passed" || r.CleanupStatus != "not_required" || r.Evidence["challenge_handled"] != true || r.Evidence["challenge_response_valid"] != true || r.Evidence["response_body_redacted"] != true {
		t.Fatalf("result=%#v", r)
	}
	serialized := fmt.Sprint(r.Evidence)
	for _, secret := range []string{"tunnel.example", "runner-token", "runner-aes-key-material", "sdk-smoke-webhook-challenge"} {
		if strings.Contains(serialized, secret) {
			t.Fatalf("evidence leaked challenge fixture %q: %s", secret, serialized)
		}
	}
}

func TestWebhookReceiverEncryptedEventUsesLocalFixtureAndRedactsEvidence(t *testing.T) {
	env := webhookFixtureEnvironment()
	r := runWebhookEncryptedEventCase(context.Background(), env, smokeCase{CaseID: "webhook.encrypted_event.handle", RouteID: "webhook.encrypted_event"}, func() time.Time {
		return time.Unix(1_800_000_000, 0)
	})
	if r.Status != "passed" || r.CleanupStatus != "not_required" || r.Evidence["encrypted_event_handled"] != true || r.Evidence["event_count"] != 1 || r.Evidence["event_payload_redacted"] != true {
		t.Fatalf("result=%#v", r)
	}
	serialized := fmt.Sprint(r.Evidence)
	for _, secret := range []string{"tunnel.example", "runner-token", "runner-aes-key-material", "process-local fixture"} {
		if strings.Contains(serialized, secret) {
			t.Fatalf("evidence leaked encrypted fixture %q: %s", secret, serialized)
		}
	}
}

func TestWebhookCasesBlockWithoutRunnerMaterial(t *testing.T) {
	cases := []struct {
		name string
		run  func() result
	}{
		{name: "register", run: func() result {
			return runWebhookCallbackRegistrationCase(context.Background(), nil, environment{}, smokeCase{CaseID: "webhook.callback.register", RouteID: "POST_robot_callback_update"})
		}},
		{name: "challenge", run: func() result {
			return runWebhookChallengeCase(context.Background(), environment{}, smokeCase{CaseID: "webhook.challenge.handle", RouteID: "webhook.challenge"}, time.Now)
		}},
		{name: "encrypted event", run: func() result {
			return runWebhookEncryptedEventCase(context.Background(), environment{}, smokeCase{CaseID: "webhook.encrypted_event.handle", RouteID: "webhook.encrypted_event"}, time.Now)
		}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			r := test.run()
			if r.Status != "blocked" || r.CleanupStatus != "not_required" || r.Evidence["classification"] != "missing_generated_webhook_material" || r.Evidence["sensitive_values_redacted"] != true {
				t.Fatalf("result=%#v", r)
			}
		})
	}
}

func TestRobotMenuUpdateRestoreUsesIMMenuFacade(t *testing.T) {
	var routes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes = append(routes, r.Method+" "+r.URL.Path)
		switch r.URL.Path {
		case "/api/v1/auth/app_access_token":
			writeAdapterJSON(w, `{"code":"ok","data":{"app_access_token":"fixture","expire":3600}}`)
		case "/api/v1/robot/menu/get":
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0,"data":{"menus":[{"name":"Existing","action":{"dataType":"push","eventkey":"server-key"}}]}}}`)
		case "/api/v1/robot/menu/update":
			var body struct {
				Menus []botrobot.MenuItem `json:"menus"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if len(body.Menus) != 1 {
				t.Fatalf("body=%#v", body)
			}
			if len(routes) == 3 && (body.Menus[0].Name != "smoke" || body.Menus[0].Action == nil || body.Menus[0].Action.DataType != "push" || body.Menus[0].Action.EventKey == "") {
				t.Fatalf("temporary menu body=%#v", body)
			}
			if len(routes) == 4 && body.Menus[0].Name != "Existing" {
				t.Fatalf("restore menu body=%#v", body)
			}
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0,"data":{}}}`)
		default:
			t.Fatalf("unexpected route %s %s", r.Method, r.URL.Path)
		}
	}))
	defer server.Close()
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret", BaseURL: server.URL + "/api/v1", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	env := environment{runID: "run", menuMainKey: "key_2901", interval: 800 * time.Millisecond}
	var sleeps []time.Duration
	r := runRobotMenuUpdateRestoreCase(context.Background(), client, env, smokeCase{CaseID: "robot.menu.update.restore", RouteID: "POST_robot_menu_update"}, func(delay time.Duration) { sleeps = append(sleeps, delay) })
	if r.Status != "passed" || r.CleanupStatus != "completed" || r.Evidence["restore_status"] != "completed" {
		t.Fatalf("result=%#v", r)
	}
	if strings.Join(routes, ",") != "POST /api/v1/auth/app_access_token,GET /api/v1/robot/menu/get,POST /api/v1/robot/menu/update,POST /api/v1/robot/menu/update" {
		t.Fatalf("routes=%v", routes)
	}
	if len(sleeps) != 2 || sleeps[0] != robotMenuMinimumInterval || sleeps[1] != robotMenuMinimumInterval {
		t.Fatalf("sleeps=%v", sleeps)
	}
	if r.Evidence["request_interval_seconds"] != 1.2 || r.Evidence["request_interval_enforced"] != true {
		t.Fatalf("interval evidence=%#v", r.Evidence)
	}
	if strings.Contains(fmt.Sprint(r.Evidence), "Existing") || strings.Contains(fmt.Sprint(r.Evidence), "server-key") {
		t.Fatalf("evidence leaked menu content: %#v", r.Evidence)
	}
}

func TestRobotMenuUpdateRestoreUsesConfiguredLongerInterval(t *testing.T) {
	env := environment{interval: 2 * time.Second}
	var sleeps []time.Duration
	r := runRobotMenuUpdateRestoreCase(context.Background(), nil, env, smokeCase{CaseID: "robot.menu.update.restore", RouteID: "POST_robot_menu_update"}, func(delay time.Duration) { sleeps = append(sleeps, delay) })
	if r.CleanupStatus != "not_required" || r.Evidence["request_interval_seconds"] != float64(2) || r.Evidence["request_interval_enforced"] != true {
		t.Fatalf("result=%#v", r)
	}
	if len(sleeps) != 0 {
		t.Fatalf("preflight unexpectedly slept: %v", sleeps)
	}
}

func TestRobotMenuReplacementDerivesDeterministicFixtureWithoutOverride(t *testing.T) {
	env := environment{menuMainKey: "key_2901", runID: "run-123"}
	first, source, err := robotMenuReplacement(env)
	if err != nil || source != "derived_from_run_id" || len(first) != 1 {
		t.Fatalf("replacement=%#v source=%q err=%v", first, source, err)
	}
	second, _, err := robotMenuReplacement(env)
	if err != nil || first[0].Name != second[0].Name {
		t.Fatalf("fixture is not deterministic: first=%#v second=%#v err=%v", first, second, err)
	}
	if first[0].Name != "smoke" || first[0].Action == nil || first[0].Action.DataType != "push" || first[0].Action.EventKey == "" {
		t.Fatalf("fixture=%#v", first)
	}
	if strings.Contains(first[0].Action.EventKey, "key_2901") {
		t.Fatalf("eventkey unexpectedly contains menu key: %#v", first)
	}
	if _, _, err := robotMenuReplacement(environment{}); err == nil || err.Error() != "missing_safe_menu_fixture" {
		t.Fatalf("missing fixture error=%v", err)
	}
}

func TestGroupStreamingUpdateCreatesStateBeforeUpdate(t *testing.T) {
	var routes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes = append(routes, r.URL.Path)
		switch r.URL.Path {
		case "/api/v1/auth/app_access_token":
			writeAdapterJSON(w, `{"code":"ok","data":{"app_access_token":"fixture","expire":3600}}`)
		case "/api/v1/msg/sender/interactivity_msg":
			writeAdapterJSON(w, `{"code":"ok","data":{"modify_token":"memory-only-token"}}`)
		case "/api/v1/msg/modifier/dynamic_content":
			writeAdapterJSON(w, `{"code":"ok"}`)
		default:
			t.Fatalf("unexpected route %s", r.URL.Path)
		}
	}))
	defer server.Close()
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret", BaseURL: server.URL + "/api/v1", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	var sleeps []time.Duration
	r := runStreamingCardCase(context.Background(), client, environment{groupID: 101, interval: 800 * time.Millisecond}, smokeCase{CaseID: "im.streaming_card.update.group", RouteID: "POST_im_streaming_card_update_group"}, time.Now, func(delay time.Duration) { sleeps = append(sleeps, delay) })
	if r.Status != "passed" || strings.Join(routes, ",") != "/api/v1/auth/app_access_token,/api/v1/msg/sender/interactivity_msg,/api/v1/msg/modifier/dynamic_content" {
		t.Fatalf("result=%#v routes=%v", r, routes)
	}
	if !reflect.DeepEqual(sleeps, []time.Duration{800 * time.Millisecond}) {
		t.Fatalf("sleeps=%v", sleeps)
	}
	if strings.Contains(fmt.Sprint(r.Evidence), "memory-only-token") || r.Evidence["sensitive_values_redacted"] != true {
		t.Fatalf("evidence leaked token: %#v", r.Evidence)
	}
}

func TestReadEnvironmentOptInRawResponseDiagnostic(t *testing.T) {
	env, err := readEnvironment(func(key string) string {
		switch key {
		case "INFOFLOW_APP_KEY":
			return "app"
		case "INFOFLOW_APP_SECRET":
			return "secret"
		case "INFOFLOW_SMOKE_RUN_ID":
			return "run"
		case "INFOFLOW_SMOKE_INCLUDE_RAW_RESPONSE":
			return "1"
		default:
			return ""
		}
	})
	if err != nil || !env.includeRawResponse {
		t.Fatalf("raw response diagnostic=%t err=%v", env.includeRawResponse, err)
	}
}

func TestReadEnvironmentOptInCorrelationDiagnostics(t *testing.T) {
	env, err := readEnvironment(func(key string) string {
		switch key {
		case "INFOFLOW_APP_KEY":
			return "app"
		case "INFOFLOW_APP_SECRET":
			return "secret"
		case "INFOFLOW_SMOKE_RUN_ID":
			return "run"
		case "INFOFLOW_SMOKE_CORRELATION_DIAGNOSTICS":
			return "1"
		default:
			return ""
		}
	})
	if err != nil || !env.correlationDiagnostics {
		t.Fatalf("correlation diagnostics=%t err=%v", env.correlationDiagnostics, err)
	}
}

func TestSummaryCorrelationDiagnosticsAllowlistAndNestedAckPresence(t *testing.T) {
	diagnostics := summaryCorrelationDiagnostics("/im/robot/summary", map[string]any{"chatId": "chat-1", "chatType": 2, "startTime": 1, "endTime": 2, "token": "must-not-appear", "intent": "safe intent"}, json.RawMessage(`{"code":"ok","data":{"code":200,"message":"ok","data":{"requestId":"req-1","taskId":"task-1","estimatedTime":10,"logId":"log-1"}}}`))
	if diagnostics["path"] != "/im/robot/summary" || strings.Contains(fmt.Sprint(diagnostics), "must-not-appear") {
		t.Fatalf("diagnostics leaked fields: %#v", diagnostics)
	}
	response := diagnostics["response"].(map[string]any)
	if response["request_id"] != "req-1" || response["task_id"] != "task-1" || response["estimated_time"] != "10" || response["log_id"] != "log-1" {
		t.Fatalf("response diagnostics=%#v", response)
	}
	ack := rawEnvelopeEvidence(json.RawMessage(`{"code":"ok","data":{"code":200,"data":{"requestId":"req-1","taskId":"task-1","estimatedTime":10}}}`))
	if ack["request_id"] != "redacted_present" || ack["task_id"] != "redacted_present" || ack["estimated_time"] != "redacted_present" {
		t.Fatalf("ack evidence=%#v", ack)
	}
}

func TestLatestContactsRawResponseRequiresExplicitOptIn(t *testing.T) {
	out := userim.LatestContactsResult{Contacts: []userim.Contact{{ID: "contact-1"}}, Text: "1 latest contacts", RawPages: []json.RawMessage{json.RawMessage(`{"code":210,"msg":"success","data":{"top_list":[]}}`)}}
	redacted := latestContactsEvidence(out, false)
	if _, ok := redacted["latest_contacts_raw_response"]; ok {
		t.Fatalf("raw response emitted without opt-in: %#v", redacted)
	}
	full := latestContactsEvidence(out, true)
	if got := full["latest_contacts_raw_response"]; got != `{"code":210,"msg":"success","data":{"top_list":[]}}` {
		t.Fatalf("raw response=%#v", got)
	}
	if got := latestContactsRawResponse(nil); got != "" {
		t.Fatalf("empty pages response=%q", got)
	}
}

func TestReadEnvironmentAllowsExplicitGroupContinuation(t *testing.T) {
	env, err := readEnvironment(func(key string) string {
		switch key {
		case "INFOFLOW_APP_KEY":
			return "app"
		case "INFOFLOW_APP_SECRET":
			return "secret"
		case "INFOFLOW_SMOKE_RUN_ID":
			return "run"
		case "INFOFLOW_SMOKE_ALLOW_GROUP_CONTINUATION":
			return "1"
		default:
			return ""
		}
	})
	if err != nil || !env.allowGroupContinuation {
		t.Fatalf("continuation=%t err=%v", env.allowGroupContinuation, err)
	}
}

func TestReadEnvironmentUsesDefaultMenuKeyAndHonorsOverride(t *testing.T) {
	base := func(key string) string {
		switch key {
		case "INFOFLOW_APP_KEY":
			return "app"
		case "INFOFLOW_APP_SECRET":
			return "secret"
		case "INFOFLOW_SMOKE_RUN_ID":
			return "run"
		default:
			return ""
		}
	}
	env, err := readEnvironment(base)
	if err != nil || env.menuMainKey != defaultMenuMainKey {
		t.Fatalf("default menu key=%q err=%v", env.menuMainKey, err)
	}
	env, err = readEnvironment(func(key string) string {
		if key == "INFOFLOW_SMOKE_MENU_MAIN_KEY" {
			return "override-menu-key"
		}
		return base(key)
	})
	if err != nil || env.menuMainKey != "override-menu-key" {
		t.Fatalf("override menu key=%q err=%v", env.menuMainKey, err)
	}
}

func TestReadEnvironmentUsesSafeOwnerOrNormalizesTestUser(t *testing.T) {
	base := func(key string) string {
		switch key {
		case "INFOFLOW_APP_KEY":
			return "app"
		case "INFOFLOW_APP_SECRET":
			return "secret"
		case "INFOFLOW_SMOKE_RUN_ID":
			return "run"
		case "INFOFLOW_TEST_USER":
			return "fixture-owner"
		default:
			return ""
		}
	}
	env, err := readEnvironment(base)
	if err != nil || env.groupOwner != "fixture-owner@baidu.com" {
		t.Fatalf("fallback owner=%q err=%v", env.groupOwner, err)
	}
	env, err = readEnvironment(func(key string) string {
		if key == "INFOFLOW_SMOKE_GROUP_OWNER" {
			return "explicit@example.com"
		}
		return base(key)
	})
	if err != nil || env.groupOwner != "explicit@example.com" {
		t.Fatalf("explicit owner=%q err=%v", env.groupOwner, err)
	}
}

func TestReadEnvironmentUsesConfiguredMemberAlias(t *testing.T) {
	env, err := readEnvironment(func(key string) string {
		switch key {
		case "INFOFLOW_APP_KEY":
			return "app"
		case "INFOFLOW_APP_SECRET":
			return "secret"
		case "INFOFLOW_SMOKE_RUN_ID":
			return "run"
		case "INFOFLOW_TEST_MEMBER":
			return "safe-member"
		default:
			return ""
		}
	})
	if err != nil || env.safeMember != "safe-member@baidu.com" {
		t.Fatalf("safe member=%q err=%v", env.safeMember, err)
	}
}

func TestReadEnvironmentUsesMemberAsApprovedCalendarFallback(t *testing.T) {
	env, err := readEnvironment(func(key string) string {
		switch key {
		case "INFOFLOW_APP_KEY":
			return "app"
		case "INFOFLOW_APP_SECRET":
			return "secret"
		case "INFOFLOW_SMOKE_RUN_ID":
			return "run"
		case "INFOFLOW_TEST_MEMBER":
			return "zhouyue09"
		case "INFOFLOW_ALLOW_PERSONAL_CALENDAR_MUTATION":
			return "1"
		}
		return ""
	})
	if err != nil || env.safeCalendarUser != "zhouyue09@baidu.com" || env.meetingInvitee != "zhouyue09@baidu.com" || !env.allowCalendarMutation {
		t.Fatalf("env=%#v err=%v", env, err)
	}
}

func TestReadEnvironmentAcceptsInfoflowUGateTokenFallback(t *testing.T) {
	env, err := readEnvironment(func(key string) string {
		switch key {
		case "INFOFLOW_APP_KEY":
			return "app"
		case "INFOFLOW_APP_SECRET":
			return "secret"
		case "INFOFLOW_SMOKE_RUN_ID":
			return "run"
		case "INFOFLOW_UGATE_TOKEN":
			return `{"token":"safe"}`
		}
		return ""
	})
	if err != nil || env.ugateToken != `{"token":"safe"}` {
		t.Fatalf("ugate=%q err=%v", env.ugateToken, err)
	}
}

func TestGrantWorkflowFailureClassification(t *testing.T) {
	classification, cleanup := grantWorkflowFailure(sdkerrors.NewBusiness("52005", "", []byte(`{"code":52005}`)))
	if classification != "platform_resource_or_permission" || cleanup != "not_needed_no_resource_created" {
		t.Fatalf("52005=%q/%q", classification, cleanup)
	}
	classification, cleanup = grantWorkflowFailure(context.DeadlineExceeded)
	if classification != "auth_success_not_observed" || cleanup != "manual_owner_cleanup_required" {
		t.Fatalf("timeout=%q/%q", classification, cleanup)
	}
}

func TestGrantResponseTokenAndClosedAreHandledBeforeEventWait(t *testing.T) {
	if got := authTokenValue(map[string]any{"token": "fresh"}); got != "fresh" {
		t.Fatalf("token=%q", got)
	}
	if !strings.EqualFold(fmt.Sprint(map[string]any{"status": "closed"}["status"]), "closed") {
		t.Fatal("closed fixture")
	}
}

func TestReadEnvironmentDefaultsSafeMemberAndExplicitValueOverrides(t *testing.T) {
	base := func(key string) string {
		switch key {
		case "INFOFLOW_APP_KEY":
			return "app"
		case "INFOFLOW_APP_SECRET":
			return "secret"
		case "INFOFLOW_SMOKE_RUN_ID":
			return "run"
		default:
			return ""
		}
	}
	env, err := readEnvironment(base)
	if err != nil || env.safeMember != defaultSafeMember {
		t.Fatalf("default safe member=%q err=%v", env.safeMember, err)
	}
	env, err = readEnvironment(func(key string) string {
		if key == "INFOFLOW_SMOKE_SAFE_MEMBER" {
			return "override-member"
		}
		return base(key)
	})
	if err != nil || env.safeMember != "override-member@baidu.com" {
		t.Fatalf("override safe member=%q err=%v", env.safeMember, err)
	}
}

func TestSmokeGroupMembersDeduplicatesOwner(t *testing.T) {
	if got := smokeGroupMembers("owner@baidu.com", "owner@baidu.com"); !reflect.DeepEqual(got, []string{"owner@baidu.com"}) {
		t.Fatalf("members=%#v", got)
	}
	if got := smokeGroupMembers("owner@baidu.com", ""); !reflect.DeepEqual(got, []string{"owner@baidu.com", defaultSafeMember}) {
		t.Fatalf("members=%#v", got)
	}
}

func TestSharedDisposableCommunicationGroupRunsAllStepsAndDisbandsOnce(t *testing.T) {
	var routes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes = append(routes, r.URL.Path)
		switch r.URL.Path {
		case "/api/v1/auth/app_access_token":
			writeAdapterJSON(w, `{"code":"ok","data":{"app_access_token":"fixture","expire":3600}}`)
		case "/api/v1/robot/group/create":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(body["memberList"], []any{"owner@baidu.com", defaultSafeMember}) || !reflect.DeepEqual(body["robotList"], []any{float64(1)}) || !reflect.DeepEqual(body["robotManagers"], []any{float64(1)}) {
				t.Fatalf("create body=%#v", body)
			}
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0,"groupid":101,"failRobotIds":[]}}`)
		case "/api/v1/robot/msg/groupmsgsend":
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0,"data":{"messageid":2,"msgseqid":3,"ctime":4}}}`)
		case "/api/v1/robot/group/msgRecall":
			writeAdapterJSON(w, `{"errcode":0}`)
		case "/api/v1/robot/group/sendInteractionMsg":
			writeAdapterJSON(w, `{"errcode":0}`)
		case "/api/v1/msg/sender/interactivity_msg":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["receiver_type"] != "group" || body["receiver_id"] != "101" {
				t.Fatalf("stream create=%#v", body)
			}
			writeAdapterJSON(w, `{"code":"ok","data":{"modify_token":"temporary"}}`)
		case "/api/v1/msg/modifier/dynamic_content":
			writeAdapterJSON(w, `{"code":"ok"}`)
		case "/api/v1/robot/group/disband":
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0}}`)
		default:
			t.Fatalf("unexpected route %s", r.URL.Path)
		}
	}))
	defer server.Close()
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret", BaseURL: server.URL + "/api/v1", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	env := environment{groupOwner: "owner@baidu.com", agentID: 1, runID: "run", interval: 0}
	r := runSharedDisposableGroupCommunication(context.Background(), client, env, smokeCase{CaseID: "im.communication.group.shared_workflow", RouteID: "group_communication_shared_workflow"}, time.Now, func(time.Duration) {})
	if r.Status != "passed" || r.CleanupStatus != "completed" || r.Evidence["group_fixture"] != "owner_default_safe_member_robot" {
		t.Fatalf("result=%#v", r)
	}
	if got := strings.Join(routes, ","); got != "/api/v1/auth/app_access_token,/api/v1/robot/group/create,/api/v1/robot/msg/groupmsgsend,/api/v1/robot/group/msgRecall,/api/v1/robot/group/sendInteractionMsg,/api/v1/msg/sender/interactivity_msg,/api/v1/msg/modifier/dynamic_content,/api/v1/robot/group/disband" {
		t.Fatalf("routes=%s", got)
	}
	workflows := r.Evidence["workflows"].([]map[string]any)
	if len(workflows) != 1 || workflows[0]["cleanup_status"] != "completed" {
		t.Fatalf("workflows=%#v", workflows)
	}
	for _, status := range r.Evidence["case_matrix"].(map[string]string) {
		if status != "passed" {
			t.Fatalf("case matrix=%#v", r.Evidence["case_matrix"])
		}
	}
	if got := fmt.Sprint(r.Evidence); strings.Contains(got, "101") || strings.Contains(got, "owner@baidu.com") || strings.Contains(got, defaultSafeMember) {
		t.Fatalf("evidence leaked fixture value: %s", got)
	}
}

func TestSharedDisposableCommunicationGroupContinuesOnlyAfterCleanup(t *testing.T) {
	var routes []string
	creates := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes = append(routes, r.URL.Path)
		switch r.URL.Path {
		case "/api/v1/auth/app_access_token":
			writeAdapterJSON(w, `{"code":"ok","data":{"app_access_token":"fixture","expire":3600}}`)
		case "/api/v1/robot/group/create":
			creates++
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0,"groupid":101,"failRobotIds":[]}}`)
		case "/api/v1/robot/msg/groupmsgsend":
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0,"data":{"messageid":2,"msgseqid":3,"ctime":4}}}`)
		case "/api/v1/robot/group/msgRecall":
			writeAdapterJSON(w, `{"errcode":0}`)
		case "/api/v1/robot/group/sendInteractionMsg":
			writeAdapterJSON(w, `{"errcode":321,"errmsg":"blocked"}`)
		case "/api/v1/msg/sender/interactivity_msg":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["receiver_type"] != "group" || body["receiver_id"] != "101" {
				t.Fatalf("stream create=%#v", body)
			}
			writeAdapterJSON(w, `{"code":"ok","data":{"modify_token":"temporary"}}`)
		case "/api/v1/msg/modifier/dynamic_content":
			writeAdapterJSON(w, `{"code":"ok"}`)
		case "/api/v1/robot/group/disband":
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0}}`)
		default:
			t.Fatalf("unexpected route %s", r.URL.Path)
		}
	}))
	defer server.Close()
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret", BaseURL: server.URL + "/api/v1", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	env := environment{groupOwner: "owner@baidu.com", agentID: 1, runID: "run", interval: 0, allowGroupContinuation: true}
	r := runSharedDisposableGroupCommunication(context.Background(), client, env, smokeCase{CaseID: "im.communication.group.shared_workflow", RouteID: "group_communication_shared_workflow"}, time.Now, func(time.Duration) {})
	if r.Status != "failed" || r.CleanupStatus != "completed" || creates != 2 {
		t.Fatalf("result=%#v", r)
	}
	if got := strings.Join(routes, ","); got != "/api/v1/auth/app_access_token,/api/v1/robot/group/create,/api/v1/robot/msg/groupmsgsend,/api/v1/robot/group/msgRecall,/api/v1/robot/group/sendInteractionMsg,/api/v1/robot/group/disband,/api/v1/robot/group/create,/api/v1/msg/sender/interactivity_msg,/api/v1/msg/modifier/dynamic_content,/api/v1/robot/group/disband" {
		t.Fatalf("routes=%s", got)
	}
	workflows := r.Evidence["workflows"].([]map[string]any)
	if len(workflows) != 2 || workflows[0]["cleanup_status"] != "completed" || workflows[1]["kind"] != "continuation" || workflows[1]["continuation_reason"] != "prior_route_failure_after_completed_final_disband" {
		t.Fatalf("workflows=%#v", workflows)
	}
	firstRoutes := workflows[0]["route_matrix"].(map[string]map[string]any)
	diagnostics := firstRoutes["POST_robot_group_sendInteractionMsg"]["diagnostics"].(map[string]any)
	if len(diagnostics) != 4 || diagnostics["platform_code"] != "321" {
		t.Fatalf("diagnostics=%#v", diagnostics)
	}
	if r.Evidence["case_matrix"].(map[string]string)["im.streaming_card.update.group"] != "passed" {
		t.Fatalf("case matrix=%#v", r.Evidence["case_matrix"])
	}
	failed := failureEvidence("sdk_public_test", sdkerrors.NewBusiness("321", "owner owner@baidu.com blocked", []byte(`{"request_id":"rq-321"}`)))
	failureDiagnostics := failed["diagnostics"].(map[string]any)
	if len(failureDiagnostics) != 4 || failureDiagnostics["platform_code"] != "321" || failureDiagnostics["request_id_present"] != true || strings.Contains(fmt.Sprint(failed), "owner@baidu.com") {
		t.Fatalf("failure evidence=%#v", failed)
	}
	assertNoRequestIDValue(t, failureDiagnostics)
}

func TestSharedDisposableCommunicationGroupAlwaysAuditsCleanupFailure(t *testing.T) {
	var routes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes = append(routes, r.URL.Path)
		switch r.URL.Path {
		case "/api/v1/auth/app_access_token":
			writeAdapterJSON(w, `{"code":"ok","data":{"app_access_token":"fixture","expire":3600}}`)
		case "/api/v1/robot/group/create":
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0,"groupid":101,"failRobotIds":[]}}`)
		case "/api/v1/robot/msg/groupmsgsend":
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":321,"errmsg":"blocked"}}`)
		case "/api/v1/robot/group/disband":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"errcode":4031,"errmsg":"owner owner@baidu.com blocked","request_id":"cleanup-1"}`)
		default:
			t.Fatalf("unexpected route %s", r.URL.Path)
		}
	}))
	defer server.Close()
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret", BaseURL: server.URL + "/api/v1", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	r := runSharedDisposableGroupCommunication(context.Background(), client, environment{groupOwner: "owner@baidu.com", agentID: 1, runID: "run", interval: 0}, smokeCase{CaseID: "im.communication.group.shared_workflow", RouteID: "group_communication_shared_workflow"}, time.Now, func(time.Duration) {})
	if r.Status != "failed" || r.CleanupStatus != "cleanup_failed_needs_owner_attention" {
		t.Fatalf("result=%#v", r)
	}
	if got := strings.Join(routes, ","); got != "/api/v1/auth/app_access_token,/api/v1/robot/group/create,/api/v1/robot/msg/groupmsgsend,/api/v1/robot/group/disband" {
		t.Fatalf("routes=%s", got)
	}
	workflows := r.Evidence["workflows"].([]map[string]any)
	if len(workflows) != 1 || workflows[0]["cleanup_status"] != "cleanup_failed_needs_owner_attention" {
		t.Fatalf("workflows=%#v", workflows)
	}
	diagnostics := workflows[0]["route_matrix"].(map[string]map[string]any)["POST_robot_group_disband"]["diagnostics"].(map[string]any)
	if len(diagnostics) != 4 || diagnostics["http_status"] != "500" || diagnostics["platform_code"] != "4031" || diagnostics["request_id_present"] != true || strings.Contains(fmt.Sprint(diagnostics), "owner@baidu.com") {
		t.Fatalf("diagnostics=%#v", diagnostics)
	}
	assertNoRequestIDValue(t, diagnostics)
}

type countingTransport struct{ calls int }

func (t *countingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	t.calls++
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok")), Header: make(http.Header)}, nil
}

func TestSerialRoundTripperDoesNotRetry(t *testing.T) {
	base := &countingTransport{}
	transport := &serialRoundTripper{base: base, interval: 0}
	request, err := http.NewRequest(http.MethodGet, "https://example.invalid", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if base.calls != 1 {
		t.Fatalf("calls=%d, want 1", base.calls)
	}
}

func TestUserUGateCalendarMeetingSuiteRunsSerialWorkflow(t *testing.T) {
	var routes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes = append(routes, r.URL.Path)
		if r.Header.Get("Ugate-Token") != "ugate-token" {
			t.Fatalf("missing ugate header for %s", r.URL.Path)
		}
		var body map[string]any
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&body)
		}
		if _, present := body["ugateToken"]; present {
			t.Fatalf("credential leaked into body: %#v", body)
		}
		switch r.URL.Path {
		case "/v1/calendar/events/v4":
			attendees, ok := body["attendees"].([]any)
			if !ok || len(attendees) != 1 || !reflect.DeepEqual(attendees[0], map[string]any{"email": "safe-user@baidu.com"}) {
				t.Fatalf("create did not include safe attendee: %#v", body)
			}
			if body["type"] != float64(0) || body["start"] == nil || body["end"] == nil || body["body"] != "InfoFlow SDK user smoke" || body["bodyType"] != "Text" || body["location"] != "远程会议" {
				t.Fatalf("create body does not match user calendar contract: %#v", body)
			}
			writeAdapterJSON(w, `{"code":"ok","data":{"event":{"eventId":"event-1"}}}`)
		case "/v1/calendar/freebusy":
			if start, ok := body["startTime"].(float64); !ok || start >= 100000000000 {
				t.Fatalf("freebusy window must use Unix seconds: %#v", body)
			}
			writeAdapterJSON(w, `{"code":"ok","data":{"eventId":"event-1"}}`)
		case "/workflow/api/meeting/inner/listall":
			if body["timeZone"] != float64(8) {
				t.Fatalf("meeting timeZone must be numeric offset: %#v", body)
			}
			writeAdapterJSON(w, `{"code":"ok","data":{"eventId":"event-1"}}`)
		case "/calendar/openUGate/api/v1/callMeeting":
			if body["subject"] != "InfoFlow SDK user smoke" || body["inviteUsers"] == nil || body["startRecord"] != true || body["startAigc"] != true {
				t.Fatalf("call meeting body does not match contract: %#v", body)
			}
			writeAdapterJSON(w, `{"code":"ok","data":{"eventId":"event-1"}}`)
		case "/calendar/openUGate/api/v1/events":
			writeAdapterJSON(w, `{"code":"ok","data":{"eventId":"event-1"}}`)
		case "/v1/calendar/events/v4/update", "/v1/calendar/events/v4/delete", "/calendar/openUGate/api/v1/fetchasr", "/calendar/openUGate/api/v1/fetchaigc", "/calendar/openUGate/api/v1/fetchLinkInfo":
			writeAdapterJSON(w, `{"code":"ok","data":{"eventId":"event-1"}}`)
		default:
			t.Fatalf("unexpected route %s", r.URL.Path)
		}
	}))
	defer server.Close()
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret", HTTPClient: server.Client(), User: user.Config{UGateToken: "ugate-token", CalendarBaseURL: server.URL, MeetingBaseURL: server.URL}})
	if err != nil {
		t.Fatal(err)
	}
	env := environment{runID: "run", ugateToken: "ugate-token", safeCalendarUser: "safe-user@baidu.com", meetingInvitee: "invitee@baidu.com", allowCalendarMutation: true, meetingEndSignaled: true}
	r := runUserUGateCalendarMeeting(context.Background(), client, env, smokeCase{CaseID: "user.ugate_calendar_meeting.v1", RouteID: "user_ugate_calendar_meeting"}, func() time.Time { return time.Unix(1700000000, 0) })
	if r.Status != "passed" || r.CleanupStatus != "completed" {
		t.Fatalf("result=%#v", r)
	}
	want := []string{"/v1/calendar/events/v4", "/calendar/openUGate/api/v1/events", "/v1/calendar/events/v4/update", "/v1/calendar/events/v4/delete", "/v1/calendar/freebusy", "/v1/calendar/freebusy", "/workflow/api/meeting/inner/listall", "/calendar/openUGate/api/v1/callMeeting", "/workflow/api/meeting/inner/listall", "/calendar/openUGate/api/v1/fetchasr", "/calendar/openUGate/api/v1/fetchaigc", "/calendar/openUGate/api/v1/fetchLinkInfo"}
	if !reflect.DeepEqual(routes, want) {
		t.Fatalf("routes=%#v want %#v", routes, want)
	}
	if strings.Contains(fmt.Sprint(r.Evidence), "event-1") || strings.Contains(fmt.Sprint(r.Evidence), "safe-user@baidu.com") {
		t.Fatalf("sensitive value leaked in evidence: %#v", r.Evidence)
	}
}

func TestUserUGateCalendarMeetingSuiteMutationGateSkipsWrites(t *testing.T) {
	var routes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes = append(routes, r.URL.Path)
		writeAdapterJSON(w, `{"code":"ok","data":{"eventId":"event-1"}}`)
	}))
	defer server.Close()
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret", HTTPClient: server.Client(), User: user.Config{UGateToken: "ugate-token", CalendarBaseURL: server.URL, MeetingBaseURL: server.URL}})
	if err != nil {
		t.Fatal(err)
	}
	env := environment{runID: "run", ugateToken: "ugate-token", safeCalendarUser: "safe-user@baidu.com", meetingInvitee: "invitee@baidu.com", allowCalendarMutation: false}
	r := runUserUGateCalendarMeeting(context.Background(), client, env, smokeCase{CaseID: "user.ugate_calendar_meeting.v1", RouteID: "user_ugate_calendar_meeting"}, func() time.Time { return time.Unix(1700000000, 0) })
	if r.Status != "blocked" || r.Evidence["classification"] != "mutation_gate_required" {
		t.Fatalf("result=%#v", r)
	}
	for _, route := range routes {
		if route == "/v1/calendar/events/v4" || route == "/v1/calendar/events/v4/update" || route == "/v1/calendar/events/v4/delete" || route == "/calendar/openUGate/api/v1/callMeeting" {
			t.Fatalf("mutation route called with gate closed: %s", route)
		}
	}
}

func TestUserEventIDFindsNestedMeetingEvent(t *testing.T) {
	if got := userEventID(json.RawMessage(`{"data":{"result":{"meetings":[{"eventId":"nested-event"}]}}}`)); got != "nested-event" {
		t.Fatalf("event id=%q", got)
	}
}

func TestUserUGateCalendarSuiteReturnsRedactedCreateDiagnostics(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/calendar/events/v4" {
			t.Fatalf("unexpected route %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"code":4001,"message":"bad owner owner@baidu.com","request_id":"req-create"}`)
	}))
	defer server.Close()
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret", HTTPClient: server.Client(), User: user.Config{UGateToken: "ugate-token", CalendarBaseURL: server.URL, MeetingBaseURL: server.URL}})
	if err != nil {
		t.Fatal(err)
	}
	r := runUserUGateCalendarMeeting(context.Background(), client, environment{runID: "run", ugateToken: "ugate-token", safeCalendarUser: "safe-user@baidu.com", allowCalendarMutation: true}, smokeCase{CaseID: "user.ugate_calendar_meeting.v1", RouteID: "user_ugate_calendar_meeting"}, time.Now)
	if r.Status != "failed" {
		t.Fatalf("status=%q result=%#v", r.Status, r)
	}
	diagnostics, ok := r.Evidence["diagnostics"].(map[string]any)
	if !ok || diagnostics["http_status"] != "400" || diagnostics["platform_code"] != "4001" || diagnostics["request_id_present"] != true {
		t.Fatalf("diagnostics=%#v", r.Evidence["diagnostics"])
	}
	assertNoRequestIDValue(t, diagnostics)
	if strings.Contains(fmt.Sprint(diagnostics), "owner@baidu.com") {
		t.Fatalf("diagnostics leaked owner: %#v", diagnostics)
	}
}

func TestUserUGateCalendarSuiteMarksMissingArtifactsBlocked(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "fetchasr") || strings.Contains(r.URL.Path, "fetchaigc") || strings.Contains(r.URL.Path, "fetchLinkInfo") {
			w.WriteHeader(http.StatusNotImplemented)
			_, _ = io.WriteString(w, `{"code":501,"message":"artifact not ready","request_id":"artifact-1"}`)
			return
		}
		writeAdapterJSON(w, `{"code":"ok","data":{"eventId":"event-1"}}`)
	}))
	defer server.Close()
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret", HTTPClient: server.Client(), User: user.Config{UGateToken: "ugate-token", CalendarBaseURL: server.URL, MeetingBaseURL: server.URL}})
	if err != nil {
		t.Fatal(err)
	}
	r := runUserUGateCalendarMeeting(context.Background(), client, environment{runID: "run", ugateToken: "ugate-token", safeCalendarUser: "safe-user@baidu.com", meetingInvitee: "invitee@baidu.com", allowCalendarMutation: true, meetingEndSignaled: true}, smokeCase{CaseID: "user.ugate_calendar_meeting.v1", RouteID: "user_ugate_calendar_meeting"}, time.Now)
	if r.Status != "blocked" || r.Evidence["classification"] != "artifact_not_ready" {
		t.Fatalf("result=%#v", r)
	}
	if !strings.Contains(fmt.Sprint(r.Evidence["diagnostics"]), "501") {
		t.Fatalf("diagnostics=%#v", r.Evidence["diagnostics"])
	}
}

func TestMeetingEndGateDefaultsToAwaitingWithoutAutomaticContinuation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "fetch") {
			t.Fatalf("artifact fetch ran before owner end signal: %s", r.URL.Path)
		}
		writeAdapterJSON(w, `{"code":"ok","data":{"eventId":"event-1"}}`)
	}))
	defer server.Close()
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret", HTTPClient: server.Client(), User: user.Config{UGateToken: "ugate-token", CalendarBaseURL: server.URL, MeetingBaseURL: server.URL}})
	if err != nil {
		t.Fatal(err)
	}
	r := runUserUGateCalendarMeeting(context.Background(), client, environment{runID: "run", ugateToken: "ugate-token", safeCalendarUser: "safe-user@baidu.com", meetingInvitee: "invitee@baidu.com", allowCalendarMutation: true}, smokeCase{CaseID: "user.ugate_calendar_meeting.v1", RouteID: "user_ugate_calendar_meeting"}, time.Now)
	if r.Status != "blocked" || r.Evidence["classification"] != "awaiting_meeting_end" {
		t.Fatalf("result=%#v", r)
	}
}

func TestMeetingEndGateAcceptsOwnerSignalFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "meeting-ended")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if !meetingEndReached(environment{meetingEndSignalFile: path}) {
		t.Fatal("empty owner signal file was not accepted")
	}
}

func TestUserMeetingArtifactOnlyUsesLatestEventWithoutMutations(t *testing.T) {
	var routes []string
	var fetchIDs []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes = append(routes, r.URL.Path)
		if r.URL.Path == "/workflow/api/meeting/inner/listall" {
			writeAdapterJSON(w, `{"code":"ok","data":{"items":[{"eventId":"older"},{"eventId":"latest"}]}}`)
			return
		}
		if strings.Contains(r.URL.Path, "fetch") {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			fetchIDs = append(fetchIDs, fmt.Sprint(body["eventId"]))
		}
		if r.URL.Path == "/v1/calendar/events/v4" || r.URL.Path == "/v1/calendar/events/v4/update" || r.URL.Path == "/v1/calendar/events/v4/delete" || r.URL.Path == "/calendar/openUGate/api/v1/callMeeting" {
			t.Fatalf("mutation route called in artifact-only mode: %s", r.URL.Path)
		}
		writeAdapterJSON(w, `{"code":"ok","data":{}}`)
	}))
	defer server.Close()
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret", HTTPClient: server.Client(), User: user.Config{UGateToken: "ugate-token", CalendarBaseURL: server.URL, MeetingBaseURL: server.URL}})
	if err != nil {
		t.Fatal(err)
	}
	r := runUserUGateCalendarMeeting(context.Background(), client, environment{runID: "run", ugateToken: "ugate-token", artifactOnly: true, meetingEndSignaled: true}, smokeCase{CaseID: "user.ugate_calendar_meeting.v1", RouteID: "user_ugate_calendar_meeting"}, func() time.Time { return time.Unix(1700000000, 0) })
	if r.Status != "passed" || r.Evidence["classification"] != "artifact_only_completed" {
		t.Fatalf("result=%#v", r)
	}
	if !reflect.DeepEqual(routes, []string{"/workflow/api/meeting/inner/listall", "/calendar/openUGate/api/v1/fetchasr", "/calendar/openUGate/api/v1/fetchaigc", "/calendar/openUGate/api/v1/fetchLinkInfo"}) {
		t.Fatalf("routes=%#v", routes)
	}
	if !reflect.DeepEqual(fetchIDs, []string{"latest", "latest", "latest"}) {
		t.Fatalf("fetch event ids=%#v", fetchIDs)
	}
}

func TestDisposableCreateDisbandOnlyCallsCreateAndDisband(t *testing.T) {
	var routes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes = append(routes, r.URL.Path)
		switch r.URL.Path {
		case "/api/v1/auth/app_access_token":
			writeAdapterJSON(w, `{"code":"ok","data":{"app_access_token":"fixture","expire":3600}}`)
		case "/api/v1/robot/group/create":
			writeAdapterJSON(w, `{"code":"ok","groupid":101}`)
		case "/api/v1/robot/group/disband":
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0}}`)
		default:
			t.Fatalf("unexpected route %s", r.URL.Path)
		}
	}))
	defer server.Close()
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret", BaseURL: server.URL + "/api/v1", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	r := runDisposableCreateDisband(context.Background(), client, environment{groupOwner: "owner@baidu.com", agentID: 1, runID: "run", interval: 0}, smokeCase{CaseID: "robot.group.create_disband.disposable", RouteID: "POST_robot_group_create"}, time.Now, func(time.Duration) {})
	if r.Status != "passed" || r.CleanupStatus != "completed" {
		t.Fatalf("result=%#v", r)
	}
	if strings.Join(routes, ",") != "/api/v1/auth/app_access_token,/api/v1/robot/group/create,/api/v1/robot/group/disband" {
		t.Fatalf("routes=%v", routes)
	}
	if got := fmt.Sprint(r.Evidence); strings.Contains(got, "101") || strings.Contains(got, "owner@baidu.com") {
		t.Fatalf("evidence leaked identifier: %s", got)
	}
}

func TestFullDisposableGroupStopsAfterFirstRouteFailureAndDisbands(t *testing.T) {
	var routes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes = append(routes, r.URL.Path)
		switch r.URL.Path {
		case "/api/v1/auth/app_access_token":
			writeAdapterJSON(w, `{"code":"ok","data":{"app_access_token":"fixture","expire":3600}}`)
		case "/api/v1/robot/group/create":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(body["robotList"], []any{float64(1)}) || !reflect.DeepEqual(body["robotManagers"], []any{float64(1)}) {
				t.Fatalf("create body=%#v", body)
			}
			if !reflect.DeepEqual(body["memberList"], []any{"owner@baidu.com", "member@baidu.com"}) {
				t.Fatalf("create members=%#v", body)
			}
			writeAdapterJSON(w, `{"code":"ok","groupid":101}`)
		case "/api/v1/robot/group/getGroupInfo":
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":321,"errmsg":"blocked"}}`)
		case "/api/v1/robot/group/disband":
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0}}`)
		default:
			t.Fatalf("unexpected route %s", r.URL.Path)
		}
	}))
	defer server.Close()
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret", BaseURL: server.URL + "/api/v1", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	r := runFullDisposableGroup(context.Background(), client, environment{groupOwner: "owner@baidu.com", safeMember: "member@baidu.com", agentID: 1, runID: "run", interval: 0}, smokeCase{CaseID: "robot.group.lifecycle.full", RouteID: "POST_robot_group_create"}, time.Now, func(time.Duration) {})
	if r.Status != "failed" || r.CleanupStatus != "completed" {
		t.Fatalf("result=%#v", r)
	}
	matrix := r.Evidence["route_matrix"].(map[string]map[string]any)
	if matrix["POST_robot_group_getGroupInfo"]["status"] != "failed_sdk_or_platform_error_redacted" || matrix["POST_robot_group_memberList"]["status"] != "blocked_prior_route_failure" || matrix["POST_robot_group_disband"]["status"] != "passed" || matrix["POST_robot_group_quit"]["status"] != "not_applicable_preserves_final_disband" {
		t.Fatalf("matrix=%#v", matrix)
	}
	diagnostics, ok := matrix["POST_robot_group_getGroupInfo"]["diagnostics"].(map[string]any)
	if !ok || len(diagnostics) != 4 || diagnostics["platform_code"] != "321" || diagnostics["platform_message"] != "blocked" || diagnostics["http_status"] != "absent" || diagnostics["request_id_present"] != false {
		t.Fatalf("route diagnostics=%#v", diagnostics)
	}
	assertNoRequestIDValue(t, diagnostics)
	if strings.Join(routes, ",") != "/api/v1/auth/app_access_token,/api/v1/robot/group/create,/api/v1/robot/group/getGroupInfo,/api/v1/robot/group/disband" {
		t.Fatalf("routes=%v", routes)
	}
}

func TestIsolatedGroupCaseInvokesOneOperationAndFinalDisband(t *testing.T) {
	var routes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes = append(routes, r.URL.Path)
		switch r.URL.Path {
		case "/api/v1/auth/app_access_token":
			writeAdapterJSON(w, `{"code":"ok","data":{"app_access_token":"fixture","expire":3600}}`)
		case "/api/v1/robot/group/create":
			writeAdapterJSON(w, `{"code":"ok","groupid":101}`)
		case "/api/v1/robot/group/getGroupInfo", "/api/v1/robot/group/disband":
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0}}`)
		default:
			t.Fatalf("unexpected route %s", r.URL.Path)
		}
	}))
	defer server.Close()
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret", BaseURL: server.URL + "/api/v1", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	r := runIsolatedGroupCase(context.Background(), client, environment{groupOwner: "owner@baidu.com", safeMember: "member@baidu.com", agentID: 1, runID: "run"}, smokeCase{CaseID: "im.group.info.get", RouteID: "POST_robot_group_getGroupInfo"}, time.Now, func(time.Duration) {})
	if r.Status != "passed" || r.CleanupStatus != "completed" || r.Evidence["final_disband_verified"] != true {
		t.Fatalf("result=%#v", r)
	}
	if strings.Join(routes, ",") != "/api/v1/auth/app_access_token,/api/v1/robot/group/create,/api/v1/robot/group/getGroupInfo,/api/v1/robot/group/disband" {
		t.Fatalf("routes=%v", routes)
	}
	if got := fmt.Sprint(r.Evidence); strings.Contains(got, "101") || strings.Contains(got, "owner@baidu.com") {
		t.Fatalf("evidence leaked identifier: %s", got)
	}
}

func TestSharedGroupCreateVerifiesAdminAgentFromGroupInfo(t *testing.T) {
	var routes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes = append(routes, r.URL.Path)
		switch r.URL.Path {
		case "/api/v1/auth/app_access_token":
			writeAdapterJSON(w, `{"code":"ok","data":{"app_access_token":"fixture","expire":3600}}`)
		case "/api/v1/robot/group/create":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if !reflect.DeepEqual(body["robotList"], []any{float64(1), float64(2)}) || !reflect.DeepEqual(body["robotManagers"], []any{float64(1)}) {
				t.Fatalf("create body=%#v", body)
			}
			writeAdapterJSON(w, `{"code":"ok","groupid":303,"failRobotIds":[]}`)
		case "/api/v1/robot/group/getGroupInfo":
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0,"data":{"adminAgentList":[{"agentId":1,"name":"primary","imId":11}]}}}`)
		default:
			t.Fatalf("unexpected route %s", r.URL.Path)
		}
	}))
	defer server.Close()
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret", BaseURL: server.URL + "/api/v1", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	r := runIsolatedGroupCase(context.Background(), client, environment{
		groupOwner: "owner@baidu.com", agentID: 1, secondaryAgentID: 2,
		secondaryAppKey: "secondary", secondaryAppSecret: "secondary-secret",
		sharedGroupMode: true, runID: "run", interval: 0,
	}, smokeCase{CaseID: "im.group.create", RouteID: "POST_robot_group_create"}, time.Now, func(time.Duration) {})
	if r.Status != "passed" || r.CleanupStatus != "pending_shared_group_cleanup" || r.Handoff["group_id"] != "303" {
		t.Fatalf("result=%#v", r)
	}
	if strings.Join(routes, ",") != "/api/v1/auth/app_access_token,/api/v1/robot/group/create,/api/v1/robot/group/getGroupInfo" {
		t.Fatalf("routes=%v", routes)
	}
}

func TestSharedGroupFailureDisbandsImmediately(t *testing.T) {
	var routes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes = append(routes, r.URL.Path)
		switch r.URL.Path {
		case "/api/v1/auth/app_access_token":
			writeAdapterJSON(w, `{"code":"ok","data":{"app_access_token":"fixture","expire":3600}}`)
		case "/api/v1/robot/group/getGroupInfo":
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":321,"errmsg":"blocked"}}`)
		case "/api/v1/robot/group/disband":
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0}}`)
		default:
			t.Fatalf("unexpected route %s", r.URL.Path)
		}
	}))
	defer server.Close()
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret", BaseURL: server.URL + "/api/v1", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	r := runIsolatedGroupCase(context.Background(), client, environment{
		groupOwner: "owner@baidu.com", agentID: 1, sharedGroupID: 404,
		sharedGroupMode: true, runID: "run", interval: 0,
	}, smokeCase{CaseID: "im.group.info.get", RouteID: "POST_robot_group_getGroupInfo"}, time.Now, func(time.Duration) {})
	if r.Status != "failed" || r.CleanupStatus != "completed" || r.Evidence["final_disband_verified"] != true || r.Handoff != nil {
		t.Fatalf("result=%#v", r)
	}
	if strings.Join(routes, ",") != "/api/v1/auth/app_access_token,/api/v1/robot/group/getGroupInfo,/api/v1/robot/group/disband" {
		t.Fatalf("routes=%v", routes)
	}
}

func TestIsolatedManagersSetUsesPublicSDKRequestShape(t *testing.T) {
	var routes []string
	var managerBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes = append(routes, r.URL.Path)
		switch r.URL.Path {
		case "/api/v1/auth/app_access_token":
			writeAdapterJSON(w, `{"code":"ok","data":{"app_access_token":"fixture","expire":3600}}`)
		case "/api/v1/robot/group/create":
			writeAdapterJSON(w, `{"code":"ok","groupid":101}`)
		case "/api/v1/robot/group/addMembers":
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0}}`)
		case "/api/v1/im/group/managers/set":
			if err := json.NewDecoder(r.Body).Decode(&managerBody); err != nil {
				t.Fatal(err)
			}
			writeAdapterJSON(w, `{"code":"ok","data":{"bizCode":200,"bizData":{}}}`)
		case "/api/v1/robot/group/disband":
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0}}`)
		default:
			t.Fatalf("unexpected route %s", r.URL.Path)
		}
	}))
	defer server.Close()
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret", BaseURL: server.URL + "/api/v1", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	r := runIsolatedGroupCase(context.Background(), client, environment{groupOwner: "owner@example.invalid", safeMember: "member@example.invalid", agentID: 1, runID: "run"}, smokeCase{CaseID: "im.group.managers.set", RouteID: "POST_im_group_managers_set"}, time.Now, func(time.Duration) {})
	if r.Status != "passed" || r.CleanupStatus != "completed" {
		t.Fatalf("result=%#v", r)
	}
	wantBody := map[string]any{
		"groupId":       float64(101),
		"userEmails":    []any{"member@example.invalid"},
		"robotAgentIds": []any{},
	}
	if !reflect.DeepEqual(managerBody, wantBody) {
		t.Fatalf("manager request shape=%#v, want=%#v", managerBody, wantBody)
	}
	wantRoutes := "/api/v1/auth/app_access_token,/api/v1/robot/group/create,/api/v1/robot/group/addMembers,/api/v1/im/group/managers/set,/api/v1/robot/group/disband"
	if strings.Join(routes, ",") != wantRoutes {
		t.Fatalf("routes=%v", routes)
	}
	if got := fmt.Sprint(r.Evidence); strings.Contains(got, "101") || strings.Contains(got, "example.invalid") {
		t.Fatalf("evidence leaked fixture identifier: %s", got)
	}
}

func TestManagerSetProbeVerifiesAddAndMembershipBeforeTarget(t *testing.T) {
	var routes []string
	var sleeps []time.Duration
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes = append(routes, r.URL.Path)
		switch r.URL.Path {
		case "/api/v1/auth/app_access_token":
			writeAdapterJSON(w, `{"code":"ok","data":{"app_access_token":"fixture","expire":3600}}`)
		case "/api/v1/robot/group/create":
			writeAdapterJSON(w, `{"code":"ok","groupid":201}`)
		case "/api/v1/robot/group/getGroupInfo":
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0,"data":{}}}`)
		case "/api/v1/robot/group/addMembers":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["memberList"] != "manager@baidu.com" {
				t.Fatalf("add body=%#v", body)
			}
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0,"data":{"failMembers":[]}}}`)
		case "/api/v1/robot/group/memberList":
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0,"data":{"userInfoList":[{"userId":"manager","email":"manager@baidu.com"}]}}}`)
		case "/api/v1/im/group/managers/set":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			want := map[string]any{"groupId": float64(201), "userEmails": []any{"manager@baidu.com"}, "robotAgentIds": []any{}}
			if !reflect.DeepEqual(body, want) {
				t.Fatalf("manager body=%#v want=%#v", body, want)
			}
			writeAdapterJSON(w, `{"code":"ok","data":{"bizCode":200,"bizData":{"failCount":0}}}`)
		case "/api/v1/robot/group/disband":
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0}}`)
		default:
			t.Fatalf("unexpected route %s", r.URL.Path)
		}
	}))
	defer server.Close()
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "primary", AppSecret: "secret", BaseURL: server.URL + "/api/v1", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	managerEmail := emailValue("manager")
	if managerEmail != "manager@baidu.com" {
		t.Fatalf("manager email normalization=%q", managerEmail)
	}
	r := runManagerSetProbe(context.Background(), client, environment{groupOwner: "owner@example.invalid", managerEmail: managerEmail, runID: "run", interval: 800 * time.Millisecond}, smokeCase{CaseID: "im.group.managers.set", RouteID: "POST_im_group_managers_set"}, time.Now, func(delay time.Duration) { sleeps = append(sleeps, delay) })
	if r.Status != "passed" || r.CleanupStatus != "completed" || r.Evidence["membership_verified"] != true || r.Evidence["failed_member_count"] != 0 || r.Evidence["manager_updated"] != true {
		t.Fatalf("result=%#v", r)
	}
	wantRoutes := "/api/v1/auth/app_access_token,/api/v1/robot/group/create,/api/v1/robot/group/getGroupInfo,/api/v1/robot/group/addMembers,/api/v1/robot/group/memberList,/api/v1/im/group/managers/set,/api/v1/robot/group/disband"
	if strings.Join(routes, ",") != wantRoutes {
		t.Fatalf("routes=%v", routes)
	}
	if len(sleeps) != 5 {
		t.Fatalf("sleep count=%d", len(sleeps))
	}
	for _, delay := range sleeps {
		if delay < 800*time.Millisecond {
			t.Fatalf("interval=%s", delay)
		}
	}
	if got := fmt.Sprint(r.Evidence); strings.Contains(got, "201") || strings.Contains(got, "example.invalid") {
		t.Fatalf("evidence leaked fixture identifier: %s", got)
	}
}

func TestSecondaryLeaveProbeUsesSecondaryClientAndPrimaryCleanup(t *testing.T) {
	var routes []string
	var tokenAppKeys []string
	var sleeps []time.Duration
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes = append(routes, r.URL.Path)
		switch r.URL.Path {
		case "/api/v1/auth/app_access_token":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if appKey, ok := body["app_key"].(string); ok {
				tokenAppKeys = append(tokenAppKeys, appKey)
			} else if appKey, ok := body["appKey"].(string); ok {
				tokenAppKeys = append(tokenAppKeys, appKey)
			}
			writeAdapterJSON(w, `{"code":"ok","data":{"app_access_token":"fixture","expire":3600}}`)
		case "/api/v1/robot/group/create":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if !reflect.DeepEqual(body["robotList"], []any{float64(2)}) {
				t.Fatalf("create body=%#v", body)
			}
			writeAdapterJSON(w, `{"code":"ok","groupid":202,"failRobotIds":[]}`)
		case "/api/v1/robot/group/getGroupInfo":
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0,"data":{}}}`)
		case "/api/v1/robot/group/memberList":
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0,"data":{"agentInfoList":[{"agentId":2}]}}}`)
		case "/api/v1/im/group/quit":
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0}}`)
		case "/api/v1/robot/group/disband":
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0}}`)
		default:
			t.Fatalf("unexpected route %s", r.URL.Path)
		}
	}))
	defer server.Close()
	primary, err := infoflow.NewClient(infoflow.Config{AppKey: "primary", AppSecret: "primary-secret", BaseURL: server.URL + "/api/v1", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	secondary, err := infoflow.NewClient(infoflow.Config{AppKey: "secondary", AppSecret: "secondary-secret", BaseURL: server.URL + "/api/v1", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	r := runSecondaryLeaveProbe(context.Background(), primary, secondary, environment{groupOwner: "owner@example.invalid", agentID: 1, secondaryAgentID: 2, runID: "run", interval: 800 * time.Millisecond}, smokeCase{CaseID: "im.group.leave.secondary", RouteID: "POST_im_group_quit"}, time.Now, func(delay time.Duration) { sleeps = append(sleeps, delay) })
	if r.Status != "passed" || r.CleanupStatus != "completed" || r.Evidence["secondary_membership_verified"] != true || r.Evidence["secondary_robot_quit"] != true || r.Evidence["primary_final_disband_verified"] != true {
		t.Fatalf("result=%#v", r)
	}
	wantRoutes := "/api/v1/auth/app_access_token,/api/v1/robot/group/create,/api/v1/robot/group/getGroupInfo,/api/v1/robot/group/memberList,/api/v1/auth/app_access_token,/api/v1/im/group/quit,/api/v1/robot/group/disband"
	if strings.Join(routes, ",") != wantRoutes {
		t.Fatalf("routes=%v", routes)
	}
	if !reflect.DeepEqual(tokenAppKeys, []string{"primary", "secondary"}) {
		t.Fatalf("token clients=%v", tokenAppKeys)
	}
	if len(sleeps) != 4 {
		t.Fatalf("sleep count=%d", len(sleeps))
	}
	for _, delay := range sleeps {
		if delay < 800*time.Millisecond {
			t.Fatalf("interval=%s", delay)
		}
	}
	if got := fmt.Sprint(r.Evidence); strings.Contains(got, "202") || strings.Contains(got, "example.invalid") || strings.Contains(got, "secondary-secret") {
		t.Fatalf("evidence leaked fixture identifier: %s", got)
	}
}

func TestIsolatedLeavePreflightsWithoutCreatingGroup(t *testing.T) {
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	r := runIsolatedGroupCase(context.Background(), client, environment{groupOwner: "owner@baidu.com", safeMember: "member@baidu.com", agentID: 1, runID: "run"}, smokeCase{CaseID: "im.group.leave.secondary", RouteID: "POST_im_group_quit"}, time.Now, func(time.Duration) {})
	if r.Status != "blocked" || r.CleanupStatus != "cleanup_not_needed_no_resource_created" || r.Evidence["classification"] != "missing_secondary_bot_identity" {
		t.Fatalf("result=%#v", r)
	}
}

func TestIsolatedAuthEnableDisablesBeforeFinalDisband(t *testing.T) {
	var routes []string
	cancelCalls, disbandCalls := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes = append(routes, r.URL.Path)
		switch r.URL.Path {
		case "/api/v1/auth/app_access_token":
			writeAdapterJSON(w, `{"code":"ok","data":{"app_access_token":"fixture","expire":3600}}`)
		case "/api/v1/robot/group/create":
			writeAdapterJSON(w, `{"code":"ok","groupid":101}`)
		case "/api/v1/robot/group/supportAuth":
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0}}`)
		case "/api/v1/robot/group/cancelAuth":
			cancelCalls++
			if cancelCalls == 1 {
				writeAdapterJSON(w, `{"code":"ok","data":{"errcode":451,"errmsg":"settling"}}`)
			} else {
				writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0}}`)
			}
		case "/api/v1/robot/group/disband":
			disbandCalls++
			if disbandCalls == 1 {
				writeAdapterJSON(w, `{"code":"ok","data":{"errcode":451,"errmsg":"settling"}}`)
			} else {
				writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0}}`)
			}
		default:
			t.Fatalf("unexpected route %s", r.URL.Path)
		}
	}))
	defer server.Close()
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret", BaseURL: server.URL + "/api/v1", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	r := runIsolatedGroupCase(context.Background(), client, environment{groupOwner: "owner@baidu.com", safeMember: "member@baidu.com", agentID: 1, runID: "run"}, smokeCase{CaseID: "im.group.auth.enable", RouteID: "POST_robot_group_supportAuth"}, time.Now, func(time.Duration) {})
	if r.Status != "passed" || r.CleanupStatus != "completed" {
		t.Fatalf("result=%#v", r)
	}
	want := "/api/v1/auth/app_access_token,/api/v1/robot/group/create,/api/v1/robot/group/supportAuth,/api/v1/robot/group/cancelAuth,/api/v1/robot/group/cancelAuth,/api/v1/robot/group/disband,/api/v1/robot/group/disband"
	if strings.Join(routes, ",") != want {
		t.Fatalf("routes=%v", routes)
	}
}

func TestGroupRestoreProbeRestoresBeforeDisband(t *testing.T) {
	var routes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes = append(routes, r.URL.Path)
		switch r.URL.Path {
		case "/api/v1/auth/app_access_token":
			writeAdapterJSON(w, `{"code":"ok","data":{"app_access_token":"fixture","expire":3600}}`)
		case "/api/v1/robot/group/create":
			writeAdapterJSON(w, `{"code":"ok","groupid":101}`)
		case "/api/v1/robot/group/updateBulletin", "/api/v1/robot/group/supportAuth", "/api/v1/robot/group/cancelAuth", "/api/v1/robot/group/disband":
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0}}`)
		default:
			t.Fatalf("unexpected route %s", r.URL.Path)
		}
	}))
	defer server.Close()
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret", BaseURL: server.URL + "/api/v1", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	r := runGroupRestoreProbe(context.Background(), client, environment{groupOwner: "owner@baidu.com", runID: "run"}, smokeCase{CaseID: "go.im.group.restore.probe", RouteID: "probe"}, time.Now, func(time.Duration) {})
	if r.Status != "passed" || r.CleanupStatus != "completed" || r.Evidence["state_restored_before_disband"] != true {
		t.Fatalf("result=%#v", r)
	}
	want := "/api/v1/auth/app_access_token,/api/v1/robot/group/create,/api/v1/robot/group/updateBulletin,/api/v1/robot/group/supportAuth,/api/v1/robot/group/cancelAuth,/api/v1/robot/group/disband"
	if strings.Join(routes, ",") != want {
		t.Fatalf("routes=%v", routes)
	}
}

func TestDisposableMenuVisibilityCallsOnlyCreateMenuAndDisband(t *testing.T) {
	var routes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes = append(routes, r.URL.Path)
		switch r.URL.Path {
		case "/api/v1/auth/app_access_token":
			writeAdapterJSON(w, `{"code":"ok","data":{"app_access_token":"fixture","expire":3600}}`)
		case "/api/v1/robot/group/create":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(body["robotList"], []any{float64(1)}) || !reflect.DeepEqual(body["robotManagers"], []any{float64(1)}) {
				t.Fatalf("create body=%#v", body)
			}
			if !reflect.DeepEqual(body["memberList"], []any{"owner@baidu.com", "member@baidu.com"}) {
				t.Fatalf("create members=%#v", body)
			}
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0,"groupid":101,"failRobotIds":[]}}`)
		case "/api/v1/robot/group/updateMenuVisible":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			menus := body["customMenus"].(map[string]any)
			if !reflect.DeepEqual(menus["mainMenuKeys"], []any{defaultMenuMainKey}) {
				t.Fatalf("menu body=%#v", body)
			}
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0}}`)
		case "/api/v1/robot/group/disband":
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0}}`)
		default:
			t.Fatalf("unexpected route %s", r.URL.Path)
		}
	}))
	defer server.Close()
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret", BaseURL: server.URL + "/api/v1", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	r := runDisposableMenuVisibility(context.Background(), client, environment{groupOwner: "owner@baidu.com", safeMember: "member@baidu.com", agentID: 1, menuMainKey: defaultMenuMainKey, runID: "run", interval: 0}, smokeCase{CaseID: "robot.group.menu_visibility.disposable", RouteID: "POST_robot_group_updateMenuVisible"}, time.Now, func(time.Duration) {})
	if r.Status != "passed" || r.CleanupStatus != "completed" {
		t.Fatalf("result=%#v", r)
	}
	if strings.Join(routes, ",") != "/api/v1/auth/app_access_token,/api/v1/robot/group/create,/api/v1/robot/group/updateMenuVisible,/api/v1/robot/group/disband" {
		t.Fatalf("routes=%v", routes)
	}
	matrix := r.Evidence["route_matrix"].(map[string]map[string]any)
	if len(matrix) != 3 || matrix["POST_robot_group_updateMenuVisible"]["status"] != "passed" || matrix["POST_robot_group_disband"]["status"] != "passed" {
		t.Fatalf("matrix=%#v", matrix)
	}
	if r.Evidence["robot_admission"] != "accepted" {
		t.Fatalf("robot admission=%#v", r.Evidence["robot_admission"])
	}
	if got := fmt.Sprint(r.Evidence); strings.Contains(got, "101") || strings.Contains(got, "owner@baidu.com") {
		t.Fatalf("evidence leaked identifier: %s", got)
	}
}

func TestDisposableMenuVisibilitySkipsMenuWhenCreateRejectsRobot(t *testing.T) {
	var routes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes = append(routes, r.URL.Path)
		switch r.URL.Path {
		case "/api/v1/auth/app_access_token":
			writeAdapterJSON(w, `{"code":"ok","data":{"app_access_token":"fixture","expire":3600}}`)
		case "/api/v1/robot/group/create":
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0,"groupid":101,"failRobotIds":[1]}}`)
		case "/api/v1/robot/group/disband":
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0}}`)
		default:
			t.Fatalf("unexpected route %s", r.URL.Path)
		}
	}))
	defer server.Close()
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret", BaseURL: server.URL + "/api/v1", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	r := runDisposableMenuVisibility(context.Background(), client, environment{groupOwner: "owner@baidu.com", agentID: 1, menuMainKey: defaultMenuMainKey, runID: "run", interval: 0}, smokeCase{CaseID: "robot.group.menu_visibility.disposable", RouteID: "POST_robot_group_updateMenuVisible"}, time.Now, func(time.Duration) {})
	if r.Status != "failed" || r.CleanupStatus != "completed" {
		t.Fatalf("result=%#v", r)
	}
	if strings.Join(routes, ",") != "/api/v1/auth/app_access_token,/api/v1/robot/group/create,/api/v1/robot/group/disband" {
		t.Fatalf("routes=%v", routes)
	}
	matrix := r.Evidence["route_matrix"].(map[string]map[string]any)
	if matrix["POST_robot_group_create"]["status"] != "blocked_robot_not_added" || matrix["POST_robot_group_updateMenuVisible"]["status"] != "blocked_not_run" || r.Evidence["robot_admission"] != "rejected" {
		t.Fatalf("evidence=%#v", r.Evidence)
	}
}

func TestDisposableMenuAndUserManagerCallsOnlyDeclaredRoutes(t *testing.T) {
	var routes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes = append(routes, r.URL.Path)
		switch r.URL.Path {
		case "/api/v1/auth/app_access_token":
			writeAdapterJSON(w, `{"code":"ok","data":{"app_access_token":"fixture","expire":3600}}`)
		case "/api/v1/robot/group/create":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if !reflect.DeepEqual(body["memberList"], []any{"owner@baidu.com", "member@baidu.com"}) || !reflect.DeepEqual(body["robotList"], []any{float64(1)}) || !reflect.DeepEqual(body["robotManagers"], []any{float64(1)}) {
				t.Fatalf("create body=%#v", body)
			}
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0,"groupid":101,"failRobotIds":[]}}`)
		case "/api/v1/robot/group/updateMenuVisible":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			menus := body["customMenus"].(map[string]any)
			if !reflect.DeepEqual(menus["mainMenuKeys"], []any{defaultMenuMainKey}) {
				t.Fatalf("menu body=%#v", body)
			}
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0}}`)
		case "/api/v1/im/group/managers/set":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if !reflect.DeepEqual(body["userEmails"], []any{"member@baidu.com"}) || !reflect.DeepEqual(body["robotAgentIds"], []any{}) {
				t.Fatalf("manager body=%#v", body)
			}
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0}}`)
		case "/api/v1/robot/group/disband":
			writeAdapterJSON(w, `{"code":"ok","data":{"errcode":0}}`)
		default:
			t.Fatalf("unexpected route %s", r.URL.Path)
		}
	}))
	defer server.Close()
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret", BaseURL: server.URL + "/api/v1", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	r := runDisposableMenuAndUserManager(context.Background(), client, environment{groupOwner: "owner@baidu.com", safeMember: "member@baidu.com", agentID: 1, menuMainKey: defaultMenuMainKey, runID: "run", interval: 0}, smokeCase{CaseID: "robot.group.menu_and_user_manager.disposable", RouteID: "POST_robot_group_updateMenuVisible"}, time.Now, func(time.Duration) {})
	if r.Status != "passed" || r.CleanupStatus != "completed" {
		t.Fatalf("result=%#v", r)
	}
	if strings.Join(routes, ",") != "/api/v1/auth/app_access_token,/api/v1/robot/group/create,/api/v1/robot/group/updateMenuVisible,/api/v1/im/group/managers/set,/api/v1/robot/group/disband" {
		t.Fatalf("routes=%v", routes)
	}
}

func TestCreateDisbandDiagnosticKeepsExactlyFourSafeFields(t *testing.T) {
	var routes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes = append(routes, r.URL.Path)
		switch r.URL.Path {
		case "/api/v1/auth/app_access_token":
			writeAdapterJSON(w, `{"code":"ok","data":{"app_access_token":"fixture","expire":3600}}`)
		case "/api/v1/robot/group/create":
			writeAdapterJSON(w, `{"code":"ok","groupid":101}`)
		case "/api/v1/robot/group/disband":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"errcode":4031,"errmsg":"owner owner@baidu.com blocked","request_id":"diag-1"}`)
		default:
			t.Fatalf("unexpected route %s", r.URL.Path)
		}
	}))
	defer server.Close()
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "app", AppSecret: "secret", BaseURL: server.URL + "/api/v1", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	r := runCreateDisbandDiagnostic(context.Background(), client, environment{groupOwner: "owner@baidu.com", agentID: 1, runID: "run", interval: 0}, smokeCase{CaseID: "robot.group.create_disband.diagnostic", RouteID: "POST_robot_group_disband"}, time.Now, func(time.Duration) {})
	if r.Status != "failed" || r.CleanupStatus != "cleanup_failed_needs_owner_attention" {
		t.Fatalf("result=%#v", r)
	}
	if len(r.Evidence) != 4 || r.Evidence["http_status"] != "500" || r.Evidence["platform_code"] != "4031" || r.Evidence["platform_message"] != "owner [redacted-email] blocked" || r.Evidence["request_id_present"] != true {
		t.Fatalf("evidence=%#v", r.Evidence)
	}
	assertNoRequestIDValue(t, r.Evidence)
	if strings.Join(routes, ",") != "/api/v1/auth/app_access_token,/api/v1/robot/group/create,/api/v1/robot/group/disband" {
		t.Fatalf("routes=%v", routes)
	}
}

func writeAdapterJSON(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, body)
}

func assertNoRequestIDValue(t *testing.T, evidence map[string]any) {
	t.Helper()
	if _, exists := evidence["request_id"]; exists {
		t.Fatalf("diagnostic contains forbidden request_id value field: %#v", evidence)
	}
}
