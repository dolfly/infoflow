// Command smoke_adapter runs exactly one redacted safe-online smoke case.
// It is deliberately not a matrix runner: orchestration owns ordering,
// dependencies, aggregation, and release decisions.
package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	infoflow "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/events"
	realtime "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/events"
	botim "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/im"
	botrobot "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/robot"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/webhook"
	infows "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/websocket"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/internal/sdkerrors"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/user"
	usercalendar "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/user/calendar"
	userim "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/user/im"
	usermeeting "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/user/meeting"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/userauthorization"
)

const minimumInterval = 800 * time.Millisecond

const robotMenuMinimumInterval = 1200 * time.Millisecond

// defaultMenuMainKey is the owner-provided, real menu configuration used by
// disposable group smoke when an explicit environment override is absent.
// It is not a credential and INFOFLOW_SMOKE_MENU_MAIN_KEY always takes
// precedence for a different approved robot/menu setup.
const defaultMenuMainKey = "key_2901"

// defaultSafeMember is the owner-approved distinct human member for future
// disposable group-management smoke when no explicit member is configured.
const defaultSafeMember = "zhouyue09@baidu.com"

const defaultImageBase64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+/p9sAAAAASUVORK5CYII="

type smokeCase struct {
	CaseID            string `json:"case_id"`
	RouteID           string `json:"route_id"`
	ObservationPolicy string `json:"observation_policy,omitempty"`
}

// UnmarshalJSON accepts both the legacy policy string and the runner's
// structured policy object. The adapter only needs the policy mode; retaining
// the existing string field keeps cleanup and evidence behavior unchanged.
func (c *smokeCase) UnmarshalJSON(data []byte) error {
	type smokeCaseFields struct {
		CaseID            string          `json:"case_id"`
		RouteID           string          `json:"route_id"`
		ObservationPolicy json.RawMessage `json:"observation_policy"`
	}
	var fields smokeCaseFields
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}

	c.CaseID = fields.CaseID
	c.RouteID = fields.RouteID
	c.ObservationPolicy = ""
	policyData := bytes.TrimSpace(fields.ObservationPolicy)
	if len(policyData) == 0 || bytes.Equal(policyData, []byte("null")) {
		return nil
	}
	if policyData[0] == '"' {
		return json.Unmarshal(policyData, &c.ObservationPolicy)
	}
	var policy struct {
		Mode string `json:"mode"`
	}
	if err := json.Unmarshal(policyData, &policy); err != nil {
		return fmt.Errorf("decode observation_policy: %w", err)
	}
	c.ObservationPolicy = policy.Mode
	return nil
}

type result struct {
	SchemaVersion int               `json:"schema_version"`
	RunID         string            `json:"run_id"`
	Language      string            `json:"language"`
	CaseID        string            `json:"case_id"`
	RouteID       string            `json:"route_id"`
	Status        string            `json:"status"`
	CleanupStatus string            `json:"cleanup_status"`
	Evidence      map[string]any    `json:"evidence"`
	Handoff       map[string]string `json:"handoff,omitempty"`
}

type environment struct {
	appKey                      string
	appSecret                   string
	wsAppKey                    string
	wsAppSecret                 string
	wsAppID                     int64
	wsTriggerMode               string
	userID                      string
	groupOwner                  string
	safeMember                  string
	managerEmail                string
	menuMainKey                 string
	agentID                     int64
	secondaryAppKey             string
	secondaryAppSecret          string
	secondaryAgentID            int64
	groupID                     int64
	sharedGroupID               int64
	sharedGroupMode             bool
	diagnosticDir               string
	historyGroup                int64
	runID                       string
	interval                    time.Duration
	resumeAfter                 string
	allowGroupContinuation      bool
	robot2cToken                string
	ugateToken                  string
	userInstanceID              string
	userPermission              string
	allowExistingAuthPrecleanup bool
	existingRobot2CToken        string
	safeCalendarUser            string
	meetingInvitee              string
	allowCalendarMutation       bool
	botCalendarID               string
	botMeetingInvitees          []string
	botMeetingGroupID           int64
	allowBotMutation            bool
	summaryTimeout              time.Duration
	meetingEndSignalFile        string
	meetingEndSignaled          bool
	meetingEndTimeout           time.Duration
	artifactOnly                bool
	includeRawResponse          bool
	correlationDiagnostics      bool
	imageID                     string
	restoreMenuJSON             string
	generatedCallbackURL        string
	generatedCallbackToken      string
	generatedCallbackAESKey     string
}

func main() {
	if err := run(context.Background(), os.Stdin, os.Stdout, os.Getenv, time.Now, time.Sleep); err != nil {
		fmt.Fprintln(os.Stderr, "smoke adapter failed:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, input io.Reader, output io.Writer, getenv func(string) string, now func() time.Time, sleep func(time.Duration)) error {
	var c smokeCase
	if err := json.NewDecoder(io.LimitReader(input, 64<<10)).Decode(&c); err != nil {
		return fmt.Errorf("read case: %w", err)
	}
	if c.CaseID == "" || c.RouteID == "" {
		return errors.New("case_id and route_id are required")
	}
	// Do not inspect credentials unless the explicit live gate is open.
	if getenv("INFOFLOW_RUN_SAFE_ONLINE_SMOKE") != "1" {
		return write(output, baseResult(c, getenv("INFOFLOW_SMOKE_RUN_ID"), "blocked", cleanupFor(c.CaseID), "gate_required"))
	}
	// A missing public facade is a product surface fact, not a credential or
	// resource problem. Report it before attempting to resolve live inputs.
	if terminal, ok := surfaceTerminalResult(c, getenv("INFOFLOW_SMOKE_RUN_ID")); ok {
		return write(output, terminal)
	}
	env, err := readEnvironment(getenv)
	if err != nil {
		return write(output, baseResult(c, getenv("INFOFLOW_SMOKE_RUN_ID"), "blocked", cleanupFor(c.CaseID), "missing_input"))
	}
	client, err := infoflow.NewClient(infoflow.Config{AppKey: env.appKey, AppSecret: env.appSecret, HTTPClient: throttledHTTPClient(env.interval), User: user.Config{Robot2CToken: env.robot2cToken, UGateToken: env.ugateToken}})
	if err != nil {
		return write(output, baseResult(c, env.runID, "failed", cleanupFor(c.CaseID), "client_construction_failed"))
	}

	r := baseResult(c, env.runID, "blocked", cleanupFor(c.CaseID), "unsupported_case")
	switch canonicalCaseID(c.CaseID) {
	case "go.im.group.restore.probe":
		if env.groupOwner == "" {
			r.Evidence = evidence("sdk_public_group_restore_probe", "missing_input")
			break
		}
		r = runGroupRestoreProbe(ctx, client, env, c, now, sleep)
	case "auth.token.issue":
		// GetInfo is the smallest read-only proof that the SDK obtained and used
		// an access token through its public facade.
		_, callErr := client.Bot.Robot.GetInfo(ctx)
		if callErr != nil {
			r.Status, r.Evidence = "failed", evidence("sdk_public_auth_token_issue", classify(callErr))
		} else {
			r.Status, r.Evidence = "passed", evidence("sdk_public_auth_token_issue", "issued_and_used_by_authenticated_read")
		}
	case "robot2c.user_message.ugate_direct_workflow":
		r.Status, r.CleanupStatus, r.Evidence = runUgateDirectUserWorkflow(ctx, env, now, sleep)
	case "robot2c.user_message.workflow":
		if !env.hasUserIdentity() || env.userID == "" || env.groupID <= 0 {
			r.Evidence = evidence("sdk_public_user_message_workflow", "missing_input")
			break
		}
		r.Status, r.CleanupStatus, r.Evidence = runUserMessageWorkflow(ctx, client, env, now)
	case "robot2c.auth.list.before":
		if !env.hasUserIdentityReadOnly() {
			r.Evidence = evidence("sdk_public_user_auth_list", "missing_input")
			break
		}
		var requestCounter requestCounter
		auditClient, clientErr := infoflow.NewClient(infoflow.Config{AppKey: env.appKey, AppSecret: env.appSecret, HTTPClient: countedHTTPClient(env.interval, &requestCounter), User: user.Config{Robot2CToken: env.robot2cToken, UGateToken: env.ugateToken}})
		if clientErr != nil {
			r.Status, r.Evidence = "failed", evidence("sdk_public_user_auth_list", "client_construction_failed")
			break
		}
		listResult, callErr := auditClient.UserAuthorization.List(ctx, userauthorization.ListRequest{InstanceID: env.userInstanceID})
		requestShape := authListRequestShape(env)
		if callErr != nil {
			r.Status, r.Evidence = "failed", failureEvidence("sdk_public_user_auth_list", callErr)
			r.Evidence["request_shape"] = requestShape
			r.Evidence["http_request_count"] = requestCounter.Value()
		} else {
			// The list result itself is intentionally not persisted. The workflow
			// only needs a safe conflict signal before a mutation-capable grant.
			r.Status, r.Evidence = "passed", authListPrecheckEvidence(listResult)
			r.Evidence["request_shape"] = requestShape
			r.Evidence["http_request_count"] = requestCounter.Value()
		}
	case "robot2c.auth.grant":
		if !env.hasUserIdentity() || env.userID == "" {
			r.Evidence = evidence("sdk_public_user_auth_grant", "missing_input")
			break
		}
		newClient, grantSession, _, callErr := grantAuthSuccessClient(ctx, client, env)
		if grantSession != nil {
			_ = grantSession.Disconnect(context.Background())
		}
		if callErr != nil {
			classification, _ := grantWorkflowFailure(callErr)
			r.Status, r.Evidence = "blocked", map[string]any{"method": "sdk_public_user_auth_grant", "classification": classification, "sensitive_values_redacted": true}
			break
		}
		client = newClient
		r.Status, r.CleanupStatus, r.Evidence = "passed", "pending_revoke_cleanup", evidence("sdk_public_user_auth_grant", "grant_open")
	case "robot2c.message.latest_contacts":
		if !env.hasUserIdentity() {
			r.Evidence = evidence("sdk_public_user_latest_contacts", "missing_input")
			break
		}
		// Raw response inspection is an explicit, read-only diagnostic mode for
		// this case only. It never enters grant/summary/revoke workflows.
		maxPages := 5
		if env.includeRawResponse {
			maxPages = 1
		}
		out, callErr := client.User.IM.Message.GetLatestContacts(ctx, userim.LatestContactsRequest{Limit: 20, MaxPages: maxPages, IncludeRaw: env.includeRawResponse})
		if callErr != nil {
			r.Status, r.Evidence = "failed", failureEvidence("sdk_public_user_latest_contacts", callErr)
		} else {
			r.Status, r.Evidence = "passed", latestContactsEvidence(out, env.includeRawResponse)
		}
	case "robot2c.message.create_summary":
		if !env.hasUserIdentity() || env.groupID <= 0 {
			r.Evidence = evidence("sdk_public_user_create_summary", "missing_input")
			break
		}
		end := now().UnixMilli()
		body := map[string]any{"chatId": strconv.FormatInt(env.groupID, 10), "chatType": 2, "startTime": end - int64(time.Hour/time.Millisecond), "endTime": end}
		r.Status, r.Evidence = runSummaryWithWebSocket(ctx, client, env.summaryTimeout, "event.message_summary_result", "sdk_public_user_create_summary", "/im/robot/summary", body, env.correlationDiagnostics, func() (userim.SummaryResult, error) {
			return client.User.IM.Message.CreateSummary(ctx, userim.CreateSummaryRequest{ChatID: strconv.FormatInt(env.groupID, 10), ChatType: "2", StartTime: end - int64(time.Hour/time.Millisecond), EndTime: end})
		})
	case "robot2c.message.import_summary":
		if !env.hasUserIdentity() {
			r.Evidence = evidence("sdk_public_user_import_summary", "missing_input")
			break
		}
		end := now().UnixMilli()
		body := map[string]any{"startQueryTime": strconv.FormatInt(end-int64(time.Hour/time.Millisecond), 10), "endQueryTime": strconv.FormatInt(end, 10)}
		r.Status, r.Evidence = runSummaryWithWebSocket(ctx, client, env.summaryTimeout, "event.important_msg_summary_result", "sdk_public_user_import_summary", "/im/importMsgSummary", body, env.correlationDiagnostics, func() (userim.SummaryResult, error) {
			return client.User.IM.Message.ImportSummary(ctx, userim.ImportSummaryRequest{StartQueryTime: end - int64(time.Hour/time.Millisecond), EndQueryTime: end})
		})
	case "robot2c.auth.revoke.cleanup":
		if !env.hasUserIdentity() || env.userID == "" {
			r.CleanupStatus, r.Evidence = "not_needed_no_resource_created", evidence("sdk_public_user_auth_revoke", "missing_input")
			break
		}
		_, callErr := client.UserAuthorization.Revoke(ctx, userauthorization.RevokeRequest{User: env.userID, InstanceID: env.userInstanceID})
		if callErr != nil {
			r.Status, r.CleanupStatus, r.Evidence = "failed", "cleanup_failed_needs_owner_attention", failureEvidence("sdk_public_user_auth_revoke", callErr)
		} else {
			r.Status, r.CleanupStatus, r.Evidence = "passed", "completed", evidence("sdk_public_user_auth_revoke", "cleanup_completed")
		}
	case "im.message.group_history.list":
		if env.historyGroup <= 0 {
			r.Evidence = evidence("sdk_public_list_group_messages", "missing_input")
			break
		}
		end := now().UnixMilli()
		start := end - int64(time.Hour/time.Millisecond)
		out, callErr := client.Bot.IM.Message.ListGroupMessages(ctx, botim.ListGroupMessagesRequest{ReceiverID: env.historyGroup, StartTime: start, EndTime: end, PageSize: 20})
		if callErr != nil {
			r.Status, r.Evidence = "failed", failureEvidence("sdk_public_list_group_messages", callErr)
		} else {
			r.Status, r.Evidence = "passed", map[string]any{"method": "sdk_public_list_group_messages", "item_count": len(out.Items), "has_more": out.HasMore, "page_token_present": out.PageToken != "", "sensitive_values_redacted": true}
		}
	case "robot.detail.get":
		_, callErr := client.Bot.Robot.GetInfo(ctx)
		if callErr != nil {
			r.Status, r.Evidence = "failed", evidence("sdk_public_robot_get_info", classify(callErr))
		} else {
			r.Status, r.Evidence = "passed", evidence("sdk_public_robot_get_info", "redacted_success")
		}
	case "robot.follow_status.get":
		if env.userID == "" {
			r.Evidence = evidence("sdk_public_robot_follow_status", "missing_input")
			break
		}
		statuses, callErr := client.Bot.Robot.GetUserFollowStatus(ctx, []string{env.userID})
		if callErr != nil {
			r.Status, r.Evidence = "failed", failureEvidence("sdk_public_robot_follow_status", callErr)
		} else {
			r.Status, r.Evidence = "passed", evidence("sdk_public_robot_follow_status", "redacted_success")
			r.Evidence["status_count"] = len(statuses)
		}
		r.Evidence["request_shape"] = map[string]any{"method": "POST", "path": "/app/agent/isFollow", "userids_count": 1, "userids_source": "INFOFLOW_TEST_USER", "auth_mode": "app_access_token_bearer"}
	case "robot.group.lifecycle.disposable":
		if env.groupOwner == "" {
			r.Evidence = evidence("sdk_public_group_create_disband", "missing_input")
			break
		}
		r = runDisposableGroup(ctx, client, env, c, now, sleep)
	case "robot.group.lifecycle.full",
		"im.group.create", "im.group.info.get", "im.group.members.list", "im.group.profile.rename",
		"im.group.bulletin.update", "im.group.members.add", "im.group.member.remark.update",
		"im.group.managers.set", "im.group.auth.enable", "im.group.auth.disable",
		"im.group.menu-visibility.set", "im.group.sidebar.replace", "im.group.tab.create",
		"im.group.members.remove", "im.group.leave.secondary", "im.group.disband.cleanup":
		if env.groupOwner == "" {
			r.Evidence = evidence("sdk_public_group_lifecycle_workspace", "missing_input")
			break
		}
		if c.CaseID == "robot.group.lifecycle.full" {
			r = runFullDisposableGroup(ctx, client, env, c, now, sleep)
		} else if c.CaseID == "im.group.managers.set" && !env.sharedGroupMode {
			r = runManagerSetProbe(ctx, client, env, c, now, sleep)
		} else if c.CaseID == "im.group.leave.secondary" && !env.sharedGroupMode {
			if env.secondaryAppKey == "" || env.secondaryAppSecret == "" || env.secondaryAgentID <= 0 || env.secondaryAgentID == env.agentID {
				r.Evidence = evidence("sdk_public_im_group_leave_secondary", "missing_distinct_secondary_robot_identity")
				break
			}
			secondary, clientErr := infoflow.NewClient(infoflow.Config{AppKey: env.secondaryAppKey, AppSecret: env.secondaryAppSecret, HTTPClient: throttledHTTPClient(env.interval)})
			if clientErr != nil {
				r.Status, r.Evidence = "failed", evidence("sdk_public_im_group_leave_secondary", "secondary_client_construction_failed")
				break
			}
			r = runSecondaryLeaveProbe(ctx, client, secondary, env, c, now, sleep)
		} else {
			r = runIsolatedGroupCase(ctx, client, env, c, now, sleep)
		}
	case "robot.group.menu_visibility.disposable":
		if env.groupOwner == "" || env.agentID <= 0 {
			r.Evidence = evidence("sdk_public_group_menu_visibility", "missing_input")
			break
		}
		r = runDisposableMenuVisibility(ctx, client, env, c, now, sleep)
	case "robot.group.menu_and_user_manager.disposable":
		if env.groupOwner == "" || env.agentID <= 0 || env.safeMember == "" || env.safeMember == env.groupOwner {
			r.Evidence = evidence("sdk_public_group_menu_and_user_manager", "missing_input")
			break
		}
		r = runDisposableMenuAndUserManager(ctx, client, env, c, now, sleep)
	case "robot.group.create_disband.disposable":
		if env.groupOwner == "" {
			r.Evidence = evidence("sdk_public_group_create_disband", "missing_input")
			break
		}
		r = runDisposableCreateDisband(ctx, client, env, c, now, sleep)
	case "robot.group.create_disband.diagnostic":
		if env.groupOwner == "" || env.agentID <= 0 {
			r.Evidence = platformDiagnosticEvidence(nil)
			break
		}
		r = runCreateDisbandDiagnostic(ctx, client, env, c, now, sleep)
	case "robot.group.create.diagnostic":
		if env.groupOwner == "" || env.agentID <= 0 {
			r.Evidence = evidence("sdk_public_group_create", "missing_input")
			break
		}
		_, callErr := client.Bot.IM.Group.Create(ctx, botim.CreateGroupRequest{
			GroupName: safeMessage("diagnostic-group", now()), GroupOwner: env.groupOwner,
			MemberList: []string{env.groupOwner}, RobotList: []int64{env.agentID}, FriendlyLevel: 3, SearchAbility: 0,
		})
		if callErr != nil {
			r.Status, r.Evidence = "failed", createDiagnosticEvidence(callErr)
			break
		}
		// A successful create would require a cleanup request, which is outside
		// this owner-authorized create-only diagnostic. Do not continue.
		r.Status, r.CleanupStatus, r.Evidence = "blocked", "manual_owner_cleanup_required", evidence("sdk_public_group_create", "unexpected_success_manual_cleanup_required")
	case "robot.shortcut_commands.get":
		snapshot, callErr := client.Bot.Robot.GetShortcutCommands(ctx)
		if callErr != nil {
			r.Status, r.Evidence = "failed", evidence("sdk_public_shortcut_commands_get", classify(callErr))
		} else if commands, snapshotErr := shortcutCommandSnapshot(snapshot.RawJSON()); snapshotErr != nil {
			r.Status, r.Evidence = "failed", failureEvidence("sdk_public_shortcut_commands_get", snapshotErr)
		} else {
			r.Status, r.Evidence = "passed", shortcutSnapshotEvidence("sdk_public_shortcut_commands_get", commands, "redacted_success")
		}
	case "robot.shortcut_commands.set.noop", "robot.shortcut_commands.append.restore":
		r = runShortcutCommandsCase(ctx, client, env, c, now, sleep)
	case "robot.menu.get":
		menu, callErr := client.Bot.IM.Menu.Get(ctx)
		if callErr != nil {
			r.Status, r.CleanupStatus, r.Evidence = "failed", "not_required", failureEvidence("sdk_public_robot_menu_get", callErr)
		} else {
			r.Status, r.CleanupStatus, r.Evidence = "passed", "not_required", menuSnapshotEvidence("sdk_public_robot_menu_get", menu.Menus, "redacted_success")
		}
	case "robot.menu.update.restore":
		r = runRobotMenuUpdateRestoreCase(ctx, client, env, c, sleep)
	case "robot.callback.update.generated":
		r = runGeneratedCallbackUpdateCase(ctx, client, env, c)
	case "webhook.callback.register":
		r = runWebhookCallbackRegistrationCase(ctx, client, env, c)
	case "webhook.challenge.handle":
		r = runWebhookChallengeCase(ctx, env, c, now)
	case "webhook.encrypted_event.handle":
		r = runWebhookEncryptedEventCase(ctx, env, c, now)
	case "im.streaming_card.create.user", "im.streaming_card.update.user", "im.streaming_card.create.group", "im.streaming_card.update.group":
		if (strings.HasSuffix(c.CaseID, ".user") && env.userID == "") || (strings.HasSuffix(c.CaseID, ".group") && env.groupID <= 0) {
			r.Evidence = evidence("sdk_public_streaming_card", "missing_input")
			break
		}
		r = runStreamingCardCase(ctx, client, env, c, now, sleep)
	case "im.communication.group.shared_workflow":
		if !hasDisposableGroupInputs(env) {
			r.Evidence = evidence("sdk_public_group_communication_workflow", "missing_input")
			break
		}
		r = runSharedDisposableGroupCommunication(ctx, client, env, c, now, sleep)
	case "im.message.send.user", "im.message.user.send.text", "im.message.user.send.markdown", "im.message.user.send.image", "im.message.user.send.richtext", "im.message.user.send.news":
		r = runUserMessageCase(ctx, client, env, c, now, sleep)
	case "im.message.group.send.text", "im.message.group.send.image", "im.message.group.send.link", "im.message.group.send.markdown":
		r = runGroupMessageCase(ctx, client, env, c, now, sleep)
	case "im.message.single.get":
		r = runUserSingleGetCase(ctx, client, env, c, now, sleep)
	case "im.message.emoji.add", "im.message.emoji.delete.cleanup", "im.message.group.pin", "im.message.group.recall.cleanup":
		r = runGroupMessageOperationCase(ctx, client, env, c, now, sleep)
	case "im.message.user.revoke.cleanup":
		r = runUserMessageCase(ctx, client, env, c, now, sleep)
	case "im.message.group.interaction.send":
		r = runInteractionMessageCase(ctx, client, env, c, now, sleep)
	case "voice.asr.query_result":
		md5 := strings.TrimSpace(getenv("INFOFLOW_SMOKE_VOICE_MD5"))
		if md5 == "" {
			r.Evidence = evidence("sdk_public_transcribe_voice_message", "missing_input")
			break
		}
		out, callErr := client.Bot.IM.Message.TranscribeVoiceMessage(ctx, md5)
		if callErr != nil {
			r.Status, r.Evidence = "failed", evidence("sdk_public_transcribe_voice_message", classify(callErr))
		} else {
			r.Status, r.Evidence = "passed", map[string]any{"method": "sdk_public_transcribe_voice_message", "code": out.Code, "content_present": out.Content != ""}
		}
	case "ws.endpoint.allocate", "websocket.endpoint.allocate", "websocket.session.connect", "websocket.session.disconnect.cleanup":
		// Connecting exercises the public allocator. AutoRegister is explicitly
		// disabled so this read-style endpoint proof cannot change callback mode.
		disabled := false
		session, sessionErr := client.Bot.WebSocket.NewSession(infows.SessionOptions{AutoRegister: &disabled})
		if sessionErr == nil {
			sessionErr = session.Connect(ctx)
		}
		if sessionErr == nil {
			sleep(env.interval)
		}
		var cleanupErr error
		if session != nil {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			cleanupErr = session.Disconnect(cleanupCtx)
			cancel()
		}
		cleanupCompleted := session != nil && cleanupErr == nil
		if sessionErr != nil {
			r.Status, r.Evidence = "failed", failureEvidence("sdk_public_websocket_session", sessionErr)
		} else if cleanupErr != nil {
			r.Status, r.Evidence = "failed", failureEvidence("sdk_public_websocket_cleanup", cleanupErr)
		} else {
			r.Status, r.Evidence = "passed", evidence("sdk_public_websocket_session", "endpoint_connected_and_disconnected")
		}
		if cleanupCompleted {
			r.CleanupStatus = "completed"
			r.Evidence["cleanup_method"] = "session_disconnect"
			r.Evidence["cleanup_proof"] = "disconnect_completed"
			r.Evidence["cleanup_resource_details_persisted"] = false
		} else if session != nil {
			r.CleanupStatus = "cleanup_failed_needs_owner_attention"
			r.Evidence["cleanup_method"] = "session_disconnect"
			r.Evidence["cleanup_proof"] = "disconnect_failed"
		} else {
			r.CleanupStatus = "not_required"
			r.Evidence["cleanup_proof"] = "session_not_created"
		}
	case "websocket.session.reconnect":
		r = runWebSocketReconnectCase(ctx, client, env, c, sleep)
	case "websocket.event.receive-and-ack":
		r = runWebSocketEventReceiveCase(ctx, client, env, c)
	case "user.ugate.calendar-meeting.v1", "user.ugate_calendar_meeting.v1",
		"user.calendar.create_event", "user.calendar.get_event", "user.calendar.update_event", "user.calendar.delete_event", "user.calendar.free_busy", "user.calendar.query_schedule", "user.calendar.query_my_meeting_detail", "user.meeting.list", "user.meeting.fetch_asr", "user.meeting.fetch_aigc", "user.meeting.fetch_link", "user.meeting.call",
		"personal.calendar.event.create", "personal.calendar.event.get", "personal.calendar.event.update", "personal.calendar.free-busy", "personal.calendar.schedule.list", "personal.calendar.meeting-detail.get", "personal.calendar.event.delete.cleanup",
		"personal.meeting.list", "personal.meeting.call", "personal.meeting.fetch-link", "personal.meeting.fetch-asr", "personal.meeting.fetch-aigc":
		r = runUserUGateCalendarMeeting(ctx, client, env, c, now)
	case "legacy.calendar.bot.readonly", "legacy.calendar.bot.mutation":
		r = runBotCalendar(ctx, client, env, c, now, sleep)
	case "legacy.meeting.bot.readonly", "legacy.meeting.bot.mutation":
		r = runBotMeeting(ctx, client, env, c, now, sleep)
	default:
		// This is an implemented public surface but needs restore-safe callback
		// inputs or a dedicated endpoint allocator facade not currently exposed.
		r.Evidence = evidence("sdk_public_method_requires_case_inputs", "missing_input")
	}

	// Single-route cases perform one public SDK action; the user UGate
	// suite is the deliberate multi-route exception and throttles every actual
	// request through its serial transport. Preserve the suite's default pacing
	// for callers that execute cases sequentially in-process.
	if r.Status == "passed" {
		sleep(env.interval)
	}
	if operation := messageCaseOperation(c.CaseID); operation != "" {
		r.Evidence["mapped_case_operation"] = operation
	}
	if c.ObservationPolicy != "" {
		r.Evidence["observation_policy"] = c.ObservationPolicy
	}
	r.Evidence["request_interval_seconds"] = env.interval.Seconds()
	r.Evidence["request_interval_enforced"] = true
	return write(output, r)
}

func canonicalCaseID(caseID string) string {
	switch caseID {
	case "im.message.user.send.text":
		return "im.message.send.user"
	case "webhook.register_callback":
		return "webhook.callback.register"
	case "webhook.receiver.handle_challenge":
		return "webhook.challenge.handle"
	case "webhook.receiver.handle_encrypted_event":
		return "webhook.encrypted_event.handle"
	case "robot.callback.update.restore":
		return "robot.callback.update.generated"
	default:
		return caseID
	}
}

func runUserMessageCase(ctx context.Context, client *infoflow.Client, env environment, c smokeCase, now func() time.Time, sleep func(time.Duration)) result {
	r := baseResult(c, env.runID, "blocked", "not_required", "missing_input")
	if env.userID == "" || env.agentID <= 0 {
		r.Evidence = evidence("sdk_public_user_message", "missing_input")
		return r
	}
	var messageKey int64
	var callErr error
	switch canonicalCaseID(c.CaseID) {
	case "im.message.send.user", "im.message.user.revoke.cleanup":
		var sent botim.SendToUserResult
		sent, callErr = client.Bot.IM.Message.SendToUser(ctx, env.userID, safeMessage("user", now()))
		messageKey = sent.MessageKey
	case "im.message.user.send.markdown", "im.message.user.send.image", "im.message.user.send.richtext", "im.message.user.send.news":
		request := botim.SendUserMessageRequest{ToUser: env.userID, Type: userMessageType(c.CaseID)}
		switch request.Type {
		case "md":
			request.Text = safeMessage("markdown", now())
		case "image":
			request.Image = env.imageID
			if request.Image == "" {
				r.Evidence = evidence("sdk_public_user_message_image", "missing_approved_image_fixture")
				return r
			}
		case "richtext":
			request.RichText = []botim.RichTextNode{{Type: "text", Text: safeMessage("richtext", now())}}
		case "news":
			request.Articles = []botim.NewsArticle{{Title: "InfoFlow smoke", URL: "https://example.com/"}}
		}
		var sent botim.SendToUserResult
		sent, callErr = client.Bot.IM.Message.SendUserMessage(ctx, request)
		messageKey = sent.MessageKey
	}
	if callErr != nil {
		r.Status, r.Evidence = "failed", failureEvidence("sdk_public_user_message", callErr)
		return r
	}
	sleep(env.interval)
	if !shouldCleanupMessageCase(c) {
		r.Status, r.CleanupStatus, r.Evidence = "passed", "observation_retained", evidence("sdk_public_user_message", "created_and_retained_for_observation")
		r.Evidence["message_key_derived_in_memory"] = true
		return r
	}
	cleanupErr := client.Bot.IM.Message.RevokeUserMessage(ctx, botim.RevokeUserMessageRequest{MessageKey: strconv.FormatInt(messageKey, 10), AgentID: env.agentID})
	if cleanupErr != nil {
		r.Status, r.CleanupStatus, r.Evidence = "failed", "cleanup_failed_needs_owner_attention", failureEvidence("sdk_public_revoke_user_message", cleanupErr)
		return r
	}
	r.Status, r.CleanupStatus, r.Evidence = "passed", "completed", evidence("sdk_public_user_message_revoke", "created_operated_and_cleaned")
	r.Evidence["message_key_derived_in_memory"] = true
	return r
}

func userMessageType(caseID string) string {
	switch caseID {
	case "im.message.user.send.markdown":
		return "md"
	case "im.message.user.send.image":
		return "image"
	case "im.message.user.send.richtext":
		return "richtext"
	case "im.message.user.send.news":
		return "news"
	default:
		return "text"
	}
}

func runUserSingleGetCase(ctx context.Context, client *infoflow.Client, env environment, c smokeCase, now func() time.Time, sleep func(time.Duration)) result {
	r := baseResult(c, env.runID, "blocked", "not_required", "missing_input")
	if env.userID == "" || env.agentID <= 0 {
		r.Evidence = evidence("sdk_public_single_message_get", "missing_user_or_agent_id")
		return r
	}
	sent, sendErr := client.Bot.IM.Message.SendToUser(ctx, env.userID, safeMessage("single-get", now()))
	if sendErr != nil {
		r.Status, r.Evidence = "failed", failureEvidence("sdk_public_send_to_user", sendErr)
		return r
	}
	sleep(env.interval)
	_, getErr := client.Bot.IM.Message.GetMessage(ctx, singleGetRequest(env, sent.MessageKey))
	if getErr != nil {
		r.Status, r.Evidence = "failed", failureEvidence("sdk_public_get_single_message", getErr)
	}
	sleep(env.interval)
	if !shouldCleanupMessageCase(c) {
		if getErr == nil {
			r.Status, r.CleanupStatus, r.Evidence = "passed", "observation_retained", evidence("sdk_public_single_message_get", "created_read_and_retained_for_observation")
			r.Evidence["message_id_derived_in_memory"] = true
		}
		return r
	}
	cleanupErr := client.Bot.IM.Message.RevokeUserMessage(ctx, botim.RevokeUserMessageRequest{MessageKey: strconv.FormatInt(sent.MessageKey, 10), AgentID: env.agentID})
	if cleanupErr != nil {
		r.Status, r.CleanupStatus, r.Evidence = "failed", "cleanup_failed_needs_owner_attention", failureEvidence("sdk_public_revoke_user_message", cleanupErr)
	} else if getErr == nil {
		r.Status, r.CleanupStatus, r.Evidence = "passed", "completed", evidence("sdk_public_single_message_get", "created_read_and_cleaned")
		r.Evidence["message_id_derived_in_memory"] = true
	}
	return r
}

func singleGetRequest(env environment, messageKey int64) botim.GetMessageRequest {
	return botim.GetMessageRequest{
		FromID:       env.userID,
		ReceiverID:   env.agentID,
		ReceiverType: 7,
		MessageID:    messageKey,
	}
}

func runGroupMessageCase(ctx context.Context, client *infoflow.Client, env environment, c smokeCase, now func() time.Time, sleep func(time.Duration)) (r result) {
	r = baseResult(c, env.runID, "blocked", "not_required", "missing_input")
	if env.groupID <= 0 {
		r.Evidence = evidence("sdk_public_group_message", "missing_approved_shared_group_id")
		return r
	}
	request, typeName, requestErr := groupMessageRequest(c, env, now())
	if requestErr != nil {
		r.Evidence = evidence("sdk_public_group_message", requestErr.Error())
		return r
	}
	states := map[string]string{"shared_group": "approved_shared_group", "send": "not_attempted", "recall": "not_attempted"}
	diagnostics := map[string]map[string]any{}

	var sent botim.SendToGroupResult
	messageCreated := false
	defer func() {
		if messageCreated && shouldCleanupMessageCase(c) {
			if err := client.Bot.IM.Message.RevokeGroupMessage(context.Background(), botim.RevokeGroupMessageRequest{GroupID: env.groupID, MessageID: sent.MessageID, MessageSequenceID: sent.MessageSequenceID}); err != nil {
				states["recall"] = "failed"
				diagnostics["recall"] = platformDiagnosticEvidence(err)
			} else {
				states["recall"] = "passed"
			}
		}
		if states["recall"] == "passed" || !messageCreated {
			r.CleanupStatus = "completed"
		} else if messageCreated && !shouldCleanupMessageCase(c) {
			r.CleanupStatus = "observation_retained"
		}
		r.Evidence = groupMessageEvidence(states, diagnostics)
		writeGroupMessageDiagnostic(c, env, typeName, states, diagnostics)
	}()

	var sendErr error
	sent, sendErr = client.Bot.IM.Message.SendGroupMessage(ctx, request)
	if sendErr != nil {
		states["send"] = "failed"
		diagnostics["send"] = platformDiagnosticEvidence(sendErr)
		r.Status, r.Evidence = "failed", groupMessageEvidence(states, diagnostics)
		return r
	}
	messageCreated = true
	states["send"] = "passed"
	if !shouldCleanupMessageCase(c) {
		states["recall"] = "retained_for_observation"
	}
	r.Status, r.CleanupStatus = "passed", "pending"
	r.Evidence = groupMessageEvidence(states, diagnostics)
	return r
}

func groupMessageRequest(c smokeCase, env environment, now time.Time) (botim.SendGroupMessageRequest, string, error) {
	typeName := strings.TrimPrefix(c.CaseID, "im.message.group.send.")
	typeName = map[string]string{"text": "TEXT", "image": "IMAGE", "link": "LINK", "markdown": "MD"}[typeName]
	if typeName == "" {
		return botim.SendGroupMessageRequest{}, "", errors.New("unsupported_group_message_variant")
	}
	headerType := typeName
	if typeName == "LINK" {
		headerType = "TEXT"
	}
	request := botim.SendGroupMessageRequest{GroupID: env.groupID, Type: headerType}
	switch typeName {
	case "LINK":
		// LINK uses the documented GroupBody href/label fields. The fixture is
		// safe to retain under the message suite's selective-retention policy.
		request.Body = []botim.GroupBody{{Type: "LINK", Href: "https://example.com/infoflow-sdk-smoke", Label: "InfoFlow SDK smoke link"}}
	default:
		request.Body = []botim.GroupBody{{Type: typeName, Content: safeMessage("group-"+strings.ToLower(typeName), now)}}
	}
	return request, typeName, nil
}

func groupMessageEvidence(states map[string]string, diagnostics map[string]map[string]any) map[string]any {
	routes := map[string]any{}
	for route, status := range states {
		entry := map[string]any{"status": status}
		if diagnostic, ok := diagnostics[route]; ok {
			entry["diagnostics"] = diagnostic
		}
		routes[route] = entry
	}
	return map[string]any{
		"method":                                "sdk_public_group_message_shared_workflow",
		"route_matrix":                          routes,
		"message_identifiers_derived_in_memory": true,
		"shared_group_used":                     true,
		"sensitive_values_redacted":             true,
	}
}

func writeGroupMessageDiagnostic(c smokeCase, env environment, messageType string, states map[string]string, diagnostics map[string]map[string]any) {
	if env.diagnosticDir == "" {
		return
	}
	routes := map[string]any{}
	for route, status := range states {
		entry := map[string]any{"status": status}
		if diagnostic, ok := diagnostics[route]; ok {
			entry["response_meta"] = diagnostic
		}
		routes[route] = entry
	}
	diagnostic := map[string]any{
		"schema_version": 1, "run_id": env.runID, "language": "go",
		"case_id": c.CaseID, "route_id": c.RouteID,
		"request": map[string]any{
			"message_type":                          messageType,
			"approved_shared_group_used":            true,
			"message_created_in_case":               true,
			"message_identifiers_derived_in_memory": true,
		},
		"response":                  map[string]any{"route_matrix": routes},
		"sensitive_values_redacted": true,
	}
	if err := os.MkdirAll(env.diagnosticDir, 0o700); err != nil {
		return
	}
	data, err := json.MarshalIndent(diagnostic, "", "  ")
	if err != nil {
		return
	}
	name := strings.NewReplacer(".", "_", "/", "_").Replace(c.CaseID) + ".group-message.json"
	_ = os.WriteFile(filepath.Join(env.diagnosticDir, name), append(data, '\n'), 0o600)
}

func runGroupMessageOperationCase(ctx context.Context, client *infoflow.Client, env environment, c smokeCase, now func() time.Time, sleep func(time.Duration)) (r result) {
	r = baseResult(c, env.runID, "blocked", "not_required", "missing_input")
	if env.groupID <= 0 || (strings.HasPrefix(c.CaseID, "im.message.emoji.") && env.userID == "") {
		r.Evidence = evidence("sdk_public_message_operation", "missing_approved_shared_group_or_user_id")
		return r
	}
	diagnostics := map[string]map[string]any{}
	states := map[string]string{"shared_group": "approved_shared_group", "send": "not_attempted", "operation": "not_attempted", "delete_emoji": "not_applicable", "unpin": "not_applicable", "recall": "not_attempted"}

	cleanupCtx := context.Background()
	var message botim.SendToGroupResult
	messageCreated := false
	emojiAdded := false
	defer func() {
		if messageCreated && shouldCleanupMessageCase(c) {
			if err := client.Bot.IM.Message.RevokeGroupMessage(cleanupCtx, botim.RevokeGroupMessageRequest{GroupID: env.groupID, MessageID: message.MessageID, MessageSequenceID: message.MessageSequenceID}); err != nil {
				states["recall"] = "failed"
				diagnostics["recall"] = platformDiagnosticEvidence(err)
			} else {
				states["recall"] = "passed"
			}
		}
		if states["recall"] == "passed" || !messageCreated {
			r.CleanupStatus = "completed"
		} else if messageCreated && !shouldCleanupMessageCase(c) {
			r.CleanupStatus = "observation_retained"
		}
		if emojiAdded && shouldCleanupMessageCase(c) && states["delete_emoji"] != "passed" {
			r.CleanupStatus = "cleanup_failed_needs_owner_attention"
		}
		r.Evidence = messageOperationEvidence(states, diagnostics)
		writeMessageOperationDiagnostic(c, env, states, diagnostics)
	}()

	var sendErr error
	message, sendErr = client.Bot.IM.Message.SendToGroup(ctx, env.groupID, safeMessage("operation", now()))
	if sendErr != nil {
		states["send"] = "failed"
		diagnostics["send"] = platformDiagnosticEvidence(sendErr)
		r.Status = "failed"
		return r
	}
	messageCreated = true
	states["send"] = "passed"
	sleep(env.interval)

	var operationErr error
	switch c.CaseID {
	case "im.message.emoji.add", "im.message.emoji.delete.cleanup":
		emoji := emojiRequestForGroupMessage(env, env.groupID, message.MessageID, message.MessageSequenceID)
		states["operation"] = "add_attempted"
		operationErr = client.Bot.IM.Message.AddEmoji(ctx, emoji)
		if operationErr == nil {
			emojiAdded = true
			states["operation"] = "add_passed"
			if shouldCleanupMessageCase(c) {
				sleep(env.interval)
				operationErr = client.Bot.IM.Message.DeleteEmoji(ctx, emoji)
				if operationErr == nil {
					states["delete_emoji"] = "passed"
				} else {
					states["delete_emoji"] = "failed"
					diagnostics["delete_emoji"] = platformDiagnosticEvidence(operationErr)
				}
			} else {
				states["delete_emoji"] = "retained_for_observation"
			}
		} else {
			states["operation"] = "add_failed"
			diagnostics["operation"] = platformDiagnosticEvidence(operationErr)
		}
	case "im.message.group.pin":
		states["operation"] = "pin_attempted"
		operationErr = client.Bot.IM.Message.SetGroupMessagePin(ctx, botim.PinGroupMessageRequest{GroupID: env.groupID, MessageID: message.MessageID, Operation: 1})
		if operationErr == nil {
			states["operation"] = "pin_passed"
			if shouldCleanupMessageCase(c) {
				sleep(env.interval)
				operationErr = client.Bot.IM.Message.SetGroupMessagePin(ctx, botim.PinGroupMessageRequest{GroupID: env.groupID, MessageID: message.MessageID, Operation: 2})
				if operationErr == nil {
					states["unpin"] = "passed"
				} else {
					states["unpin"] = "failed"
					diagnostics["unpin"] = platformDiagnosticEvidence(operationErr)
				}
			} else {
				states["unpin"] = "retained_for_observation"
			}
		} else {
			diagnostics["operation"] = platformDiagnosticEvidence(operationErr)
		}
	case "im.message.group.recall.cleanup":
		states["operation"] = "message_created_for_recall"
	default:
		states["operation"] = "not_implemented_in_disposable_operation_helper"
	}
	if operationErr != nil {
		r.Status = "failed"
	} else {
		r.Status = "passed"
		r.CleanupStatus = "pending"
	}
	if !shouldCleanupMessageCase(c) {
		states["recall"] = "retained_for_observation"
	}
	r.Evidence = messageOperationEvidence(states, diagnostics)
	return r
}

func emojiRequestForGroupMessage(env environment, groupID, messageID, messageSequenceID int64) botim.EmojiRequest {
	return botim.EmojiRequest{
		FromUID: env.userID, ChatType: 2, ChatID: groupID,
		BaseMessageID: strconv.FormatInt(messageID, 10),
		MessageID2:    strconv.FormatInt(messageSequenceID, 10),
		ReplyContent:  "d101", ReplyDescription: "smoke",
	}
}

func messageOperationEvidence(states map[string]string, diagnostics map[string]map[string]any) map[string]any {
	evidence := map[string]any{"method": "sdk_public_message_operation", "route_matrix": map[string]any{}, "message_identifiers_derived_in_memory": true, "shared_group_used": true, "sensitive_values_redacted": true}
	routes := evidence["route_matrix"].(map[string]any)
	for route, status := range states {
		entry := map[string]any{"status": status}
		if diagnostic, ok := diagnostics[route]; ok {
			entry["diagnostics"] = diagnostic
		}
		routes[route] = entry
	}
	return evidence
}

func writeMessageOperationDiagnostic(c smokeCase, env environment, states map[string]string, diagnostics map[string]map[string]any) {
	if env.diagnosticDir == "" {
		return
	}
	responseRoutes := map[string]any{}
	for route, status := range states {
		entry := map[string]any{"status": status}
		if diagnostic, ok := diagnostics[route]; ok {
			entry["response_meta"] = diagnostic
		}
		responseRoutes[route] = entry
	}
	diagnostic := map[string]any{
		"schema_version": 1, "run_id": env.runID, "language": "go",
		"case_id": c.CaseID, "route_id": c.RouteID,
		"request": map[string]any{
			"approved_shared_group_used":                true,
			"message_created_in_case":                   true,
			"message_identifiers_derived_in_memory":     true,
			"emoji_chat_type":                           2,
			"emoji_message_sequence_id_used_for_msgId2": true,
		},
		"response":                  map[string]any{"route_matrix": responseRoutes},
		"sensitive_values_redacted": true,
	}
	if err := os.MkdirAll(env.diagnosticDir, 0o700); err != nil {
		return
	}
	data, err := json.MarshalIndent(diagnostic, "", "  ")
	if err != nil {
		return
	}
	name := strings.NewReplacer(".", "_", "/", "_").Replace(c.CaseID) + ".message-operation.json"
	_ = os.WriteFile(filepath.Join(env.diagnosticDir, name), append(data, '\n'), 0o600)
}

func runInteractionMessageCase(ctx context.Context, client *infoflow.Client, env environment, c smokeCase, now func() time.Time, sleep func(time.Duration)) result {
	r := baseResult(c, env.runID, "blocked", "not_required", "missing_input")
	if env.groupID <= 0 {
		r.Evidence = evidence("sdk_public_send_interaction_message", "missing_group_id")
		return r
	}
	err := client.Bot.IM.Message.SendInteractionMessage(ctx, botim.InteractionMessageRequest{Header: botim.InteractionHeader{ToType: "group", ToID: env.groupID}, Body: []botim.InteractionBody{{Type: "TEXT", Content: safeMessage("interaction", now())}}})
	if err != nil {
		r.Status, r.Evidence = "failed", failureEvidence("sdk_public_send_interaction_message", err)
		return r
	}
	sleep(env.interval)
	// The public interaction API returns no message identifiers, so a message
	// recall cannot be issued without guessing a wire value.
	r.Status, r.CleanupStatus, r.Evidence = "passed", "observation_retained", evidence("sdk_public_send_interaction_message", "created_and_retained_for_observation")
	return r
}

func shouldCleanupMessageCase(c smokeCase) bool {
	if c.ObservationPolicy != "selective_retention" {
		return true
	}
	switch c.CaseID {
	case "im.message.user.send.text", "im.message.user.revoke.cleanup",
		"im.message.group.send.text", "im.message.group.recall.cleanup":
		return true
	default:
		return false
	}
}

// messageCaseOperation is the explicit adapter contract for the v1 message
// manifest. Several variants intentionally share the text facade because the
// Go public SDK currently exposes text send plus management primitives only.
func messageCaseOperation(caseID string) string {
	switch caseID {
	case "im.message.user.send.text", "im.message.user.send.markdown", "im.message.user.send.image", "im.message.user.send.richtext", "im.message.user.send.news":
		return "Bot.IM.Message.SendToUser"
	case "im.message.single.get":
		return "Bot.IM.Message.GetMessage"
	case "im.message.emoji.add":
		return "Bot.IM.Message.AddEmoji"
	case "im.message.emoji.delete.cleanup":
		return "Bot.IM.Message.DeleteEmoji"
	case "im.message.user.revoke.cleanup":
		return "Bot.IM.Message.RevokeUserMessage"
	case "im.message.group.send.text", "im.message.group.send.image", "im.message.group.send.link", "im.message.group.send.markdown":
		return "Bot.IM.Message.SendToGroup"
	case "im.message.group.pin":
		return "Bot.IM.Message.SetGroupMessagePin"
	case "im.message.group.interaction.send":
		return "Bot.IM.Message.SendInteractionMessage"
	case "im.message.group.recall.cleanup":
		return "Bot.IM.Message.RevokeGroupMessage"
	default:
		return ""
	}
}

// surfaceTerminalResult closes cases whose route is absent from the final Go
// SDK or whose live execution would violate the automatic-cleanup contract.
// Product facts are resolved before credential discovery.
func surfaceTerminalResult(c smokeCase, runID string) (result, bool) {
	classification := ""
	status := "not_applicable"
	switch c.CaseID {
	case "file.transfer.upload-and-url", "file.transfer.get-url",
		"file.download.private.get-url", "file.download.private.bytes", "file.download.group.get-url", "file.download.group.bytes",
		"im.bubble-workflow-card.render.group", "im.bubble-workflow-card.revoke-group.cleanup", "im.bubble-workflow-card.render.user", "im.bubble-workflow-card.revoke-user.cleanup",
		"message.single.file.send", "robot.menu.get", "robot.menu.update.restore":
		classification = "product_unsupported_surface_absent"
	default:
		return result{}, false
	}
	r := baseResult(c, runID, status, "not_required", classification)
	r.Evidence["surface_checked"] = true
	r.Evidence["credentials_inspected"] = false
	return r, true
}

func runUgateDirectUserWorkflow(ctx context.Context, env environment, now func() time.Time, sleep func(time.Duration)) (string, string, map[string]any) {
	client, err := infoflow.NewClient(infoflow.Config{AppKey: env.appKey, AppSecret: env.appSecret, HTTPClient: throttledHTTPClient(env.interval), User: user.Config{UGateToken: env.ugateToken}})
	if err != nil {
		return "blocked", "not_required", ugateDirectEvidence("client_construction_failed")
	}
	listResult, err := client.UserAuthorization.List(ctx, userauthorization.ListRequest{})
	if err != nil {
		return "blocked", "not_required", ugateDirectEvidence("auth_list_failed")
	}
	listEvidence := userEnvelopeEvidence(listResult)
	sleep(env.interval)
	latestResult, err := client.User.IM.Message.GetLatestContacts(ctx, userim.LatestContactsRequest{Limit: 20, MaxPages: 5, IncludeRaw: true})
	if err != nil {
		return "blocked", "not_required", ugateDirectEvidence("latest_contacts_failed")
	}
	latestEvidence := map[string]any{"contact_count": len(latestResult.Contacts), "text_present": latestResult.Text != "", "raw_page_count": len(latestResult.RawPages), "page_envelopes": rawPageEnvelopeEvidence(latestResult.RawPages), "sensitive_values_redacted": true}
	sleep(env.interval)
	if env.groupID <= 0 {
		return "blocked", "not_required", ugateDirectEvidence("missing_summary_chat")
	}
	end := now().UnixMilli()
	body := map[string]any{"chatId": strconv.FormatInt(env.groupID, 10), "chatType": 2, "startTime": end - 3600000, "endTime": end}
	status, createEvidence := runSummaryWithWebSocket(ctx, client, env.summaryTimeout, "event.message_summary_result", "ugate_direct_create_summary", "/im/robot/summary", body, env.correlationDiagnostics, func() (userim.SummaryResult, error) {
		return client.User.IM.Message.CreateSummary(ctx, userim.CreateSummaryRequest{ChatID: strconv.FormatInt(env.groupID, 10), ChatType: "2", StartTime: end - 3600000, EndTime: end})
	})
	if status != "passed" {
		e := ugateDirectEvidence("create_summary_failed")
		e["steps"] = map[string]any{"auth_list": listEvidence, "latest_contacts": latestEvidence, "create_summary": createEvidence}
		return "blocked", "not_required", e
	}
	sleep(env.interval)
	importBody := map[string]any{"startQueryTime": strconv.FormatInt(end-3600000, 10), "endQueryTime": strconv.FormatInt(end, 10)}
	status, importEvidence := runSummaryWithWebSocket(ctx, client, env.summaryTimeout, "event.important_msg_summary_result", "ugate_direct_import_summary", "/im/importMsgSummary", importBody, env.correlationDiagnostics, func() (userim.SummaryResult, error) {
		return client.User.IM.Message.ImportSummary(ctx, userim.ImportSummaryRequest{StartQueryTime: end - 3600000, EndQueryTime: end})
	})
	if status != "passed" {
		e := ugateDirectEvidence("import_summary_failed")
		e["steps"] = map[string]any{"auth_list": listEvidence, "latest_contacts": latestEvidence, "create_summary": createEvidence, "import_summary": importEvidence}
		return "blocked", "not_required", e
	}
	e := ugateDirectEvidence("completed")
	e["steps"] = map[string]any{"auth_list": listEvidence, "latest_contacts": latestEvidence, "create_summary": createEvidence, "import_summary": importEvidence}
	return "passed", "not_required", e
}

type rawResult interface {
	RawJSON() json.RawMessage
}

func userEnvelopeEvidence(result rawResult) map[string]any {
	var root map[string]json.RawMessage
	_ = json.Unmarshal(result.RawJSON(), &root)
	e := map[string]any{"response_keys": []string{}, "data_keys": []string{}, "request_id": "absent", "task_id": "absent", "estimated_time": "absent", "sensitive_values_redacted": true}
	for k := range root {
		e["response_keys"] = append(e["response_keys"].([]string), k)
	}
	var data map[string]json.RawMessage
	_ = json.Unmarshal(root["data"], &data)
	for k := range data {
		e["data_keys"] = append(e["data_keys"].([]string), k)
	}
	e["nested_data_keys"] = nestedDataKeys(root)
	e["markers"] = envelopeMarkers(root)
	for _, k := range []string{"requestId", "request_id"} {
		if _, ok := root[k]; ok {
			e["request_id"] = "redacted_present"
		}
	}
	for _, k := range []string{"taskId", "task_id"} {
		if _, ok := root[k]; ok {
			e["task_id"] = "redacted_present"
		}
	}
	for _, k := range []string{"estimatedTime", "estimated_time"} {
		if _, ok := root[k]; ok {
			e["estimated_time"] = "redacted_present"
		}
	}
	return e
}

func latestContactsEvidence(result userim.LatestContactsResult, includeRaw bool) map[string]any {
	e := map[string]any{"method": "sdk_public_user_latest_contacts", "contact_count": len(result.Contacts), "text_present": result.Text != ""}
	if includeRaw {
		e["latest_contacts_raw_response"] = latestContactsRawResponse(result.RawPages)
	}
	return e
}

func authListPrecheckEvidence(result rawResult) map[string]any {
	var root any
	var rawEnvelope map[string]json.RawMessage
	_ = json.Unmarshal(result.RawJSON(), &rawEnvelope)
	data := rawEnvelope["data"]
	if len(data) == 0 {
		data = result.RawJSON()
	}
	_ = json.Unmarshal(data, &root)
	count, active, permission := 0, false, false
	var walk func(any)
	walk = func(value any) {
		switch node := value.(type) {
		case map[string]any:
			instancePresent := false
			for key, child := range node {
				if strings.EqualFold(key, "instanceId") || strings.EqualFold(key, "instance_id") {
					instancePresent = strings.TrimSpace(fmt.Sprint(child)) != ""
				}
				if strings.EqualFold(key, "status") && strings.EqualFold(strings.TrimSpace(fmt.Sprint(child)), "active") {
					active = true
				}
				if strings.EqualFold(key, "permissions") && child != nil {
					permission = true
				}
				walk(child)
			}
			if instancePresent {
				count++
			}
		case []any:
			for _, child := range node {
				walk(child)
			}
		}
	}
	walk(root)
	evidence := map[string]any{
		"method":                     "sdk_public_user_auth_list",
		"classification":             "redacted_list_or_empty",
		"authorization_record_count": count,
		"active_record_present":      active,
		"permissions_field_present":  permission,
		"http_status":                "2xx_success_not_exposed_by_public_result",
		"sensitive_values_redacted":  true,
	}
	envelope := userEnvelopeEvidence(result)
	evidence["response_envelope"] = envelope
	evidence["request_id_present"] = envelope["request_id"] == "redacted_present"
	return evidence
}

func authListRequestShape(env environment) map[string]any {
	identity := "Ugate-Token"
	if strings.TrimSpace(env.robot2cToken) != "" {
		identity = "Robot2c-Token"
	}
	return map[string]any{
		"method":       "GET",
		"path":         "/robot2c/auth/list",
		"query_fields": []string{"instanceId"},
		"header_names": map[string]any{
			"Content-Type":  false,
			"Authorization": true,
			"Robot2c-Token": identity == "Robot2c-Token",
			"Ugate-Token":   identity == "Ugate-Token",
		},
		"identity_header":           identity,
		"query_values_redacted":     true,
		"sensitive_values_redacted": true,
	}
}

func latestContactsRawResponse(pages []json.RawMessage) string {
	if len(pages) == 0 {
		return ""
	}
	return string(pages[0])
}

func ugateDirectEvidence(classification string) map[string]any {
	return map[string]any{"method": "ugate_direct_workflow", "classification": classification, "identity_mode": "ugate_token_only", "identity_header": "Ugate-Token", "robot2c_header_present": false, "ugate_header_present": true, "credential_origin": "local_cache.token_or_explicit", "sensitive_values_redacted": true}
}

func runUserMessageWorkflow(ctx context.Context, client *infoflow.Client, env environment, now func() time.Time) (string, string, map[string]any) {
	workflow := map[string]any{"method": "sdk_public_user_message_workflow", "sensitive_values_redacted": true}
	trace := newWorkflowTrace(now())
	if existingAuthPrecleanupAllowed(env) {
		trace.mark("existing_auth_precleanup.request", time.Now())
		oldClient, clientErr := infoflow.NewClient(infoflow.Config{AppKey: env.appKey, AppSecret: env.appSecret, HTTPClient: capturedWorkflowHTTPClient(env.interval, trace), User: user.Config{Robot2CToken: env.existingRobot2CToken}})
		if clientErr != nil {
			workflow["classification"] = "existing_auth_precleanup_client_failed"
			workflow["workflow_trace"] = trace.snapshot()
			return "blocked", "not_needed_no_resource_created", workflow
		}
		if _, clientErr = oldClient.UserAuthorization.Revoke(ctx, userauthorization.RevokeRequest{User: env.userID, InstanceID: env.userInstanceID}); clientErr != nil {
			workflow["classification"] = "existing_auth_precleanup_failed"
			workflow["workflow_trace"] = trace.snapshot()
			return "blocked", "cleanup_failed_needs_owner_attention", workflow
		}
		// Give revocation at least the configured 500ms serial interval to
		// propagate, then make one read-only request with the old token. A
		// rejection is the only accepted proof that the old authorization is no
		// longer usable; a successful read blocks the new grant and is never
		// retried.
		time.Sleep(env.interval)
		trace.mark("existing_auth_precleanup.verify.request", time.Now())
		_, verifyErr := oldClient.User.IM.Message.GetLatestContacts(ctx, userim.LatestContactsRequest{Limit: 1, MaxPages: 1, IncludeRaw: false})
		trace.mark("existing_auth_precleanup.verify.response", time.Now())
		if verifyErr == nil {
			workflow["classification"] = "existing_auth_precleanup_verification_failed"
			workflow["old_token_still_usable"] = true
			workflow["workflow_trace"] = trace.snapshot()
			return "blocked", "cleanup_failed_needs_owner_attention", workflow
		}
		workflow["old_token_still_usable"] = false
		trace.mark("existing_auth_precleanup.response", time.Now())
	}
	newClient, grantSession, grantDispatcher, err := grantAuthSuccessClientWithTrace(ctx, client, env, trace)
	if err != nil {
		classification, cleanup := grantWorkflowFailure(err)
		workflow["classification"] = classification
		workflow["acknowledgement_accepted"] = classification != "platform_resource_or_permission"
		workflow["wait_entered"] = classification == "auth_success_not_observed"
		workflow["diagnostics"] = platformDiagnosticEvidence(err)
		workflow["workflow_trace"] = trace.snapshot()
		return "blocked", cleanup, workflow
	}
	defer func() { _ = grantSession.Disconnect(context.Background()) }()
	latest, err := newClient.User.IM.Message.GetLatestContacts(ctx, userim.LatestContactsRequest{Limit: 20, MaxPages: 5, IncludeRaw: false})
	if err != nil {
		workflow["classification"] = "latest_contacts_failed"
		workflow["workflow_trace"] = trace.snapshot()
		return "blocked", revokeWorkflowToken(newClient, env, workflow), workflow
	}
	workflow["latest_contact_count"] = len(latest.Contacts)
	end := now().UnixMilli()
	body := map[string]any{"chatId": strconv.FormatInt(env.groupID, 10), "chatType": 2, "startTime": end - int64(time.Hour/time.Millisecond), "endTime": end}
	status, evidence := runSummaryOnExistingSession(ctx, grantSession, grantDispatcher, trace, env.summaryTimeout, "event.message_summary_result", "sdk_public_user_create_summary", "/im/robot/summary", body, env.correlationDiagnostics, func() (userim.SummaryResult, error) {
		return newClient.User.IM.Message.CreateSummary(ctx, userim.CreateSummaryRequest{ChatID: strconv.FormatInt(env.groupID, 10), ChatType: "2", StartTime: end - int64(time.Hour/time.Millisecond), EndTime: end})
	})
	if status != "passed" {
		workflow["classification"] = evidence["classification"]
		workflow["workflow_trace"] = trace.snapshot()
		return "blocked", revokeWorkflowToken(newClient, env, workflow), workflow
	}
	importBody := map[string]any{"startQueryTime": strconv.FormatInt(end-int64(time.Hour/time.Millisecond), 10), "endQueryTime": strconv.FormatInt(end, 10)}
	status, evidence = runSummaryOnExistingSession(ctx, grantSession, grantDispatcher, trace, env.summaryTimeout, "event.important_msg_summary_result", "sdk_public_user_import_summary", "/im/importMsgSummary", importBody, env.correlationDiagnostics, func() (userim.SummaryResult, error) {
		return newClient.User.IM.Message.ImportSummary(ctx, userim.ImportSummaryRequest{StartQueryTime: end - int64(time.Hour/time.Millisecond), EndQueryTime: end})
	})
	if status != "passed" {
		workflow["classification"] = evidence["classification"]
		workflow["workflow_trace"] = trace.snapshot()
		return "blocked", revokeWorkflowToken(newClient, env, workflow), workflow
	}
	if cleanup := revokeWorkflowToken(newClient, env, workflow); cleanup != "completed" {
		workflow["classification"] = "revoke_failed"
		workflow["workflow_trace"] = trace.snapshot()
		return "blocked", cleanup, workflow
	}
	workflow["classification"] = "workflow_complete"
	workflow["revoke_status"] = "completed"
	workflow["workflow_trace"] = trace.snapshot()
	return "passed", "completed", workflow
}

func revokeWorkflowToken(client *infoflow.Client, env environment, workflow map[string]any) string {
	cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := client.UserAuthorization.Revoke(cleanupCtx, userauthorization.RevokeRequest{User: env.userID, InstanceID: env.userInstanceID})
	if err != nil {
		workflow["revoke_diagnostics"] = platformDiagnosticEvidence(err)
		return "cleanup_failed_needs_owner_attention"
	}
	workflow["revoke_status"] = "completed"
	return "completed"
}

func grantWorkflowFailure(err error) (string, string) {
	var alreadyGranted *authAlreadyGrantedError
	if errors.As(err, &alreadyGranted) {
		return "authorized_no_new_event", "not_needed_no_new_resource"
	}
	var business *sdkerrors.BusinessError
	if errors.As(err, &business) && business.Code == "52005" {
		return "platform_resource_or_permission", "not_needed_no_resource_created"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "auth_success_not_observed", "manual_owner_cleanup_required"
	}
	var rejected *authRejectedError
	if errors.As(err, &rejected) {
		return "auth_rejected", "not_needed_no_resource_created"
	}
	return "auth_success_not_observed", "manual_owner_cleanup_required"
}

type authAlreadyGrantedError struct{}

func (e *authAlreadyGrantedError) Error() string {
	return "authorization already granted; no new auth_success event"
}

type authRejectedError struct{}

func (e *authRejectedError) Error() string { return "auth_rejected event observed" }

// runUserUGateCalendarMeeting is intentionally a single-process suite. It
// keeps the event id in memory, so get/update/delete and the follow-up meeting
// fetches can never accidentally target a credential or an owner-provided id
// from the result ledger. Mutations are opt-in; read-only calls still provide
// useful coverage when the gate is closed.
func runUserUGateCalendarMeeting(ctx context.Context, client *infoflow.Client, env environment, c smokeCase, now func() time.Time) result {
	r := baseResult(c, env.runID, "blocked", "not_required", "missing_input")
	operations := map[string]string{}
	var diagnostics map[string]any
	set := func(name, state string) { operations[name] = state }
	recordError := func(err error) {
		if err != nil {
			diagnostics = platformDiagnosticEvidence(err)
		}
	}
	finish := func(status, cleanup, classification string) result {
		r.Status, r.CleanupStatus = status, cleanup
		r.Evidence = map[string]any{"method": "sdk_public_user_ugate_calendar_meeting_suite", "operations": operations, "classification": classification, "sensitive_values_redacted": true}
		if diagnostics != nil {
			r.Evidence["diagnostics"] = diagnostics
		}
		return r
	}
	if strings.TrimSpace(env.ugateToken) == "" {
		return finish("blocked", "not_required", "missing_ugate_token")
	}
	if strings.TrimSpace(env.safeCalendarUser) == "" && !env.artifactOnly {
		return finish("blocked", "not_required", "missing_safe_calendar_user")
	}
	if env.artifactOnly {
		return runUserMeetingArtifactOnly(ctx, client, env, c, now)
	}

	// A bounded UTC window is stable enough for both list endpoints and avoids
	// putting any owner-controlled text in request or result diagnostics.
	end := now().Add(2 * time.Hour)
	begin := now().Add(-time.Hour)
	// User calendar/meeting endpoints use Unix seconds (10 digits), unlike
	// the millisecond timestamps used by several IM endpoints in this adapter.
	windowStart, windowEnd := begin.Unix(), end.Unix()
	eventID := ""
	callEventID := ""
	if env.allowCalendarMutation {
		body := userSmokeEventBody(env.safeCalendarUser, begin, end)
		created, err := client.User.Calendar.CreateEvent(ctx, usercalendar.Request{Body: body})
		if err != nil {
			recordError(err)
			set("calendar.create", "failed")
			return finish("failed", "cleanup_not_required", "calendar_create_failed")
		}
		set("calendar.create", "passed")
		eventID = userEventID(created.Data)
		if eventID == "" {
			set("calendar.create_event_discovery", "blocked_missing_event")
			return finish("blocked", "cleanup_manual_owner_attention", "created_event_id_not_observed")
		}

		if _, err := client.User.Calendar.GetEvent(ctx, usercalendar.Request{EventID: eventID}); err != nil {
			recordError(err)
			set("calendar.get", "failed")
		} else {
			set("calendar.get", "passed")
		}
		if _, err := client.User.Calendar.UpdateEvent(ctx, usercalendar.Request{EventID: eventID, Body: map[string]any{"subject": "InfoFlow SDK user smoke updated"}}); err != nil {
			recordError(err)
			set("calendar.update", "failed")
		} else {
			set("calendar.update", "passed")
		}
		if _, err := client.User.Calendar.DeleteEvent(ctx, usercalendar.Request{EventID: eventID}); err != nil {
			recordError(err)
			set("calendar.delete", "failed")
		} else {
			set("calendar.delete", "passed")
		}
	} else {
		set("calendar.create", "skipped_mutation_gate")
		set("calendar.get", "skipped_mutation_gate")
		set("calendar.update", "skipped_mutation_gate")
		set("calendar.delete", "skipped_mutation_gate")
	}

	freeBusy := usercalendar.FreeBusyRequest{StartTime: windowStart, EndTime: windowEnd, Emails: []string{env.safeCalendarUser}}
	if _, err := client.User.Calendar.GetFreeBusy(ctx, freeBusy); err != nil {
		recordError(err)
		set("calendar.free_busy", "failed")
	} else {
		set("calendar.free_busy", "passed")
	}
	if _, err := client.User.Calendar.QuerySchedule(ctx, freeBusy); err != nil {
		recordError(err)
		set("calendar.query_schedule", "failed")
	} else {
		set("calendar.query_schedule", "passed")
	}
	meetingWindow := usermeeting.ListRequest{BeginTime: windowStart, EndTime: windowEnd, TimeZone: "8", PageSize: 20, PageNumber: 1, ShowEnd: true}
	if out, err := client.User.Calendar.QueryMyMeetingDetail(ctx, meetingWindow); err != nil {
		recordError(err)
		set("calendar.query_my_meeting_detail", "failed")
	} else {
		set("calendar.query_my_meeting_detail", "passed")
		if eventID == "" {
			eventID = userEventID(out.Data)
		}
	}
	if env.allowCalendarMutation {
		if strings.TrimSpace(env.meetingInvitee) == "" {
			set("meeting.call", "blocked_missing_invitee")
		} else if callOut, err := client.User.Meeting.CallMeeting(ctx, usermeeting.CallRequest{Subject: "InfoFlow SDK user smoke", InviteUsers: []string{env.meetingInvitee}, StartRecord: true, StartAIGC: true}); err != nil {
			recordError(err)
			set("meeting.call", "failed")
		} else {
			set("meeting.call", "passed")
			callEventID = userEventID(callOut.Data)
		}
	} else {
		set("meeting.call", "skipped_mutation_gate")
	}
	if out, err := client.User.Meeting.ListMeetings(ctx, meetingWindow); err != nil {
		recordError(err)
		set("meeting.list", "failed")
	} else {
		set("meeting.list", "passed")
		if eventID == "" {
			eventID = userEventID(out.Data)
		}
	}
	if callEventID != "" {
		eventID = callEventID
	}
	if env.allowCalendarMutation && !meetingEndReached(env) {
		set("meeting.await_end", "awaiting_meeting_end")
		set("meeting.fetch_event_artifacts", "not_run_meeting_end_pending")
		set("meeting.fetch_asr", "not_run_meeting_end_pending")
		set("meeting.fetch_aigc", "not_run_meeting_end_pending")
		set("meeting.fetch_link", "not_run_meeting_end_pending")
	} else if eventID == "" {
		set("meeting.fetch_event_artifacts", "blocked_missing_event")
	} else {
		if _, err := client.User.Meeting.FetchASR(ctx, eventID); err != nil {
			recordError(err)
			set("meeting.fetch_asr", artifactFetchState(err))
		} else {
			set("meeting.fetch_asr", "passed")
		}
		if _, err := client.User.Meeting.FetchAIGC(ctx, eventID); err != nil {
			recordError(err)
			set("meeting.fetch_aigc", artifactFetchState(err))
		} else {
			set("meeting.fetch_aigc", "passed")
		}
		if _, err := client.User.Meeting.FetchLinkInfo(ctx, eventID); err != nil {
			recordError(err)
			set("meeting.fetch_link", artifactFetchState(err))
		} else {
			set("meeting.fetch_link", "passed")
		}
	}

	for _, state := range operations {
		if state == "failed" {
			return finish("failed", "completed", "one_or_more_routes_failed")
		}
	}
	if !env.allowCalendarMutation {
		return finish("blocked", "not_required", "mutation_gate_required")
	}
	if operations["meeting.await_end"] == "awaiting_meeting_end" {
		return finish("blocked", "completed", "awaiting_meeting_end")
	}
	if operations["meeting.fetch_event_artifacts"] == "blocked_missing_event" {
		return finish("blocked", "completed", "event_not_observed")
	}
	for _, name := range []string{"meeting.fetch_asr", "meeting.fetch_aigc", "meeting.fetch_link"} {
		if operations[name] == "blocked_artifact_not_ready" {
			return finish("blocked", "completed", "artifact_not_ready")
		}
	}
	return finish("passed", "completed", "suite_completed")
}

func artifactFetchState(err error) string {
	var httpErr *sdkerrors.HTTPError
	if errors.As(err, &httpErr) && (httpErr.StatusCode == http.StatusNotFound || httpErr.StatusCode == http.StatusNotImplemented) {
		return "blocked_artifact_not_ready"
	}
	var business *sdkerrors.BusinessError
	if errors.As(err, &business) && (strings.TrimSpace(business.Code) == "404" || strings.TrimSpace(business.Code) == "501") {
		return "blocked_artifact_not_ready"
	}
	return "failed"
}

// runUserMeetingArtifactOnly is the post-owner-end continuation path. It
// performs exactly one bounded meeting-list read followed by artifact reads;
// it never creates, updates, deletes, or calls a meeting.
func runUserMeetingArtifactOnly(ctx context.Context, client *infoflow.Client, env environment, c smokeCase, now func() time.Time) result {
	r := baseResult(c, env.runID, "blocked", "not_required", "awaiting_meeting_end")
	operations := map[string]string{"calendar.mutations": "not_run_artifact_only", "meeting.call": "not_run_artifact_only"}
	var diagnostics map[string]any
	finish := func(status, classification string) result {
		r.Status, r.CleanupStatus = status, "not_required"
		r.Evidence = map[string]any{"method": "sdk_public_user_meeting_artifact_only", "artifact_only": true, "operations": operations, "classification": classification, "sensitive_values_redacted": true}
		if diagnostics != nil {
			r.Evidence["diagnostics"] = diagnostics
		}
		return r
	}
	if strings.TrimSpace(env.ugateToken) == "" {
		return finish("blocked", "missing_ugate_token")
	}
	if !meetingEndReached(env) {
		operations["meeting.await_end"] = "awaiting_meeting_end"
		operations["meeting.list"] = "not_run_meeting_end_pending"
		operations["meeting.fetch_asr"] = "not_run_meeting_end_pending"
		operations["meeting.fetch_aigc"] = "not_run_meeting_end_pending"
		operations["meeting.fetch_link"] = "not_run_meeting_end_pending"
		return finish("blocked", "awaiting_meeting_end")
	}
	end := now().Add(2 * time.Hour)
	begin := now().Add(-time.Hour)
	window := usermeeting.ListRequest{BeginTime: begin.Unix(), EndTime: end.Unix(), TimeZone: "8", PageSize: 20, PageNumber: 1, ShowEnd: true}
	out, err := client.User.Meeting.ListMeetings(ctx, window)
	if err != nil {
		diagnostics = platformDiagnosticEvidence(err)
		operations["meeting.list"] = "failed"
		return finish("failed", "meeting_list_failed")
	}
	operations["meeting.list"] = "passed"
	eventID := userLatestEventID(out.Data)
	if eventID == "" {
		operations["meeting.fetch_event_artifacts"] = "blocked_missing_event"
		return finish("blocked", "event_not_observed")
	}
	fetches := []struct {
		name string
		call func() (userim.RawResult, error)
	}{
		{"meeting.fetch_asr", func() (userim.RawResult, error) { return client.User.Meeting.FetchASR(ctx, eventID) }},
		{"meeting.fetch_aigc", func() (userim.RawResult, error) { return client.User.Meeting.FetchAIGC(ctx, eventID) }},
		{"meeting.fetch_link", func() (userim.RawResult, error) { return client.User.Meeting.FetchLinkInfo(ctx, eventID) }},
	}
	for _, item := range fetches {
		name, fetch := item.name, item.call
		if _, callErr := fetch(); callErr != nil {
			diagnostics = platformDiagnosticEvidence(callErr)
			operations[name] = artifactFetchState(callErr)
		} else {
			operations[name] = "passed"
		}
	}
	for _, name := range []string{"meeting.fetch_asr", "meeting.fetch_aigc", "meeting.fetch_link"} {
		if operations[name] == "failed" {
			return finish("failed", "artifact_fetch_failed")
		}
		if operations[name] == "blocked_artifact_not_ready" {
			return finish("blocked", "artifact_not_ready")
		}
	}
	return finish("passed", "artifact_only_completed")
}

func userLatestEventID(raw json.RawMessage) string {
	ids := make([]string, 0)
	var walk func(any)
	walk = func(value any) {
		switch node := value.(type) {
		case map[string]any:
			if id, ok := node["eventId"].(string); ok && strings.TrimSpace(id) != "" {
				ids = append(ids, strings.TrimSpace(id))
			}
			if id, ok := node["event_id"].(string); ok && strings.TrimSpace(id) != "" {
				ids = append(ids, strings.TrimSpace(id))
			}
			keys := make([]string, 0, len(node))
			for key := range node {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				walk(node[key])
			}
		case []any:
			for _, child := range node {
				walk(child)
			}
		}
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	walk(value)
	seen := make(map[string]struct{}, len(ids))
	unique := ids[:0]
	for _, id := range ids {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	if len(unique) == 0 {
		return ""
	}
	return unique[len(unique)-1]
}

func userSmokeEventBody(attendee string, start, end time.Time) map[string]any {
	return map[string]any{
		"subject": "InfoFlow SDK user smoke",
		"start":   start.Unix(),
		"end":     end.Unix(),
		"type":    0, "startTimeZone": "Asia/Shanghai", "endTimeZone": "Asia/Shanghai", "allDay": false,
		"attendees":   []any{map[string]any{"email": attendee}},
		"reminderSet": true, "reminderMinutesBeforeStart": 5,
		"body": "InfoFlow SDK user smoke", "bodyType": "Text",
		"location": "远程会议", "conference": map[string]any{"bzType": 0},
	}
}

// userEventID walks only JSON object keys that are conventionally used by
// the user calendar/meeting envelopes. It never copies the discovered id
// into result evidence, and therefore cannot leak it through the adapter.
func userEventID(raw json.RawMessage) string {
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	var walk func(any) string
	walk = func(v any) string {
		switch node := v.(type) {
		case map[string]any:
			for _, key := range []string{"eventId", "event_id"} {
				if id, ok := node[key].(string); ok && strings.TrimSpace(id) != "" {
					return strings.TrimSpace(id)
				}
			}
			for _, child := range node {
				if id := walk(child); id != "" {
					return id
				}
			}
		case []any:
			for _, child := range node {
				if id := walk(child); id != "" {
					return id
				}
			}
		}
		return ""
	}
	return walk(value)
}

func meetingEndSignalValue(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "done", "ended", "complete", "completed":
		return true
	default:
		return false
	}
}

// meetingEndReached never invents an automatic completion. With no explicit
// signal and no configured wait budget it returns false immediately, leaving
// the suite in awaiting_meeting_end so an owner/controller can resume it.
func meetingEndReached(env environment) bool {
	if env.meetingEndSignaled {
		return true
	}
	checkFile := func() bool {
		if strings.TrimSpace(env.meetingEndSignalFile) == "" {
			return false
		}
		if info, err := os.Stat(filepath.Clean(env.meetingEndSignalFile)); err == nil {
			if info.IsDir() {
				return false
			}
			data, readErr := os.ReadFile(env.meetingEndSignalFile)
			return readErr == nil && (len(strings.TrimSpace(string(data))) == 0 || meetingEndSignalValue(string(data)))
		}
		return false
	}
	if checkFile() {
		return true
	}
	if env.meetingEndTimeout <= 0 {
		return false
	}
	deadline := time.Now().Add(env.meetingEndTimeout)
	for time.Now().Before(deadline) {
		time.Sleep(minimumInterval)
		if checkFile() {
			return true
		}
	}
	return false
}

func readEnvironment(getenv func(string) string) (environment, error) {
	env := environment{appKey: strings.TrimSpace(getenv("INFOFLOW_APP_KEY")), appSecret: strings.TrimSpace(getenv("INFOFLOW_APP_SECRET")), runID: strings.TrimSpace(getenv("INFOFLOW_SMOKE_RUN_ID"))}
	if env.appKey == "" {
		env.appKey = strings.TrimSpace(getenv("INFOFLOW_APP_ID"))
	}
	if env.appKey == "" || env.appSecret == "" || env.runID == "" {
		return environment{}, errors.New("required safe-online environment is absent")
	}
	env.wsAppKey = strings.TrimSpace(getenv("INFOFLOW_WS_APP_KEY"))
	if env.wsAppKey == "" {
		env.wsAppKey = env.appKey
	}
	env.wsAppSecret = strings.TrimSpace(getenv("INFOFLOW_WS_APP_SECRET"))
	if env.wsAppSecret == "" {
		env.wsAppSecret = env.appSecret
	}
	env.wsAppID = positiveID(getenv("INFOFLOW_WS_APP_ID"))
	if env.wsAppID == 0 {
		env.wsAppID = positiveID(getenv("INFOFLOW_WS_APP_KEY"))
	}
	env.wsTriggerMode = strings.ToLower(strings.TrimSpace(getenv("INFOFLOW_WS_TRIGGER_MODE")))
	env.userID = strings.TrimSpace(getenv("INFOFLOW_TEST_USER"))
	env.imageID = strings.TrimSpace(getenv("INFOFLOW_SMOKE_IMAGE_ID"))
	if env.imageID == "" {
		env.imageID = defaultImageBase64
	}
	// The shared safe-online configuration uses INFOFLOW_TEST_USER as the
	// disposable group owner when no explicit owner is supplied. Group APIs
	// require an email, while the shared fixture may hold the local-part.
	env.groupOwner = emailValue(getenv("INFOFLOW_SMOKE_GROUP_OWNER"))
	if env.groupOwner == "" {
		env.groupOwner = emailValue(env.userID)
	}
	// All message cases in one batch target the same owner-approved group.
	// Language-specific aliases take precedence because smoke.env may expose
	// more than one SDK fixture name.
	env.groupID = positiveID(getenv("INFOFLOW_NODE_TEST_GROUP_ID"))
	if env.groupID == 0 {
		env.groupID = positiveID(getenv("INFOFLOW_PYTHON_TEST_GROUP_ID"))
	}
	if env.groupID == 0 {
		env.groupID = positiveID(getenv("INFOFLOW_TEST_GROUP_ID"))
	}
	if env.groupID == 0 {
		env.groupID = positiveID(getenv("INFOFLOW_TEST_GROUP"))
	}
	env.sharedGroupID = positiveID(getenv("INFOFLOW_SMOKE_SHARED_GROUP_ID"))
	env.sharedGroupMode = strings.TrimSpace(getenv("INFOFLOW_SMOKE_SHARED_GROUP")) == "1"
	env.diagnosticDir = strings.TrimSpace(getenv("INFOFLOW_SMOKE_DIAGNOSTIC_DIR"))
	env.historyGroup = positiveID(getenv("INFOFLOW_HISTORY_GROUP_ID"))
	if env.historyGroup == 0 {
		env.historyGroup = env.groupID
	}
	env.safeMember = emailValue(getenv("INFOFLOW_SMOKE_SAFE_MEMBER"))
	if env.safeMember == "" {
		env.safeMember = emailValue(getenv("INFOFLOW_TEST_MEMBER"))
	}
	if env.safeMember == "" {
		env.safeMember = defaultSafeMember
	}
	env.managerEmail = emailValue(getenv("INFOFLOW_SMOKE_MANAGER_EMAIL"))
	env.menuMainKey = strings.TrimSpace(getenv("INFOFLOW_SMOKE_MENU_MAIN_KEY"))
	if env.menuMainKey == "" {
		env.menuMainKey = defaultMenuMainKey
	}
	env.agentID = agentID(getenv)
	env.secondaryAppKey = strings.TrimSpace(getenv("INFOFLOW_SECONDARY_APP_KEY"))
	if env.secondaryAppKey == "" {
		env.secondaryAppKey = strings.TrimSpace(getenv("INFOFLOW_SMOKE_SECONDARY_APP_KEY"))
	}
	env.secondaryAppSecret = strings.TrimSpace(getenv("INFOFLOW_SECONDARY_APP_SECRET"))
	if env.secondaryAppSecret == "" {
		env.secondaryAppSecret = strings.TrimSpace(getenv("INFOFLOW_SMOKE_SECONDARY_APP_SECRET"))
	}
	env.secondaryAgentID = positiveID(getenv("INFOFLOW_SECONDARY_AGENT_ID"))
	if env.secondaryAgentID == 0 {
		env.secondaryAgentID = positiveID(getenv("INFOFLOW_SMOKE_SECONDARY_AGENT_ID"))
	}
	seconds := strings.TrimSpace(getenv("INFOFLOW_SMOKE_REQUEST_INTERVAL_SECONDS"))
	if seconds == "" {
		seconds = "0.8"
	}
	v, err := strconv.ParseFloat(seconds, 64)
	if err != nil || time.Duration(v*float64(time.Second)) < minimumInterval {
		return environment{}, errors.New("interval must be at least 0.8 seconds")
	}
	env.interval = time.Duration(v * float64(time.Second))
	env.resumeAfter = strings.TrimSpace(getenv("INFOFLOW_SMOKE_GROUP_RESUME_AFTER"))
	// Continuation creates a new disposable group after a failed lease. Keep it
	// opt-in so the default safe-online invocation always performs one group
	// workflow and one final cleanup attempt only.
	env.allowGroupContinuation = strings.TrimSpace(getenv("INFOFLOW_SMOKE_ALLOW_GROUP_CONTINUATION")) == "1"
	env.robot2cToken = strings.TrimSpace(getenv("ROBOT2C_TOKEN"))
	if env.robot2cToken == "" {
		env.robot2cToken = strings.TrimSpace(getenv("GRAY_ROBOT2C_TOKEN"))
	}
	env.ugateToken = strings.TrimSpace(getenv("UGATE_TOKEN"))
	if env.ugateToken == "" {
		env.ugateToken = strings.TrimSpace(getenv("INFOFLOW_UGATE_TOKEN"))
	}
	env.userInstanceID = strings.TrimSpace(getenv("INFOFLOW_SMOKE_PERSONAL_INSTANCE_ID"))
	if env.userInstanceID == "" {
		env.userInstanceID = strings.TrimSpace(getenv("INFOFLOW_ROBOT2C_INSTANCE_ID"))
	}
	env.userPermission = strings.TrimSpace(getenv("INFOFLOW_SMOKE_PERSONAL_PERMISSION"))
	if env.userPermission == "" {
		env.userPermission = "infoflow:im:message:read"
	}
	// Existing authorization cleanup is deliberately isolated from the normal
	// Robot2C token and disabled unless both an explicit gate and an independent
	// old-token input are present. It is never inferred from Node/.env files.
	env.allowExistingAuthPrecleanup = strings.TrimSpace(getenv("INFOFLOW_SMOKE_ALLOW_EXISTING_AUTH_PRECLEANUP")) == "1"
	env.existingRobot2CToken = strings.TrimSpace(getenv("INFOFLOW_SMOKE_EXISTING_ROBOT2C_TOKEN"))
	env.safeCalendarUser = emailValue(getenv("INFOFLOW_SAFE_CALENDAR_USER"))
	if env.safeCalendarUser == "" {
		env.safeCalendarUser = emailValue(getenv("INFOFLOW_TEST_MEMBER"))
	}
	env.meetingInvitee = emailValue(getenv("INFOFLOW_PERSONAL_MEETING_INVITEE"))
	if env.meetingInvitee == "" {
		env.meetingInvitee = emailValue(getenv("INFOFLOW_TEST_MEMBER"))
	}
	env.allowCalendarMutation = strings.TrimSpace(getenv("INFOFLOW_ALLOW_PERSONAL_CALENDAR_MUTATION")) == "1"
	env.botCalendarID = strings.TrimSpace(getenv("INFOFLOW_LEGACY_CALENDAR_ID"))
	env.botMeetingInvitees = approvedSmokeInvitees(getenv("INFOFLOW_APPROVED_INVITE_TARGETS"))
	env.botMeetingGroupID = positiveID(getenv("INFOFLOW_LEGACY_MEETING_GROUP_ID"))
	if env.botMeetingGroupID == 0 {
		env.botMeetingGroupID = env.groupID
	}
	env.allowBotMutation = strings.TrimSpace(getenv("INFOFLOW_ACCEPTANCE_ALLOW_DISPOSABLE_MUTATIONS")) == "1"
	timeoutSeconds := strings.TrimSpace(getenv("INFOFLOW_SMOKE_SUMMARY_TIMEOUT_SECONDS"))
	if timeoutSeconds == "" {
		timeoutSeconds = strings.TrimSpace(getenv("INFOFLOW_SMOKE_SUMMARY_EVENT_TIMEOUT_SECONDS"))
	}
	if timeoutSeconds == "" {
		timeoutSeconds = strings.TrimSpace(getenv("INFOFLOW_SMOKE_ASYNC_EVENT_TIMEOUT_SECONDS"))
	}
	if timeoutSeconds == "" {
		timeoutSeconds = "600"
	}
	timeout, timeoutErr := strconv.ParseFloat(timeoutSeconds, 64)
	if timeoutErr != nil || timeout <= 0 {
		return environment{}, errors.New("summary timeout must be positive")
	}
	if timeout > 600 {
		timeout = 600
	}
	env.summaryTimeout = time.Duration(timeout * float64(time.Second))
	env.artifactOnly = strings.TrimSpace(getenv("INFOFLOW_PERSONAL_MEETING_ARTIFACT_ONLY")) == "1"
	env.includeRawResponse = strings.TrimSpace(getenv("INFOFLOW_SMOKE_INCLUDE_RAW_RESPONSE")) == "1"
	env.correlationDiagnostics = strings.TrimSpace(getenv("INFOFLOW_SMOKE_CORRELATION_DIAGNOSTICS")) == "1"
	env.restoreMenuJSON = strings.TrimSpace(getenv("INFOFLOW_RESTORE_SAFE_MENU_JSON"))
	env.generatedCallbackURL = strings.TrimSpace(getenv("INFOFLOW_SMOKE_GENERATED_CALLBACK_URL"))
	env.generatedCallbackToken = strings.TrimSpace(getenv("INFOFLOW_SMOKE_GENERATED_CALLBACK_TOKEN"))
	env.generatedCallbackAESKey = strings.TrimSpace(getenv("INFOFLOW_SMOKE_GENERATED_CALLBACK_AES_KEY"))
	env.meetingEndSignalFile = strings.TrimSpace(getenv("INFOFLOW_PERSONAL_MEETING_END_SIGNAL_FILE"))
	env.meetingEndSignaled = meetingEndSignalValue(getenv("INFOFLOW_PERSONAL_MEETING_END_SIGNAL")) || meetingEndSignalValue(getenv("INFOFLOW_PERSONAL_MEETING_ENDED"))
	meetingEndSeconds := strings.TrimSpace(getenv("INFOFLOW_PERSONAL_MEETING_END_TIMEOUT_SECONDS"))
	if meetingEndSeconds == "" {
		meetingEndSeconds = "900"
	}
	if meetingEndSeconds != "" {
		seconds, parseErr := strconv.ParseFloat(meetingEndSeconds, 64)
		if parseErr != nil || seconds < 0 {
			return environment{}, errors.New("meeting end timeout must not be negative")
		}
		env.meetingEndTimeout = time.Duration(seconds * float64(time.Second))
	}
	return env, nil
}

func (env environment) hasUserIdentity() bool {
	return env.userInstanceID != "" && (env.robot2cToken != "" || env.ugateToken != "")
}

// Read-only auth.list may use the SDK's local UGate cache when no explicit
// token is supplied. Mutation-capable workflows intentionally keep the
// stricter explicit-token predicate above.
func (env environment) hasUserIdentityReadOnly() bool {
	return env.userInstanceID != "" && (env.robot2cToken != "" || env.ugateToken != "" || localUGateCachePresent())
}

func localUGateCachePresent() bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	matches, err := filepath.Glob(filepath.Join(home, ".config", "uuap", ".eac_ugate_token_*"))
	return err == nil && len(matches) > 0
}

func userGrantClosed(result userim.RawResult) bool {
	var data struct {
		Status string `json:"status"`
	}
	_ = json.Unmarshal(result.Data, &data)
	return strings.EqualFold(strings.TrimSpace(data.Status), "closed")
}

// asyncEventMarker is supplied only by a controller that observed the SDK
// event router. An HTTP acknowledgement is deliberately insufficient evidence
// for either summary API.
type asyncEventMarker struct {
	EventType   string `json:"event_type"`
	Correlation string `json:"correlation"`
	Outcome     string `json:"outcome"`
}

func summaryEventEvidence(getenv func(string) string, eventType string, out userim.SummaryResult, method string) (string, map[string]any) {
	correlation := out.RequestID
	if correlation == "" {
		correlation = out.TaskID
	}
	evidence := map[string]any{"method": method, "event_type": eventType, "correlation_present": correlation != "", "sensitive_values_redacted": true}
	var marker asyncEventMarker
	if correlation == "" || json.Unmarshal([]byte(getenv("INFOFLOW_SMOKE_ASYNC_EVENT_MARKER")), &marker) != nil || marker.EventType != eventType || marker.Correlation != correlation || marker.Outcome != "success" {
		evidence["classification"] = "event_not_observed"
		return "blocked", evidence
	}
	evidence["classification"] = "event_success_observed"
	return "passed", evidence
}

// runSummaryWithWebSocket starts a real SDK WebSocket session before issuing
// the asynchronous summary request. The event handler is installed first so
// a fast platform response cannot race registration. The session is always
// disconnected before returning; workflow sessions enable AutoRegister so
// the platform switches callback mode before waiting for terminal events.
func runSummaryWithWebSocket(ctx context.Context, client *infoflow.Client, timeout time.Duration, eventType, method, path string, requestBody map[string]any, correlationDiagnostics bool, request func() (userim.SummaryResult, error)) (string, map[string]any) {
	result := evidence(method, "event_not_observed")
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	eventCh, unsubscribe, err := subscribeNormalizedSummaryEvents(client.Bot.Events, eventType)
	if err != nil {
		result["classification"] = "event_listener_failed"
		return "blocked", result
	}
	defer unsubscribe()
	enabled := true
	session, err := client.Bot.WebSocket.NewSession(infows.SessionOptions{AutoRegister: &enabled, AutoRegisterDelay: 10 * time.Millisecond})
	if err != nil {
		result["classification"] = "websocket_session_failed"
		return "blocked", result
	}
	if err := session.Connect(ctx); err != nil {
		result["classification"] = "websocket_connect_failed"
		return "blocked", result
	}
	defer func() { _ = session.Disconnect(context.Background()) }()
	if err := waitRegistrationBounded(ctx, session, timeout); err != nil {
		return "blocked", map[string]any{"method": method, "classification": "callback_registration_settle_timeout", "sensitive_values_redacted": true}
	}
	out, err := request()
	if err != nil {
		status, evidence := summaryRequestFailureEvidence(method, err)
		if correlationDiagnostics {
			evidence["correlation_diagnostics"] = summaryCorrelationDiagnostics(path, requestBody, diagnosticErrorRaw(err))
		}
		return status, evidence
	}
	result["ack_envelope"] = rawEnvelopeEvidence(out.RawJSON())
	if correlationDiagnostics {
		result["correlation_diagnostics"] = summaryCorrelationDiagnostics(path, requestBody, out.RawJSON())
	}
	correlationKind := "request_id"
	correlation := out.RequestID
	if eventType == "event.important_msg_summary_result" {
		correlationKind = "task_id"
		correlation = out.TaskID
	}
	result["correlation_present"] = correlation != ""
	result["timeout_seconds"] = timeout.Seconds()
	if correlation == "" {
		result["classification"] = "correlation_unavailable"
		result["acknowledgement_accepted"] = true
		result["wait_entered"] = true
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	observed, err := awaitNormalizedSummaryEvent(waitCtx, eventCh, correlationKind, correlation)
	if err != nil {
		if observed.Diagnostics.Code != "" {
			result["event_result"] = normalizedSummaryEvidence(observed)
			result["classification"] = "event_failed"
			return "failed", result
		}
		if correlation == "" {
			result["classification"] = "event_correlation_missing_timeout"
		} else {
			result["classification"] = "event_not_observed"
		}
		return "blocked", result
	}
	result["event_result"] = normalizedSummaryEvidence(observed)
	result["classification"] = "event_success_observed"
	if correlation == "" {
		result["correlation_unavailable"] = true
	}
	return "passed", result
}

// runSummaryOnExistingSession keeps the grant/auth WebSocket alive while the
// Robot2C-token client performs both summary requests. The session dispatcher
// is intentionally supplied separately because the token client is rebuilt
// with a fresh in-memory Robot2c-Token.
func runSummaryOnExistingSession(ctx context.Context, session *infows.Session, dispatcher *events.Dispatcher, trace *workflowTrace, timeout time.Duration, eventType, method, path string, requestBody map[string]any, correlationDiagnostics bool, request func() (userim.SummaryResult, error)) (string, map[string]any) {
	result := evidence(method, "event_not_observed")
	if session == nil || dispatcher == nil {
		result["classification"] = "websocket_session_unavailable"
		return "blocked", result
	}
	if timeout <= 0 || timeout > 600*time.Second {
		timeout = 600 * time.Second
	}
	eventCh, unsubscribe, err := subscribeNormalizedSummaryEvents(dispatcher, eventType, trace)
	if err != nil {
		result["classification"] = "event_listener_failed"
		return "blocked", result
	}
	defer unsubscribe()
	out, err := request()
	if err != nil {
		status, evidence := summaryRequestFailureEvidence(method, err)
		if correlationDiagnostics {
			evidence["correlation_diagnostics"] = summaryCorrelationDiagnostics(path, requestBody, diagnosticErrorRaw(err))
		}
		return status, evidence
	}
	result["ack_envelope"] = rawEnvelopeEvidence(out.RawJSON())
	if correlationDiagnostics {
		result["correlation_diagnostics"] = summaryCorrelationDiagnostics(path, requestBody, out.RawJSON())
	}
	correlationKind := "request_id"
	correlation := out.RequestID
	if eventType == "event.important_msg_summary_result" {
		correlationKind, correlation = "task_id", out.TaskID
	}
	result["correlation_present"] = correlation != ""
	result["timeout_seconds"] = timeout.Seconds()
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	observed, waitErr := awaitNormalizedSummaryEvent(waitCtx, eventCh, correlationKind, correlation)
	if waitErr != nil {
		if observed.Diagnostics.Code != "" {
			result["event_result"] = normalizedSummaryEvidence(observed)
			result["classification"] = "event_failed"
			return "failed", result
		}
		if correlation == "" {
			result["classification"] = "event_correlation_missing_timeout"
		} else {
			result["classification"] = "event_not_observed"
		}
		return "blocked", result
	}
	result["event_result"] = normalizedSummaryEvidence(observed)
	result["classification"] = "event_success_observed"
	if correlation == "" {
		result["correlation_unavailable"] = true
	}
	return "passed", result
}

func normalizedSummaryEvidence(observed events.SummaryEventResult) map[string]any {
	evidence := map[string]any{
		"event_type":          observed.EventType,
		"outcome":             observed.Outcome,
		"correlation_kind":    observed.Correlation.Kind,
		"correlation_present": observed.Correlation.ID != "",
		"subject_count":       len(observed.Subjects),
		"event_count":         len(observed.Events),
		"text_present":        observed.Text != "",
		"diagnostics": map[string]any{
			"code":            observed.Diagnostics.Code,
			"message":         sanitizeDiagnosticMessage(observed.Diagnostics.Message),
			"message_present": observed.Diagnostics.Message != "",
			"log_id_present":  observed.Diagnostics.LogID != "",
		},
		"raw_present":               len(observed.RawPayload) != 0,
		"sensitive_values_redacted": true,
	}
	return evidence
}

func rawEnvelopeEvidence(raw json.RawMessage) map[string]any {
	var root map[string]json.RawMessage
	_ = json.Unmarshal(raw, &root)
	e := map[string]any{"response_keys": []string{}, "data_keys": []string{}, "request_id": "absent", "task_id": "absent", "estimated_time": "absent", "sensitive_values_redacted": true}
	for k := range root {
		e["response_keys"] = append(e["response_keys"].([]string), k)
	}
	var data map[string]json.RawMessage
	_ = json.Unmarshal(root["data"], &data)
	for k := range data {
		e["data_keys"] = append(e["data_keys"].([]string), k)
	}
	e["nested_data_keys"] = nestedDataKeys(root)
	e["markers"] = envelopeMarkers(root)
	if envelopeHasAny(root, []string{"requestId", "request_id"}) {
		e["request_id"] = "redacted_present"
	}
	if envelopeHasAny(root, []string{"taskId", "task_id"}) {
		e["task_id"] = "redacted_present"
	}
	if envelopeHasAny(root, []string{"estimatedTime", "estimated_time"}) {
		e["estimated_time"] = "redacted_present"
	}
	return e
}

func envelopeHasAny(root map[string]json.RawMessage, keys []string) bool {
	objects := []map[string]json.RawMessage{root}
	if data, ok := rawObject(root["data"]); ok {
		objects = append(objects, data)
		if nested, ok := rawObject(data["data"]); ok {
			objects = append(objects, nested)
		}
	}
	for _, object := range objects {
		for _, key := range keys {
			if _, ok := object[key]; ok {
				return true
			}
		}
	}
	return false
}

func summaryCorrelationDiagnostics(path string, body map[string]any, raw json.RawMessage) map[string]any {
	return map[string]any{
		"path":                      path,
		"request_body":              summaryDiagnosticBody(body),
		"response":                  summaryResponseDiagnostics(raw),
		"sensitive_values_redacted": true,
	}
}

func summaryDiagnosticBody(body map[string]any) map[string]any {
	allowed := map[string]bool{
		"chatId": true, "chatType": true, "startTime": true, "endTime": true,
		"startQueryTime": true, "endQueryTime": true, "topicType": true, "intent": true, "unreadType": true,
	}
	out := make(map[string]any)
	for key, value := range body {
		if !allowed[key] {
			continue
		}
		if key == "intent" {
			out[key] = truncateDiagnosticMessage(sanitizeDiagnosticMessage(fmt.Sprint(value)))
		} else {
			out[key] = value
		}
	}
	return out
}

func summaryResponseDiagnostics(raw json.RawMessage) map[string]any {
	var root map[string]json.RawMessage
	_ = json.Unmarshal(raw, &root)
	levels := []struct {
		path   string
		object map[string]json.RawMessage
	}{{path: "top", object: root}}
	if data, ok := rawObject(root["data"]); ok {
		levels = append(levels, struct {
			path   string
			object map[string]json.RawMessage
		}{path: "data", object: data})
		if nested, ok := rawObject(data["data"]); ok {
			levels = append(levels, struct {
				path   string
				object map[string]json.RawMessage
			}{path: "data.data", object: nested})
		}
	}
	markers := make([]map[string]any, 0, len(levels))
	for _, level := range levels {
		marker := map[string]any{"path": level.path}
		setEnvelopeMarker(marker, level.object, "code")
		setEnvelopeMarker(marker, level.object, "errcode")
		setEnvelopeMarker(marker, level.object, "errmsg")
		setEnvelopeMarker(marker, level.object, "message")
		setEnvelopeMarker(marker, level.object, "msg")
		markers = append(markers, marker)
	}
	return map[string]any{
		"markers":        markers,
		"request_id":     summaryValueAtLevels(levels, []string{"requestId", "request_id"}),
		"task_id":        summaryValueAtLevels(levels, []string{"taskId", "task_id"}),
		"estimated_time": summaryValueAtLevels(levels, []string{"estimatedTime", "estimated_time"}),
		"log_id":         summaryValueAtLevels(levels, []string{"logId", "log_id"}),
	}
}

func summaryValueAtLevels(levels []struct {
	path   string
	object map[string]json.RawMessage
}, keys []string) string {
	for _, level := range levels {
		for _, key := range keys {
			if value, ok := level.object[key]; ok {
				return diagnosticEnvelopeValue(value)
			}
		}
	}
	return "absent"
}

func diagnosticErrorRaw(err error) json.RawMessage {
	var business *sdkerrors.BusinessError
	if errors.As(err, &business) {
		return business.RawJSON()
	}
	var httpErr *sdkerrors.HTTPError
	if errors.As(err, &httpErr) {
		return httpErr.Body()
	}
	var malformed *sdkerrors.MalformedResponseError
	if errors.As(err, &malformed) {
		return malformed.RawResponse()
	}
	return nil
}

func rawPageEnvelopeEvidence(pages []json.RawMessage) []map[string]any {
	out := make([]map[string]any, 0, len(pages))
	for _, page := range pages {
		out = append(out, rawEnvelopeEvidence(page))
	}
	return out
}

func keysOfRaw(value map[string]json.RawMessage) []string {
	out := make([]string, 0, len(value))
	for k := range value {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func nestedDataKeys(root map[string]json.RawMessage) []string {
	data, ok := rawObject(root["data"])
	if !ok {
		return []string{}
	}
	nested, ok := rawObject(data["data"])
	if !ok {
		return []string{}
	}
	return keysOfRaw(nested)
}

func rawObject(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, false
	}
	return object, true
}

func envelopeMarkers(root map[string]json.RawMessage) []map[string]any {
	levels := []struct {
		path   string
		object map[string]json.RawMessage
	}{
		{path: "top", object: root},
	}
	if data, ok := rawObject(root["data"]); ok {
		levels = append(levels, struct {
			path   string
			object map[string]json.RawMessage
		}{path: "data", object: data})
		if nested, ok := rawObject(data["data"]); ok {
			levels = append(levels, struct {
				path   string
				object map[string]json.RawMessage
			}{path: "data.data", object: nested})
		}
	}
	markers := make([]map[string]any, 0, len(levels))
	for _, level := range levels {
		marker := map[string]any{"path": level.path}
		setEnvelopeMarker(marker, level.object, "code")
		setEnvelopeMarker(marker, level.object, "errcode")
		setEnvelopeMarker(marker, level.object, "errmsg")
		setEnvelopeMarker(marker, level.object, "message")
		setEnvelopeMarker(marker, level.object, "msg")
		markers = append(markers, marker)
	}
	return markers
}

func setEnvelopeMarker(marker map[string]any, object map[string]json.RawMessage, key string) {
	raw, ok := object[key]
	marker[key+"_present"] = ok
	if !ok {
		return
	}
	value := diagnosticEnvelopeValue(raw)
	if key == "errmsg" || key == "message" || key == "msg" {
		marker[key] = truncateDiagnosticMessage(sanitizeDiagnosticMessage(value))
	} else {
		marker[key] = value
	}
}

func diagnosticEnvelopeValue(raw json.RawMessage) string {
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return "unparseable"
	}
	switch typed := value.(type) {
	case string:
		return truncateDiagnosticMessage(typed)
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(typed)
	case nil:
		return "null"
	default:
		return "non_scalar"
	}
}

func truncateDiagnosticMessage(value string) string {
	value = strings.TrimSpace(value)
	if len(value) <= 160 {
		return value
	}
	return value[:160] + "..."
}

func summaryRequestFailureEvidence(method string, err error) (string, map[string]any) {
	evidence := failureEvidence(method, err)
	evidence["acknowledgement_accepted"] = false
	evidence["wait_entered"] = false
	var business *sdkerrors.BusinessError
	if errors.As(err, &business) && business.Code == "52005" {
		evidence["classification"] = "platform_resource_or_permission"
		evidence["acknowledgement_accepted"] = false
		evidence["wait_entered"] = false
		return "blocked", evidence
	}
	return "failed", evidence
}

func subscribeSummaryEvents(dispatcher *events.Dispatcher, eventType string) (<-chan events.Event, func(), error) {
	if dispatcher == nil {
		return nil, func() {}, errors.New("event dispatcher is unavailable")
	}
	ch := make(chan events.Event, 8)
	handler := func(_ context.Context, event events.Event) error {
		select {
		case ch <- event:
		default:
		}
		return nil
	}
	if err := dispatcher.On(eventType, handler); err != nil {
		return nil, func() {}, err
	}
	return ch, func() { dispatcher.Off(eventType, handler) }, nil
}

type normalizedSummaryEvent struct {
	Result events.SummaryEventResult
	Err    error
}

func subscribeNormalizedSummaryEvents(dispatcher *events.Dispatcher, eventType string, traces ...*workflowTrace) (<-chan normalizedSummaryEvent, func(), error) {
	if dispatcher == nil {
		return nil, func() {}, errors.New("event dispatcher is unavailable")
	}
	ch := make(chan normalizedSummaryEvent, 8)
	cleanup, err := dispatcher.OnSummary(eventType, events.SummaryEventOptions{}, func(_ context.Context, result events.SummaryEventResult) error {
		if len(traces) > 0 && traces[0] != nil {
			traces[0].observeEvent(result.Type)
		}
		var observedErr error
		if code := strings.ToLower(strings.TrimSpace(result.Diagnostics.Code)); result.Outcome != "empty" && code != "" && code != "0" && code != "200" && code != "ok" && code != "success" {
			observedErr = fmt.Errorf("summary event failed (code %s)", result.Diagnostics.Code)
		}
		select {
		case ch <- normalizedSummaryEvent{Result: result, Err: observedErr}:
		default:
		}
		return nil
	})
	if err != nil {
		return nil, func() {}, err
	}
	return ch, cleanup, nil
}

func awaitNormalizedSummaryEvent(ctx context.Context, eventCh <-chan normalizedSummaryEvent, correlationKind, correlation string) (events.SummaryEventResult, error) {
	for {
		select {
		case <-ctx.Done():
			return events.SummaryEventResult{}, ctx.Err()
		case observed := <-eventCh:
			result := observed.Result
			if correlation != "" && (result.Correlation.Kind != correlationKind || result.Correlation.ID != correlation) {
				continue
			}
			if observed.Err != nil {
				return result, observed.Err
			}
			return result, nil
		}
	}
}

// authSuccessToken extracts a newly issued Robot2C token from an observed
// auth_success event. The value is returned to the caller only; it is never
// persisted or included in evidence.
func authSuccessToken(payload map[string]any, user, instance, authID string) string {
	if !authSuccessMatches(payload, user, instance, authID) {
		return ""
	}
	return authTokenValue(payload)
}

func authSuccessMatches(value any, user, instance, authID string) bool {
	if m, ok := value.(map[string]any); ok {
		matches := true
		anyField := false
		for _, pair := range []struct {
			keys     []string
			expected string
		}{{[]string{"user", "username"}, user}, {[]string{"instanceId", "instance_id"}, instance}, {[]string{"authId", "auth_id"}, authID}} {
			if pair.expected == "" {
				continue
			}
			found := false
			fieldPresent := false
			for current, v := range m {
				for _, key := range pair.keys {
					if strings.EqualFold(current, key) {
						fieldPresent = true
						if fmt.Sprint(v) == pair.expected {
							found = true
						}
					}
				}
			}
			if fieldPresent && !found {
				matches = false
			}
			anyField = anyField || fieldPresent
		}
		if matches && anyField {
			return true
		}
		for _, child := range m {
			if authSuccessMatches(child, user, instance, authID) {
				return true
			}
		}
	}
	if list, ok := value.([]any); ok {
		for _, child := range list {
			if authSuccessMatches(child, user, instance, authID) {
				return true
			}
		}
	}
	return false
}

func authTokenValue(value any) string {
	if m, ok := value.(map[string]any); ok {
		for current, v := range m {
			for _, key := range []string{"robot2cToken", "robot2c_token", "token"} {
				if strings.EqualFold(current, key) && strings.TrimSpace(fmt.Sprint(v)) != "" {
					return strings.TrimSpace(fmt.Sprint(v))
				}
			}
		}
		for _, child := range m {
			if token := authTokenValue(child); token != "" {
				return token
			}
		}
	}
	if list, ok := value.([]any); ok {
		for _, child := range list {
			if token := authTokenValue(child); token != "" {
				return token
			}
		}
	}
	return ""
}

type authGrantMatch struct {
	Path           string
	Value          string
	Classification string
}

func authAlreadyGrantedMatch(value any) *authGrantMatch {
	var walk func(any, string) *authGrantMatch
	walk = func(node any, path string) *authGrantMatch {
		switch current := node.(type) {
		case map[string]any:
			keys := make([]string, 0, len(current))
			for key := range current {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				child := current[key]
				childPath := key
				if path != "" {
					childPath = path + "." + key
				}
				if strings.EqualFold(key, "message") || strings.EqualFold(key, "msg") || strings.EqualFold(key, "status") || strings.EqualFold(key, "result") {
					text := strings.TrimSpace(fmt.Sprint(child))
					lower := strings.ToLower(text)
					if strings.Contains(lower, "already") && (strings.Contains(lower, "grant") || strings.Contains(lower, "permission")) {
						return &authGrantMatch{Path: childPath, Value: sanitizeAckValue(key, text), Classification: "already_granted"}
					}
				}
				if match := walk(child, childPath); match != nil {
					return match
				}
			}
		case []any:
			for index, child := range current {
				childPath := fmt.Sprintf("%s[%d]", path, index)
				if match := walk(child, childPath); match != nil {
					return match
				}
			}
		}
		return nil
	}
	return walk(value, "")
}

func sanitizeAckValue(key, value string) string {
	if strings.EqualFold(key, "token") || strings.Contains(strings.ToLower(key), "token") {
		return "redacted_present"
	}
	value = sanitizeDiagnosticMessage(value)
	return regexp.MustCompile(`(?i)(token\s*[=:]\s*)[^\s,;]+`).ReplaceAllString(value, `${1}[redacted]`)
}

func authAlreadyGranted(value any) bool { return authAlreadyGrantedMatch(value) != nil }

// redactedJSONShape retains envelope keys and scalar/container types but never
// stores values. Token-like and correlation fields become presence markers;
// message fields are represented only by presence to avoid persisting content.
func redactedJSONShape(raw []byte) any {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&value) != nil {
		return map[string]any{"parseable": false}
	}
	return redactJSONValue(value, "")
}

func redactJSONValue(value any, key string) any {
	lowerKey := strings.ToLower(key)
	if strings.Contains(lowerKey, "token") || strings.Contains(lowerKey, "secret") || strings.Contains(lowerKey, "password") || strings.Contains(lowerKey, "requestid") || strings.Contains(lowerKey, "request_id") || strings.Contains(lowerKey, "logid") || strings.Contains(lowerKey, "log_id") {
		return map[string]any{"present": value != nil}
	}
	if lowerKey == "message" || lowerKey == "msg" || lowerKey == "errmsg" || lowerKey == "returnmessage" {
		return map[string]any{"present": value != nil}
	}
	switch current := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(current))
		for childKey, child := range current {
			out[childKey] = redactJSONValue(child, childKey)
		}
		return out
	case []any:
		out := make([]any, len(current))
		for index, child := range current {
			out[index] = redactJSONValue(child, key)
		}
		return out
	case nil:
		return map[string]any{"type": "null"}
	case bool:
		return map[string]any{"type": "boolean"}
	case json.Number:
		return map[string]any{"type": "number"}
	default:
		return map[string]any{"type": "string"}
	}
}

type workflowTrace struct {
	mu            sync.Mutex
	started       time.Time
	stages        map[string]time.Time
	handlers      map[string]int
	eventTypes    map[string]int
	grantRequest  map[string]any
	grantResponse map[string]any
	authMatch     *authGrantMatch
}

func newWorkflowTrace(started time.Time) *workflowTrace {
	return &workflowTrace{started: started, stages: map[string]time.Time{}, handlers: map[string]int{}, eventTypes: map[string]int{}}
}

func (t *workflowTrace) mark(name string, at time.Time) {
	if t == nil || at.IsZero() {
		return
	}
	t.mu.Lock()
	if _, exists := t.stages[name]; !exists {
		t.stages[name] = at
	}
	t.mu.Unlock()
}

func (t *workflowTrace) Observe(diagnostic realtime.Diagnostic) {
	if t == nil {
		return
	}
	t.mark(diagnostic.Event, diagnostic.Timestamp)
}

func (t *workflowTrace) observeHandler(route string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.handlers[route]++
	t.mu.Unlock()
}

func (t *workflowTrace) observeEvent(eventType string) {
	t.observeEventAt(eventType, time.Now())
}

func (t *workflowTrace) observeEventAt(eventType string, at time.Time) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.eventTypes[eventType]++
	t.stages["event."+eventType+".received"] = at
	t.mu.Unlock()
}

func (t *workflowTrace) snapshot() map[string]any {
	if t == nil {
		return map[string]any{"status": "unavailable"}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	duration := func(start, end string) any {
		a, aok := t.stages[start]
		b, bok := t.stages[end]
		if !aok || !bok || b.Before(a) {
			return "evidence_unavailable"
		}
		return b.Sub(a).Milliseconds()
	}
	timing := map[string]any{
		"endpoint_allocation_ms":    duration("ws.endpoint.allocate.start", "ws.endpoint.allocate.success"),
		"connect_ms":                duration("ws.connect.start", "ws.connect.success"),
		"registration_ms":           duration("ws.registration.start", "ws.registration.success"),
		"registration_to_settle_ms": duration("ws.registration.success", "ws.registration.settled"),
		"settle_to_grant_ms":        duration("ws.registration.settled", "grant.request"),
		"grant_round_trip_ms":       duration("grant.request", "grant.response"),
		"grant_to_event_ms":         duration("grant.response", "event.event.auth_success.received"),
	}
	if _, ok := t.stages["ws.registration.settled"]; ok {
		timing["registration_settle_delay_ms"] = int64(500)
	} else {
		timing["registration_settle_delay_ms"] = "evidence_unavailable"
	}
	handlers := make(map[string]int, len(t.handlers))
	for key, value := range t.handlers {
		handlers[key] = value
	}
	events := make(map[string]int, len(t.eventTypes))
	count := 0
	for key, value := range t.eventTypes {
		events[key] = value
		count += value
	}
	result := map[string]any{
		"endpoint_allocation_route": "POST /open/ws/endpoint",
		"endpoint_url":              "evidence_unavailable (one-time endpoint is never persisted)",
		"handler_ready":             handlers,
		"handler_ready_count":       len(handlers),
		"received_event_types":      events,
		"received_event_count":      count,
		"timing_ms":                 timing,
		"sensitive_values_redacted": true,
	}
	if t.grantRequest != nil {
		result["grant_request"] = t.grantRequest
	}
	if t.grantResponse != nil {
		result["grant_response"] = t.grantResponse
	}
	if t.authMatch != nil {
		result["ack_match"] = map[string]any{"path": t.authMatch.Path, "value": t.authMatch.Value, "classification": t.authMatch.Classification}
	}
	return result
}

func existingAuthPrecleanupAllowed(env environment) bool {
	return env.allowExistingAuthPrecleanup && strings.TrimSpace(env.existingRobot2CToken) != ""
}

// grantAuthSuccessClient keeps the grant and auth_success wait in one process.
// The returned client carries only the in-memory token extracted from the
// correlated event; callers must use it immediately for dependent requests.
func grantAuthSuccessClient(ctx context.Context, client *infoflow.Client, env environment) (*infoflow.Client, *infows.Session, *events.Dispatcher, error) {
	return grantAuthSuccessClientWithTrace(ctx, client, env, nil)
}

func grantAuthSuccessClientWithTrace(ctx context.Context, client *infoflow.Client, env environment, trace *workflowTrace) (*infoflow.Client, *infows.Session, *events.Dispatcher, error) {
	grantClient := client
	var err error
	// A stale Robot2C token can itself be rejected with 52005. When a UGate
	// value is available, grant must explicitly use UGate-only so token
	// priority cannot select the stale Robot2C credential.
	if strings.TrimSpace(env.ugateToken) != "" || trace != nil {
		httpClient := throttledHTTPClient(env.interval)
		if trace != nil {
			httpClient = capturedWorkflowHTTPClient(env.interval, trace)
		}
		// The traced workflow grant is always UGate-only. When the explicit
		// value is blank, the SDK resolves its local UGate cache; the old
		// Robot2C token is reserved exclusively for opt-in precleanup above.
		user := user.Config{UGateToken: env.ugateToken}
		grantClient, err = infoflow.NewClient(infoflow.Config{AppKey: env.appKey, AppSecret: env.appSecret, HTTPClient: httpClient, User: user})
		if err != nil {
			return nil, nil, nil, err
		}
	}
	eventCh, unsubscribe, err := subscribeSummaryEvents(grantClient.Bot.Events, "event.auth_success")
	if err != nil {
		return nil, nil, nil, err
	}
	defer unsubscribe()
	rejectedCh, unsubscribeRejected, err := subscribeSummaryEvents(grantClient.Bot.Events, "event.auth_rejected")
	if err != nil {
		return nil, nil, nil, err
	}
	defer unsubscribeRejected()
	if trace != nil {
		trace.observeHandler("event.auth_success")
		trace.observeHandler("event.auth_rejected")
	}
	enabled := true
	options := infows.SessionOptions{AutoRegister: &enabled, AutoRegisterDelay: 10 * time.Millisecond}
	if trace != nil {
		options.Observer = trace
	}
	session, err := grantClient.Bot.WebSocket.NewSession(options)
	if err != nil {
		return nil, nil, nil, err
	}
	if trace != nil {
		trace.mark("ws.connect.start", time.Now())
	}
	if err = session.Connect(ctx); err != nil {
		return nil, nil, nil, err
	}
	keepSession := false
	defer func() {
		if !keepSession {
			_ = session.Disconnect(context.Background())
		}
	}()
	if err = waitRegistrationBounded(ctx, session, env.summaryTimeout); err != nil {
		return nil, nil, nil, err
	}
	if err = settleWorkflowRegistration(ctx); err != nil {
		return nil, nil, nil, err
	}
	if trace != nil {
		trace.mark("ws.registration.settled", time.Now())
	}
	grant, err := grantClient.UserAuthorization.Grant(ctx, userauthorization.GrantRequest{User: env.userID, InstanceID: env.userInstanceID, Permissions: []string{env.userPermission}, ExpiredDays: 1})
	if err != nil {
		return nil, nil, nil, err
	}
	authID := ""
	var data map[string]any
	_ = json.Unmarshal(grant.Data, &data)
	if strings.EqualFold(strings.TrimSpace(fmt.Sprint(data["status"])), "closed") {
		return nil, nil, nil, sdkerrors.NewBusiness("52005", "", nil)
	}
	if match := authAlreadyGrantedMatch(data); match != nil {
		if trace != nil {
			trace.mu.Lock()
			if trace.authMatch == nil {
				if match.Path != "" {
					match.Path = "data." + match.Path
				}
				trace.authMatch = match
			}
			trace.mu.Unlock()
		}
		return nil, nil, nil, &authAlreadyGrantedError{}
	}
	for _, key := range []string{"authId", "auth_id"} {
		if v, ok := data[key]; ok {
			authID = fmt.Sprint(v)
		}
	}
	waitCtx, cancel := context.WithTimeout(ctx, env.summaryTimeout)
	defer cancel()
	for {
		select {
		case <-waitCtx.Done():
			return nil, nil, nil, waitCtx.Err()
		case event := <-rejectedCh:
			if trace != nil {
				trace.observeEvent(event.Type)
			}
			return nil, nil, nil, &authRejectedError{}
		case event := <-eventCh:
			if trace != nil {
				trace.observeEvent(event.Type)
			}
			token := authSuccessToken(event.Payload(), env.userID, env.userInstanceID, authID)
			if token == "" {
				continue
			}
			robotClient, clientErr := infoflow.NewClient(infoflow.Config{AppKey: env.appKey, AppSecret: env.appSecret, HTTPClient: throttledHTTPClient(env.interval), User: user.Config{Robot2CToken: token}})
			if clientErr != nil {
				return nil, nil, nil, clientErr
			}
			keepSession = true
			return robotClient, session, grantClient.Bot.Events, nil
		}
	}
}

func waitRegistrationBounded(parent context.Context, session *infows.Session, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	waitCtx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	return session.WaitRegistration(waitCtx)
}

func settleWorkflowRegistration(ctx context.Context) error {
	timer := time.NewTimer(500 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func awaitSummaryEvent(ctx context.Context, eventCh <-chan events.Event, correlation string) (events.Event, error) {
	for {
		select {
		case <-ctx.Done():
			return events.Event{}, ctx.Err()
		case event := <-eventCh:
			payload := event.Payload()
			if (correlation == "" || summaryPayloadMatches(payload, correlation)) && summaryPayloadSucceeded(payload) {
				return event, nil
			}
		}
	}
}

func summaryPayloadMatches(payload map[string]any, correlation string) bool {
	if strings.TrimSpace(correlation) == "" {
		return false
	}
	return summaryPayloadHasValue(payload, map[string]struct{}{"requestId": {}, "request_id": {}, "taskId": {}, "task_id": {}, "correlation": {}}, correlation)
}

func summaryPayloadHasValue(value any, keys map[string]struct{}, expected string) bool {
	switch node := value.(type) {
	case map[string]any:
		for key, child := range node {
			if _, ok := keys[key]; ok && fmt.Sprint(child) == expected {
				return true
			}
			if summaryPayloadHasValue(child, keys, expected) {
				return true
			}
		}
	case []any:
		for _, child := range node {
			if summaryPayloadHasValue(child, keys, expected) {
				return true
			}
		}
	}
	return false
}

func summaryPayloadSucceeded(value any) bool {
	switch node := value.(type) {
	case map[string]any:
		for key, child := range node {
			switch strings.ToLower(key) {
			case "status", "outcome", "result":
				if text, ok := child.(string); ok {
					switch strings.ToLower(strings.TrimSpace(text)) {
					case "success", "succeeded", "completed", "ok":
						return true
					}
				}
			case "success":
				if ok, yes := child.(bool); yes && ok {
					return true
				}
			}
			if summaryPayloadSucceeded(child) {
				return true
			}
		}
	case []any:
		for _, child := range node {
			if summaryPayloadSucceeded(child) {
				return true
			}
		}
	}
	return false
}

func emailValue(value string) string {
	normalized := strings.TrimSpace(value)
	if normalized == "" {
		return ""
	}
	if strings.Contains(normalized, "@") {
		return normalized
	}
	return normalized + "@baidu.com"
}

// smokeGroupMembers keeps owner and configured safe member distinct while
// retaining a valid owner-only request if a caller explicitly supplies the
// same identity for both values.
func smokeGroupMembers(owner, safeMember string) []string {
	owner = emailValue(owner)
	member := emailValue(safeMember)
	if member == "" {
		member = defaultSafeMember
	}
	if member == owner {
		return []string{owner}
	}
	return []string{owner, member}
}

// hasDisposableGroupInputs checks the inputs for the communication cases that
// must not touch the shared configured group. The actual fixture deliberately
// uses defaultSafeMember, not an arbitrary target override, so every mutation
// is bounded to an owner-approved disposable group.
func hasDisposableGroupInputs(env environment) bool {
	return strings.TrimSpace(env.groupOwner) != "" && env.agentID > 0
}

var sharedCommunicationRoutes = []string{
	"POST_robot_group_create",
	"POST_robot_msg_groupmsgsend",
	"POST_robot_group_msgRecall",
	"POST_robot_group_sendInteractionMsg",
	"POST_im_streaming_card_create",
	"POST_im_streaming_card_update_group",
	"POST_robot_group_disband",
}

const (
	groupStepSendRecall = iota
	groupStepInteraction
	groupStepStreaming
)

type sharedGroupLease struct {
	states             map[string]string
	diagnostics        map[string]map[string]any
	created            bool
	cleanupCompleted   bool
	cleanupStatus      string
	robotAdmission     string
	failedStep         int
	failedRoute        string
	continuationReason string
}

// runSharedDisposableGroupCommunication coalesces all compatible group
// communication cases into one disposable lease. A route failure is never
// retried. Only after its final disband succeeds may the still-independent
// later steps move to one continuation lease.
func runSharedDisposableGroupCommunication(ctx context.Context, client *infoflow.Client, env environment, c smokeCase, now func() time.Time, sleep func(time.Duration)) result {
	leases := make([]sharedGroupLease, 0, 2)
	caseStates := map[string]string{
		"im.message.send.group":          "blocked_not_run",
		"im.message.interaction.group":   "blocked_not_run",
		"im.streaming_card.create.group": "blocked_not_run",
		"im.streaming_card.update.group": "blocked_not_run",
	}
	startStep := groupStepSendRecall
	continuationReason := ""
	for {
		lease := runSharedGroupLease(ctx, client, env, now, sleep, startStep, continuationReason)
		leases = append(leases, lease)
		mergeSharedCaseStates(caseStates, lease)
		if !env.allowGroupContinuation || !lease.created || !lease.cleanupCompleted || lease.failedStep < groupStepSendRecall || lease.failedStep >= groupStepStreaming {
			break
		}
		startStep = lease.failedStep + 1
		continuationReason = "prior_route_failure_after_completed_final_disband"
	}

	status := "passed"
	for _, value := range caseStates {
		if value != "passed" {
			status = "failed"
			break
		}
	}
	cleanupStatus := "not_required"
	for _, lease := range leases {
		if lease.created {
			cleanupStatus = "completed"
		}
		if !lease.cleanupCompleted {
			cleanupStatus = lease.cleanupStatus
			status = "failed"
			break
		}
	}
	return result{
		SchemaVersion: 1,
		RunID:         env.runID,
		Language:      "go",
		CaseID:        c.CaseID,
		RouteID:       c.RouteID,
		Status:        status,
		CleanupStatus: cleanupStatus,
		Evidence:      sharedCommunicationEvidence(leases, caseStates),
	}
}

// runSharedGroupLease guarantees that every successful create is followed by
// exactly one final disband before the lease result is returned.
func runSharedGroupLease(ctx context.Context, client *infoflow.Client, env environment, now func() time.Time, sleep func(time.Duration), startStep int, continuationReason string) (lease sharedGroupLease) {
	lease.states = make(map[string]string, len(sharedCommunicationRoutes))
	lease.diagnostics = make(map[string]map[string]any)
	lease.failedStep = -1
	lease.robotAdmission = "unknown"
	lease.continuationReason = continuationReason
	for _, route := range sharedCommunicationRoutes {
		lease.states[route] = "blocked_not_run"
	}
	for step := groupStepSendRecall; step < startStep; step++ {
		for _, route := range sharedStepRoutes(step) {
			lease.states[route] = "not_attempted_prior_workflow"
		}
	}

	created, err := client.Bot.IM.Group.Create(ctx, botim.CreateGroupRequest{
		GroupName: safeMessage("communication-disposable-group", now()), GroupOwner: env.groupOwner,
		MemberList: smokeGroupMembers(env.groupOwner, defaultSafeMember), RobotList: []int64{env.agentID}, RobotManagers: []int64{env.agentID}, FriendlyLevel: 3, SearchAbility: 0,
	})
	if err != nil {
		lease.states["POST_robot_group_create"] = "failed_sdk_or_platform_error_redacted"
		lease.diagnostics["POST_robot_group_create"] = platformDiagnosticEvidence(err)
		lease.cleanupStatus = "not_required_create_failed"
		return lease
	}
	lease.created = true
	lease.states["POST_robot_group_create"] = "passed"
	lease.robotAdmission = admissionState(created.FailRobotIDs, env.agentID)
	defer func() {
		sleep(env.interval)
		_, cleanupErr := client.Bot.IM.Group.Disband(context.Background(), botim.DisbandGroupRequest{GroupID: created.GroupID, GroupOwner: env.groupOwner})
		if cleanupErr != nil {
			lease.states["POST_robot_group_disband"] = "failed_sdk_or_platform_error_redacted"
			lease.diagnostics["POST_robot_group_disband"] = platformDiagnosticEvidence(cleanupErr)
			lease.cleanupStatus = "cleanup_failed_needs_owner_attention"
			return
		}
		lease.states["POST_robot_group_disband"] = "passed"
		lease.cleanupCompleted = true
		lease.cleanupStatus = "completed"
	}()
	if lease.robotAdmission != "accepted" {
		lease.states["POST_robot_group_create"] = "blocked_robot_not_added"
		return lease
	}

	// One deliberate propagation wait after each create; it is never a retry.
	sleep(time.Second)
	for step := startStep; step <= groupStepStreaming; step++ {
		if failedRoute := runSharedGroupStep(ctx, client, env, created.GroupID, now, sleep, step, lease.states, lease.diagnostics); failedRoute != "" {
			lease.failedStep, lease.failedRoute = step, failedRoute
			for later := step + 1; later <= groupStepStreaming; later++ {
				for _, route := range sharedStepRoutes(later) {
					lease.states[route] = "blocked_prior_route_failure"
				}
			}
			return lease
		}
	}
	return lease
}

func sharedStepRoutes(step int) []string {
	switch step {
	case groupStepSendRecall:
		return []string{"POST_robot_msg_groupmsgsend", "POST_robot_group_msgRecall"}
	case groupStepInteraction:
		return []string{"POST_robot_group_sendInteractionMsg"}
	default:
		return []string{"POST_im_streaming_card_create", "POST_im_streaming_card_update_group"}
	}
}

func runSharedGroupStep(ctx context.Context, client *infoflow.Client, env environment, groupID int64, now func() time.Time, sleep func(time.Duration), step int, states map[string]string, diagnostics map[string]map[string]any) string {
	fail := func(route string, err error) string {
		states[route] = "failed_sdk_or_platform_error_redacted"
		diagnostics[route] = platformDiagnosticEvidence(err)
		return route
	}
	switch step {
	case groupStepSendRecall:
		sent, err := client.Bot.IM.Message.SendToGroup(ctx, groupID, safeMessage("group", now()))
		if err != nil {
			return fail("POST_robot_msg_groupmsgsend", err)
		}
		states["POST_robot_msg_groupmsgsend"] = "passed"
		sleep(env.interval)
		if err = client.Bot.IM.Message.RevokeGroupMessage(ctx, botim.RevokeGroupMessageRequest{GroupID: groupID, MessageID: sent.MessageID, MessageSequenceID: sent.MessageSequenceID}); err != nil {
			return fail("POST_robot_group_msgRecall", err)
		}
		states["POST_robot_group_msgRecall"] = "passed"
	case groupStepInteraction:
		if err := client.Bot.IM.Message.SendInteractionMessage(ctx, botim.InteractionMessageRequest{Header: botim.InteractionHeader{ToType: "group", ToID: groupID}, Body: []botim.InteractionBody{{Type: "TEXT", Content: safeMessage("interaction", now())}}}); err != nil {
			return fail("POST_robot_group_sendInteractionMsg", err)
		}
		states["POST_robot_group_sendInteractionMsg"] = "passed"
	case groupStepStreaming:
		streamEnv := env
		streamEnv.groupID = groupID
		create, err := client.Bot.IM.Message.CreateStreamingCard(ctx, streamingCreatePayload(streamEnv, true, now()))
		if err != nil {
			return fail("POST_im_streaming_card_create", err)
		}
		states["POST_im_streaming_card_create"] = "passed"
		modifyToken, err := streamingModifyToken(create)
		if err != nil {
			return fail("POST_im_streaming_card_create", err)
		}
		sleep(env.interval)
		response, err := client.Bot.IM.Message.UpdateGroupStreamingCard(ctx, streamingGroupUpdatePayload(streamEnv, modifyToken))
		if err != nil {
			return fail("POST_im_streaming_card_update_group", err)
		}
		if !streamingResponseOK(response) {
			return fail("POST_im_streaming_card_update_group", errors.New("streaming group update response is not successful"))
		}
		states["POST_im_streaming_card_update_group"] = "passed"
	}
	return ""
}

func mergeSharedCaseStates(cases map[string]string, lease sharedGroupLease) {
	if route := lease.states["POST_robot_msg_groupmsgsend"]; route != "not_attempted_prior_workflow" {
		cases["im.message.send.group"] = sharedStepStatus(route, lease.states["POST_robot_group_msgRecall"])
	}
	if route := lease.states["POST_robot_group_sendInteractionMsg"]; route != "not_attempted_prior_workflow" {
		cases["im.message.interaction.group"] = sharedStepStatus(route)
	}
	if route := lease.states["POST_im_streaming_card_create"]; route != "not_attempted_prior_workflow" {
		cases["im.streaming_card.create.group"] = sharedStepStatus(route)
		cases["im.streaming_card.update.group"] = sharedStepStatus(route, lease.states["POST_im_streaming_card_update_group"])
	}
}

func sharedStepStatus(routes ...string) string {
	for _, route := range routes {
		if route != "passed" {
			return route
		}
	}
	return "passed"
}

func sharedCommunicationEvidence(leases []sharedGroupLease, caseStates map[string]string) map[string]any {
	workflows := make([]map[string]any, 0, len(leases))
	for index, lease := range leases {
		workflow := map[string]any{
			"kind":            "initial",
			"cleanup_status":  lease.cleanupStatus,
			"robot_admission": lease.robotAdmission,
			"route_matrix":    routeEvidence("sdk_public_group_communication_workflow", lease.states, lease.diagnostics)["route_matrix"],
		}
		if index > 0 {
			workflow["kind"] = "continuation"
			workflow["continuation_reason"] = lease.continuationReason
		}
		workflows = append(workflows, workflow)
	}
	return map[string]any{
		"method":                    "sdk_public_group_communication_workflow",
		"group_fixture":             "owner_default_safe_member_robot",
		"case_matrix":               caseStates,
		"workflows":                 workflows,
		"sensitive_values_redacted": true,
	}
}

// runDisposableGroup keeps cleanup in a defer, but returns only after that
// defer has updated the result. This prevents the redacted ledger from
// claiming cleanup before the disband call has actually completed.
func runDisposableGroup(ctx context.Context, client *infoflow.Client, env environment, c smokeCase, now func() time.Time, sleep func(time.Duration)) (r result) {
	r = baseResult(c, env.runID, "blocked", "not_required", "unsupported_case")
	if env.agentID <= 0 {
		r.Evidence = evidence("sdk_public_group_create", "missing_agent_id")
		return r
	}
	created, callErr := client.Bot.IM.Group.Create(ctx, botim.CreateGroupRequest{
		GroupName: safeMessage("disposable-group", now()), GroupOwner: env.groupOwner,
		MemberList: []string{env.groupOwner}, RobotList: []int64{env.agentID}, FriendlyLevel: 3, SearchAbility: 0,
	})
	if callErr != nil {
		r.Status, r.Evidence = "failed", evidence("sdk_public_group_create", classify(callErr))
		return r
	}
	operations := map[string]string{"create": "passed"}
	defer func() {
		sleep(env.interval)
		_, cleanupErr := client.Bot.IM.Group.Disband(context.Background(), botim.DisbandGroupRequest{GroupID: created.GroupID, GroupOwner: env.groupOwner})
		if cleanupErr != nil {
			operations["disband"] = "failed_" + classify(cleanupErr)
			r.Status, r.CleanupStatus = "failed", "cleanup_failed_needs_owner_attention"
			r.Evidence = groupEvidence(operations)
			return
		}
		operations["disband"] = "passed"
		r.CleanupStatus = "completed"
		r.Evidence = groupEvidence(operations)
	}()

	// A newly created group is eventually consistent. The explicit settle delay
	// is longer than the request floor and occurs before the first dependent
	// mutation; the throttled transport serializes every actual request.
	sleep(time.Second)
	call := func(name string, invoke func() error) {
		if err := invoke(); err != nil {
			operations[name] = "failed_" + classify(err)
			return
		}
		operations[name] = "passed"
	}
	group := botim.GroupIDRequest{GroupID: created.GroupID}
	call("get_info", func() error { _, err := client.Bot.IM.Group.GetInfo(ctx, group); return err })
	call("list_members", func() error {
		_, err := client.Bot.IM.Group.Members(ctx, botim.MemberListRequest{GroupID: created.GroupID})
		return err
	})
	call("update_name", func() error {
		_, err := client.Bot.IM.Group.UpdateName(ctx, botim.UpdateGroupNameRequest{GroupID: created.GroupID, Name: safeMessage("renamed", now())})
		return err
	})
	call("update_bulletin", func() error {
		_, err := client.Bot.IM.Group.UpdateBulletin(ctx, botim.UpdateBulletinRequest{GroupID: created.GroupID, Bulletin: "InfoFlow SDK disposable smoke"})
		return err
	})
	call("set_sidebar", func() error {
		_, err := client.Bot.IM.Group.SetSidebar(ctx, botim.SidebarRequest{GroupID: created.GroupID, SidebarLink: "https://example.com/infoflow-sdk-smoke", AutoOpen: botim.Int(0), CustomSidebar: botim.Int(1)})
		return err
	})
	call("add_chat_tab", func() error {
		_, err := client.Bot.IM.Group.AddChatTab(ctx, botim.AddChatTabRequest{ChatID: created.GroupID, TabName: "SDK smoke", TabLink: "https://example.com/infoflow-sdk-smoke"})
		return err
	})
	if env.menuMainKey == "" {
		operations["update_menu_visible"] = "blocked_missing_menu_key"
	} else {
		call("update_menu_visible", func() error {
			_, err := client.Bot.IM.Group.UpdateMenuVisible(ctx, botim.UpdateMenuVisibilityRequest{GroupID: created.GroupID, CustomMenus: botim.MenuVisibility{OperationType: "show", MainMenuKeys: []string{env.menuMainKey}}})
			return err
		})
	}
	call("support_auth", func() error { _, err := client.Bot.IM.Group.SupportAuth(ctx, group); return err })
	call("cancel_auth", func() error { _, err := client.Bot.IM.Group.CancelAuth(ctx, group); return err })
	call("set_managers", func() error {
		_, err := client.Bot.IM.Group.SetManagers(ctx, botim.SetManagersRequest{GroupID: created.GroupID, RobotAgentIDs: []int64{env.agentID}})
		return err
	})
	call("modify_user_remark", func() error {
		_, err := client.Bot.IM.Group.ModifyUserRemark(ctx, botim.ModifyUserRemarkRequest{ToUserID: env.groupOwner, GroupID: strconv.FormatInt(created.GroupID, 10), Remark: "SDK smoke"})
		return err
	})
	if env.safeMember == "" || env.safeMember == env.groupOwner {
		operations["add_members"] = "not_applicable_no_distinct_safe_member"
		operations["remove_members"] = "not_applicable_no_distinct_safe_member"
	} else {
		members := botim.MembersRequest{GroupID: created.GroupID, MemberList: env.safeMember}
		if err := func() error { _, err := client.Bot.IM.Group.AddMembers(ctx, members); return err }(); err != nil {
			operations["add_members"] = "failed_" + classify(err)
			operations["remove_members"] = "blocked_add_members_failed"
		} else {
			operations["add_members"] = "passed"
			call("remove_members", func() error { _, err := client.Bot.IM.Group.RemoveMembers(ctx, members); return err })
		}
	}
	// Quit is exposed and locally tested, but is not safe in this one-group
	// workflow: it can remove the robot's authority required by the mandatory
	// final disband. A separate owner-approved manual-cleanup lease is required.
	operations["quit"] = "not_applicable_preserves_required_disband_cleanup"
	r.Status = "passed"
	return r
}

// runDisposableCreateDisband is the smallest safe mutation workflow for a
// route-profile smoke: one public create, extraction of its returned group ID,
// and one public disband. It deliberately has no retries or dependent calls.
func runDisposableCreateDisband(ctx context.Context, client *infoflow.Client, env environment, c smokeCase, now func() time.Time, sleep func(time.Duration)) result {
	r := baseResult(c, env.runID, "blocked", "not_required", "unsupported_case")
	if env.agentID <= 0 {
		r.Evidence = evidence("sdk_public_group_create", "missing_agent_id")
		return r
	}
	created, err := client.Bot.IM.Group.Create(ctx, botim.CreateGroupRequest{
		GroupName: safeMessage("disposable-group", now()), GroupOwner: env.groupOwner,
		MemberList: smokeGroupMembers(env.groupOwner, env.safeMember), RobotList: []int64{env.agentID}, FriendlyLevel: 3, SearchAbility: 0,
	})
	if err != nil {
		r.Status, r.Evidence = "failed", evidence("sdk_public_group_create", classify(err))
		return r
	}
	// The adapter keeps the returned ID in memory only. The request transport
	// independently enforces the >=500 ms interval before the disband request.
	sleep(env.interval)
	_, err = client.Bot.IM.Group.Disband(ctx, botim.DisbandGroupRequest{GroupID: created.GroupID, GroupOwner: env.groupOwner})
	if err != nil {
		r.Status, r.CleanupStatus = "failed", "cleanup_failed_needs_owner_attention"
		r.Evidence = groupEvidence(map[string]string{"create": "passed", "disband": "failed_" + classify(err)})
		return r
	}
	r.Status, r.CleanupStatus = "passed", "completed"
	r.Evidence = groupEvidence(map[string]string{"create": "passed", "disband": "passed"})
	return r
}

// runCreateDisbandDiagnostic performs only the owner-authorized diagnostic
// workflow. Its evidence has exactly four safe fields and never retains the
// created group ID, owner, request body, or raw response.
func runCreateDisbandDiagnostic(ctx context.Context, client *infoflow.Client, env environment, c smokeCase, now func() time.Time, sleep func(time.Duration)) result {
	r := baseResult(c, env.runID, "blocked", "not_required", "diagnostic")
	created, err := client.Bot.IM.Group.Create(ctx, botim.CreateGroupRequest{
		GroupName: safeMessage("disband-diagnostic", now()), GroupOwner: env.groupOwner,
		MemberList: smokeGroupMembers(env.groupOwner, env.safeMember), RobotList: []int64{env.agentID}, FriendlyLevel: 3, SearchAbility: 0,
	})
	if err != nil {
		r.Status, r.Evidence = "failed", platformDiagnosticEvidence(err)
		return r
	}
	sleep(env.interval)
	_, err = client.Bot.IM.Group.Disband(ctx, botim.DisbandGroupRequest{GroupID: created.GroupID, GroupOwner: env.groupOwner})
	if err != nil {
		r.Status, r.CleanupStatus, r.Evidence = "failed", "cleanup_failed_needs_owner_attention", platformDiagnosticEvidence(err)
		return r
	}
	r.Status, r.CleanupStatus, r.Evidence = "passed", "completed", platformDiagnosticEvidence(nil)
	return r
}

// runDisposableMenuVisibility makes the smallest restore-safe live proof for
// the group-menu route: create one temporary group, update its menu once, then
// issue exactly one final disband. It intentionally does not invoke any other
// workspace route or retry a mutation.
func runDisposableMenuVisibility(ctx context.Context, client *infoflow.Client, env environment, c smokeCase, now func() time.Time, sleep func(time.Duration)) (r result) {
	states := map[string]string{
		"POST_robot_group_create":            "blocked_not_run",
		"POST_robot_group_updateMenuVisible": "blocked_not_run",
		"POST_robot_group_disband":           "blocked_not_run",
	}
	diagnostics := make(map[string]map[string]any)
	r = baseResult(c, env.runID, "blocked", "not_required", "unsupported_case")
	created, err := client.Bot.IM.Group.Create(ctx, botim.CreateGroupRequest{
		GroupName: safeMessage("menu-disposable-group", now()), GroupOwner: env.groupOwner,
		MemberList: smokeGroupMembers(env.groupOwner, env.safeMember), RobotList: []int64{env.agentID}, RobotManagers: []int64{env.agentID}, FriendlyLevel: 3, SearchAbility: 0,
	})
	if err != nil {
		states["POST_robot_group_create"] = "failed_" + classify(err)
		diagnostics["POST_robot_group_create"] = platformDiagnosticEvidence(err)
		r.Status, r.Evidence = "failed", smokeRouteEvidence("sdk_public_group_menu_visibility", states, diagnostics)
		return r
	}
	states["POST_robot_group_create"] = "passed"
	robotAdmission := "accepted"
	if containsInt64(created.FailRobotIDs, env.agentID) {
		states["POST_robot_group_create"] = "blocked_robot_not_added"
		robotAdmission = "rejected"
		r.Status = "failed"
	}
	defer func() {
		sleep(env.interval)
		_, cleanupErr := client.Bot.IM.Group.Disband(context.Background(), botim.DisbandGroupRequest{GroupID: created.GroupID, GroupOwner: env.groupOwner})
		if cleanupErr != nil {
			states["POST_robot_group_disband"] = "failed_" + classify(cleanupErr)
			diagnostics["POST_robot_group_disband"] = platformDiagnosticEvidence(cleanupErr)
			r.Status, r.CleanupStatus = "failed", "cleanup_failed_needs_owner_attention"
		} else {
			states["POST_robot_group_disband"] = "passed"
			r.CleanupStatus = "completed"
		}
		r.Evidence = menuVisibilityEvidence(states, diagnostics, robotAdmission)
	}()
	if robotAdmission != "accepted" {
		return r
	}

	sleep(env.interval)
	_, err = client.Bot.IM.Group.UpdateMenuVisible(ctx, botim.UpdateMenuVisibilityRequest{
		GroupID:     created.GroupID,
		CustomMenus: botim.MenuVisibility{OperationType: "show", MainMenuKeys: []string{env.menuMainKey}},
	})
	if err != nil {
		states["POST_robot_group_updateMenuVisible"] = "failed_" + classify(err)
		diagnostics["POST_robot_group_updateMenuVisible"] = platformDiagnosticEvidence(err)
		r.Status = "failed"
		return r
	}
	states["POST_robot_group_updateMenuVisible"] = "passed"
	r.Status = "passed"
	return r
}

// runDisposableMenuAndUserManager is the narrow combined group-management
// proof. It does no route beyond create, menu visibility, setting one distinct
// human member as manager, and one final disband.
func runDisposableMenuAndUserManager(ctx context.Context, client *infoflow.Client, env environment, c smokeCase, now func() time.Time, sleep func(time.Duration)) (r result) {
	states := map[string]string{
		"POST_robot_group_create":            "blocked_not_run",
		"POST_robot_group_updateMenuVisible": "blocked_not_run",
		"POST_im_group_managers_set":         "blocked_not_run",
		"POST_robot_group_disband":           "blocked_not_run",
	}
	diagnostics := make(map[string]map[string]any)
	r = baseResult(c, env.runID, "blocked", "not_required", "unsupported_case")
	created, err := client.Bot.IM.Group.Create(ctx, botim.CreateGroupRequest{
		GroupName: safeMessage("menu-user-manager-group", now()), GroupOwner: env.groupOwner,
		MemberList: smokeGroupMembers(env.groupOwner, env.safeMember), RobotList: []int64{env.agentID}, RobotManagers: []int64{env.agentID}, FriendlyLevel: 3, SearchAbility: 0,
	})
	if err != nil {
		states["POST_robot_group_create"] = "failed_" + classify(err)
		diagnostics["POST_robot_group_create"] = platformDiagnosticEvidence(err)
		r.Status, r.Evidence = "failed", menuAndUserManagerEvidence(states, diagnostics, "unknown")
		return r
	}
	states["POST_robot_group_create"] = "passed"
	robotAdmission := admissionState(created.FailRobotIDs, env.agentID)
	if robotAdmission != "accepted" {
		states["POST_robot_group_create"] = "blocked_robot_not_added"
		r.Status = "failed"
	}
	defer func() {
		sleep(env.interval)
		_, cleanupErr := client.Bot.IM.Group.Disband(context.Background(), botim.DisbandGroupRequest{GroupID: created.GroupID, GroupOwner: env.groupOwner})
		if cleanupErr != nil {
			states["POST_robot_group_disband"] = "failed_" + classify(cleanupErr)
			diagnostics["POST_robot_group_disband"] = platformDiagnosticEvidence(cleanupErr)
			r.Status, r.CleanupStatus = "failed", "cleanup_failed_needs_owner_attention"
		} else {
			states["POST_robot_group_disband"] = "passed"
			r.CleanupStatus = "completed"
		}
		r.Evidence = menuAndUserManagerEvidence(states, diagnostics, robotAdmission)
	}()
	if robotAdmission != "accepted" {
		return r
	}
	// Group creation propagates membership asynchronously. A full second is a
	// deliberate settle delay, not a retry of any platform mutation.
	sleep(time.Second)
	_, err = client.Bot.IM.Group.UpdateMenuVisible(ctx, botim.UpdateMenuVisibilityRequest{GroupID: created.GroupID, CustomMenus: botim.MenuVisibility{OperationType: "show", MainMenuKeys: []string{env.menuMainKey}}})
	if err != nil {
		states["POST_robot_group_updateMenuVisible"] = "failed_" + classify(err)
		diagnostics["POST_robot_group_updateMenuVisible"] = platformDiagnosticEvidence(err)
		r.Status = "failed"
		return r
	}
	states["POST_robot_group_updateMenuVisible"] = "passed"
	sleep(env.interval)
	_, err = client.Bot.IM.Group.SetManagers(ctx, botim.SetManagersRequest{GroupID: created.GroupID, UserEmails: []string{env.safeMember}, RobotAgentIDs: []int64{}})
	if err != nil {
		states["POST_im_group_managers_set"] = "failed_" + classify(err)
		diagnostics["POST_im_group_managers_set"] = platformDiagnosticEvidence(err)
		r.Status = "failed"
		return r
	}
	states["POST_im_group_managers_set"] = "passed"
	r.Status = "passed"
	return r
}

func containsInt64(values []int64, target int64) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func admissionState(ids []int64, agent int64) string {
	if containsInt64(ids, agent) {
		return "rejected"
	}
	return "accepted"
}

func menuVisibilityEvidence(states map[string]string, diagnostics map[string]map[string]any, robotAdmission string) map[string]any {
	evidence := smokeRouteEvidence("sdk_public_group_menu_visibility", states, diagnostics)
	evidence["robot_admission"] = robotAdmission
	return evidence
}

func menuAndUserManagerEvidence(states map[string]string, diagnostics map[string]map[string]any, robotAdmission string) map[string]any {
	evidence := smokeRouteEvidence("sdk_public_group_menu_and_user_manager", states, diagnostics)
	evidence["robot_admission"] = robotAdmission
	evidence["manager_target"] = "configured_distinct_safe_member"
	return evidence
}

func findJSONArray(raw json.RawMessage, keys ...string) ([]any, bool) {
	var root any
	if json.Unmarshal(raw, &root) != nil {
		return nil, false
	}
	wanted := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		wanted[key] = struct{}{}
	}
	var visit func(any) ([]any, bool)
	visit = func(value any) ([]any, bool) {
		switch typed := value.(type) {
		case map[string]any:
			for key, child := range typed {
				if _, ok := wanted[key]; ok {
					array, ok := child.([]any)
					if ok {
						return array, true
					}
				}
			}
			for _, child := range typed {
				if array, ok := visit(child); ok {
					return array, true
				}
			}
		case []any:
			for _, child := range typed {
				if array, ok := visit(child); ok {
					return array, true
				}
			}
		}
		return nil, false
	}
	return visit(root)
}

func sameEmailIdentity(candidate, expected string) bool {
	prefix := func(value string) string {
		value = strings.ToLower(strings.TrimSpace(value))
		if at := strings.IndexByte(value, '@'); at >= 0 {
			value = value[:at]
		}
		return value
	}
	return prefix(candidate) != "" && prefix(candidate) == prefix(expected)
}

func rawMembersContainEmail(raw json.RawMessage, expected string) bool {
	var root any
	if json.Unmarshal(raw, &root) != nil {
		return false
	}
	var visit func(any) bool
	visit = func(value any) bool {
		switch typed := value.(type) {
		case map[string]any:
			for _, key := range []string{"email", "userId", "userEmail"} {
				if candidate, ok := typed[key].(string); ok && sameEmailIdentity(candidate, expected) {
					return true
				}
			}
			for _, child := range typed {
				if visit(child) {
					return true
				}
			}
		case []any:
			for _, child := range typed {
				if visit(child) {
					return true
				}
			}
		}
		return false
	}
	return visit(root)
}

func rawMembersContainAgent(raw json.RawMessage, expected int64) bool {
	var root any
	if json.Unmarshal(raw, &root) != nil {
		return false
	}
	var visit func(any) bool
	visit = func(value any) bool {
		switch typed := value.(type) {
		case map[string]any:
			for _, key := range []string{"agentId", "agentID"} {
				switch candidate := typed[key].(type) {
				case float64:
					if int64(candidate) == expected {
						return true
					}
				case string:
					if parsed, err := strconv.ParseInt(candidate, 10, 64); err == nil && parsed == expected {
						return true
					}
				}
			}
			for _, child := range typed {
				if visit(child) {
					return true
				}
			}
		case []any:
			for _, child := range typed {
				if visit(child) {
					return true
				}
			}
		}
		return false
	}
	return visit(root)
}

func rawGroupInfoContainsAdminAgent(raw json.RawMessage, expected int64) bool {
	var root any
	if json.Unmarshal(raw, &root) != nil {
		return false
	}
	var visit func(any) bool
	visit = func(value any) bool {
		switch typed := value.(type) {
		case map[string]any:
			for key, child := range typed {
				if strings.EqualFold(key, "adminAgentList") && rawAgentListContains(child, expected) {
					return true
				}
				if visit(child) {
					return true
				}
			}
		case []any:
			for _, child := range typed {
				if visit(child) {
					return true
				}
			}
		}
		return false
	}
	return visit(root)
}

func rawAgentListContains(value any, expected int64) bool {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			if strings.EqualFold(key, "agentId") {
				switch candidate := child.(type) {
				case float64:
					if int64(candidate) == expected {
						return true
					}
				case string:
					if parsed, err := strconv.ParseInt(strings.TrimSpace(candidate), 10, 64); err == nil && parsed == expected {
						return true
					}
				}
			}
			if rawAgentListContains(child, expected) {
				return true
			}
		}
	case []any:
		for _, child := range typed {
			if rawAgentListContains(child, expected) {
				return true
			}
		}
	}
	return false
}

func waitForGroupReady(ctx context.Context, client *infoflow.Client, groupID int64, interval time.Duration, sleep func(time.Duration)) (int, error) {
	var err error
	for attempt := 1; attempt <= 3; attempt++ {
		sleep(interval)
		_, err = client.Bot.IM.Group.GetInfo(ctx, botim.GroupIDRequest{GroupID: groupID})
		if err == nil {
			return attempt, nil
		}
	}
	return 3, err
}

func finalDisband(client *infoflow.Client, groupID int64, owner string, interval time.Duration, sleep func(time.Duration)) (int, error) {
	var err error
	for attempt := 1; attempt <= 3; attempt++ {
		sleep(interval)
		_, err = client.Bot.IM.Group.Disband(context.Background(), botim.DisbandGroupRequest{GroupID: groupID, GroupOwner: owner})
		if err == nil {
			return attempt, nil
		}
	}
	return 3, err
}

func mergeEvidence(base, update map[string]any) map[string]any {
	merged := make(map[string]any, len(base)+len(update))
	for key, value := range base {
		merged[key] = value
	}
	for key, value := range update {
		merged[key] = value
	}
	return merged
}

func runManagerSetProbe(ctx context.Context, client *infoflow.Client, env environment, c smokeCase, now func() time.Time, sleep func(time.Duration)) (r result) {
	r = baseResult(c, env.runID, "blocked", "cleanup_not_needed_no_resource_created", "missing_manager_email")
	if env.managerEmail == "" || sameEmailIdentity(env.managerEmail, env.groupOwner) {
		return r
	}
	created, err := client.Bot.IM.Group.Create(ctx, botim.CreateGroupRequest{
		GroupName: safeMessage("manager-set-probe", now()), GroupOwner: env.groupOwner,
		MemberList: []string{env.groupOwner}, FriendlyLevel: 3, SearchAbility: 0,
	})
	if err != nil {
		r.Status, r.Evidence = "failed", failureEvidence("sdk_public_group_create", err)
		return r
	}
	r.CleanupStatus = "pending_final_disband"
	r.Evidence = evidence("sdk_public_im_group_managers_set", "probe_in_progress")
	defer func() {
		attempts, cleanupErr := finalDisband(client, created.GroupID, env.groupOwner, env.interval, sleep)
		if cleanupErr != nil {
			r.Status, r.CleanupStatus, r.Evidence = "failed", "cleanup_failed_needs_owner_attention", failureEvidence("sdk_public_group_final_disband", cleanupErr)
		} else {
			r.CleanupStatus = "completed"
			r.Evidence["final_disband_verified"] = true
		}
		r.Evidence["disband_attempt_count"] = attempts
		r.Evidence["disposable_group_id_persisted"] = false
	}()
	fail := func(method, phase string, callErr error) result {
		r.Status, r.Evidence = "failed", mergeEvidence(r.Evidence, failureEvidence(method, callErr))
		r.Evidence["operation_phase"] = phase
		r.Evidence["classification"] = phase + "_platform_failure"
		return r
	}
	readinessAttempts, err := waitForGroupReady(ctx, client, created.GroupID, env.interval, sleep)
	if err != nil {
		return fail("sdk_public_group_get_info", "readiness", err)
	}
	r.Evidence["readiness_attempts"] = readinessAttempts
	sleep(env.interval)
	added, err := client.Bot.IM.Group.AddMembers(ctx, botim.MembersRequest{GroupID: created.GroupID, MemberList: env.managerEmail})
	if err != nil {
		return fail("sdk_public_group_add_members", "setup_add_member", err)
	}
	failedMembers, observed := findJSONArray(added.RawJSON(), "failMembers", "failList")
	r.Evidence["failed_member_count_observed"] = observed
	if !observed || len(failedMembers) != 0 {
		r.Status = "failed"
		r.Evidence["operation_phase"] = "setup_add_member"
		r.Evidence["classification"] = "member_add_fail_list_not_zero_or_unobserved"
		if observed {
			r.Evidence["failed_member_count"] = len(failedMembers)
		}
		return r
	}
	r.Evidence["failed_member_count"] = 0
	sleep(env.interval)
	members, err := client.Bot.IM.Group.Members(ctx, botim.MemberListRequest{GroupID: created.GroupID})
	if err != nil {
		return fail("sdk_public_group_member_list", "setup_verify_membership", err)
	}
	membershipVerified := rawMembersContainEmail(members.RawJSON(), env.managerEmail)
	r.Evidence["membership_verified"] = membershipVerified
	if !membershipVerified {
		r.Status = "failed"
		r.Evidence["operation_phase"] = "setup_verify_membership"
		r.Evidence["classification"] = "membership_precondition_failed"
		return r
	}
	r.Evidence["manager_email_semantic"] = "full_corporate_email"
	r.Evidence["robot_agent_ids_semantic"] = "explicit_empty"
	r.Evidence["target_request_preconditions_verified"] = true
	sleep(env.interval)
	_, err = client.Bot.IM.Group.SetManagers(ctx, botim.SetManagersRequest{GroupID: created.GroupID, UserEmails: []string{env.managerEmail}, RobotAgentIDs: []int64{}})
	if err != nil {
		return fail("sdk_public_im_group_managers_set", "target", err)
	}
	r.Status = "passed"
	r.Evidence["operation_phase"] = "completed"
	r.Evidence["manager_updated"] = true
	return r
}

func runSecondaryLeaveProbe(ctx context.Context, primary, secondary *infoflow.Client, env environment, c smokeCase, now func() time.Time, sleep func(time.Duration)) (r result) {
	r = baseResult(c, env.runID, "blocked", "cleanup_not_needed_no_resource_created", "missing_distinct_secondary_robot_identity")
	if secondary == nil || env.secondaryAgentID <= 0 || env.secondaryAgentID == env.agentID {
		return r
	}
	created, err := primary.Bot.IM.Group.Create(ctx, botim.CreateGroupRequest{
		GroupName: safeMessage("secondary-leave-probe", now()), GroupOwner: env.groupOwner,
		MemberList: []string{env.groupOwner}, RobotList: []int64{env.secondaryAgentID}, FriendlyLevel: 3, SearchAbility: 0,
	})
	if err != nil {
		r.Status, r.Evidence = "failed", failureEvidence("sdk_public_group_create", err)
		return r
	}
	r.CleanupStatus = "pending_primary_final_disband"
	r.Evidence = evidence("sdk_public_im_group_leave_secondary", "probe_in_progress")
	defer func() {
		attempts, cleanupErr := finalDisband(primary, created.GroupID, env.groupOwner, env.interval, sleep)
		if cleanupErr != nil {
			r.Status, r.CleanupStatus, r.Evidence = "failed", "cleanup_failed_needs_owner_attention", failureEvidence("sdk_public_primary_group_final_disband", cleanupErr)
		} else {
			r.CleanupStatus = "completed"
			r.Evidence["primary_final_disband_verified"] = true
		}
		r.Evidence["disband_attempt_count"] = attempts
		r.Evidence["disposable_group_id_persisted"] = false
	}()
	fail := func(method, phase string, callErr error) result {
		r.Status, r.Evidence = "failed", mergeEvidence(r.Evidence, failureEvidence(method, callErr))
		r.Evidence["operation_phase"] = phase
		r.Evidence["classification"] = phase + "_platform_failure"
		return r
	}
	for _, failedID := range created.FailRobotIDs {
		if failedID == env.secondaryAgentID {
			r.Status = "failed"
			r.Evidence["operation_phase"] = "create_secondary_membership"
			r.Evidence["classification"] = "secondary_robot_admission_rejected"
			return r
		}
	}
	r.Evidence["secondary_admission_verified"] = true
	readinessAttempts, err := waitForGroupReady(ctx, primary, created.GroupID, env.interval, sleep)
	if err != nil {
		return fail("sdk_public_primary_group_get_info", "readiness", err)
	}
	r.Evidence["readiness_attempts"] = readinessAttempts
	sleep(env.interval)
	members, err := primary.Bot.IM.Group.Members(ctx, botim.MemberListRequest{GroupID: created.GroupID})
	if err != nil {
		return fail("sdk_public_primary_group_member_list", "verify_secondary_membership", err)
	}
	secondaryPresent := rawMembersContainAgent(members.RawJSON(), env.secondaryAgentID)
	r.Evidence["secondary_membership_verified"] = secondaryPresent
	if !secondaryPresent {
		r.Status = "failed"
		r.Evidence["operation_phase"] = "verify_secondary_membership"
		r.Evidence["classification"] = "secondary_membership_precondition_failed"
		return r
	}
	r.Evidence["secondary_client_distinct"] = true
	r.Evidence["target_request_preconditions_verified"] = true
	sleep(env.interval)
	_, err = secondary.Bot.IM.Group.Quit(ctx, botim.GroupIDRequest{GroupID: created.GroupID})
	if err != nil {
		return fail("sdk_public_secondary_group_quit", "target", err)
	}
	r.Status = "passed"
	r.Evidence["operation_phase"] = "completed"
	r.Evidence["secondary_robot_quit"] = true
	return r
}

// runIsolatedGroupCase gives every shared manifest case its own disposable
// group lease. It invokes only the setup required by that case and always
// attempts a final disband while the group remains reachable by the robot.
func runIsolatedGroupCase(ctx context.Context, client *infoflow.Client, env environment, c smokeCase, now func() time.Time, sleep func(time.Duration)) (r result) {
	r = baseResult(c, env.runID, "blocked", "cleanup_not_needed_no_resource_created", "missing_input")
	if env.agentID <= 0 {
		return r
	}
	sharedMode := env.sharedGroupMode
	if sharedMode && env.sharedGroupID == 0 && c.CaseID != "im.group.create" {
		r.Evidence = evidence("sdk_public_group_lifecycle_workspace", "missing_shared_group_id")
		return r
	}
	if sharedMode && c.CaseID == "im.group.create" && (env.secondaryAgentID <= 0 || env.secondaryAppKey == "" || env.secondaryAppSecret == "") {
		r.Evidence = evidence("sdk_public_group_lifecycle_workspace", "missing_distinct_secondary_robot_identity")
		return r
	}
	if c.CaseID == "im.group.leave.secondary" && !sharedMode {
		r.Evidence = evidence("sdk_public_im_group_leave_secondary", "missing_secondary_bot_identity")
		return r
	}
	var created botim.CreateGroupResult
	var createRequest botim.CreateGroupRequest
	var err error
	leaseAttempts := 0
	if sharedMode && env.sharedGroupID > 0 {
		created.GroupID = env.sharedGroupID
	} else {
		maxLeaseAttempts := 3
		if sharedMode {
			maxLeaseAttempts = 1
		}
		for leaseAttempts < maxLeaseAttempts {
			leaseAttempts++
			robots := []int64(nil)
			robotManagers := []int64(nil)
			if sharedMode && env.secondaryAgentID > 0 {
				robots = []int64{env.agentID, env.secondaryAgentID}
				robotManagers = []int64{env.agentID}
			}
			createRequest = botim.CreateGroupRequest{
				GroupName: safeMessage("isolated-group-case", now()), GroupOwner: env.groupOwner,
				MemberList: []string{env.groupOwner}, RobotList: robots, RobotManagers: robotManagers,
				FriendlyLevel: 3, SearchAbility: 0,
			}
			created, err = client.Bot.IM.Group.Create(ctx, createRequest)
			if err != nil {
				r.Status, r.Evidence = "failed", failureEvidence("sdk_public_group_create", err)
				return r
			}
			robotRejected := false
			for _, id := range created.FailRobotIDs {
				if id == env.agentID {
					robotRejected = true
					break
				}
			}
			if !robotRejected {
				break
			}
			sleep(env.interval)
			if _, cleanupErr := client.Bot.IM.Group.Disband(context.Background(), botim.DisbandGroupRequest{GroupID: created.GroupID, GroupOwner: env.groupOwner}); cleanupErr != nil {
				r.Status, r.CleanupStatus, r.Evidence = "failed", "cleanup_failed_needs_owner_attention", failureEvidence("sdk_public_group_rejected_lease_disband", cleanupErr)
				return r
			}
			created = botim.CreateGroupResult{}
			sleep(env.interval)
		}
		if created.GroupID <= 0 {
			r.Status, r.CleanupStatus, r.Evidence = "failed", "completed", evidence("sdk_public_group_create", "robot_admission_rejected_after_bounded_retries")
			return r
		}
	}
	leaseOpen := true
	if sharedMode && c.CaseID != "im.group.disband.cleanup" {
		leaseOpen = false
	}
	authEnabled := false
	r.CleanupStatus = "pending_final_disband"
	defer func() {
		if !leaseOpen {
			return
		}
		var restoreErr error
		restoreAttempts := 0
		if authEnabled {
			for restoreAttempts < 3 {
				restoreAttempts++
				sleep(env.interval)
				_, restoreErr = client.Bot.IM.Group.CancelAuth(context.Background(), botim.GroupIDRequest{GroupID: created.GroupID})
				if restoreErr == nil {
					authEnabled = false
					break
				}
			}
		}
		var cleanupErr error
		disbandAttempts := 0
		for disbandAttempts < 3 {
			disbandAttempts++
			sleep(env.interval)
			_, cleanupErr = client.Bot.IM.Group.Disband(context.Background(), botim.DisbandGroupRequest{GroupID: created.GroupID, GroupOwner: env.groupOwner})
			if cleanupErr == nil {
				break
			}
		}
		if cleanupErr != nil {
			r.Status, r.CleanupStatus, r.Evidence = "failed", "cleanup_failed_needs_owner_attention", failureEvidence("sdk_public_group_final_disband", cleanupErr)
			r.Evidence["case_id"] = c.CaseID
			r.Evidence["disposable_group_id_persisted"] = false
			r.Evidence["restore_attempt_count"] = restoreAttempts
			r.Evidence["disband_attempt_count"] = disbandAttempts
			return
		}
		r.CleanupStatus = "completed"
		r.Evidence["final_disband_verified"] = true
		r.Evidence["restore_attempt_count"] = restoreAttempts
		r.Evidence["disband_attempt_count"] = disbandAttempts
		if restoreErr != nil {
			r.Status = "failed"
			r.Evidence["classification"] = "state_restore_failed_but_disband_completed"
		}
	}()
	if sharedMode && c.CaseID == "im.group.create" {
		groupInfo, memberErr := client.Bot.IM.Group.GetInfo(ctx, botim.GroupIDRequest{GroupID: created.GroupID})
		if memberErr != nil {
			writeGroupAdminPreconditionDiagnostic(c, env, created.GroupID, created.FailRobotIDs, created.RawJSON(), createRequest, memberErr)
			leaseOpen = true
			r.Status, r.Evidence = "failed", failureEvidence("sdk_public_group_primary_manager_verify", memberErr)
			return r
		}
		if !rawGroupInfoContainsAdminAgent(groupInfo.RawJSON(), env.agentID) {
			err = errors.New("primary robot administrator verification failed")
			writeGroupAdminPreconditionDiagnostic(c, env, created.GroupID, created.FailRobotIDs, created.RawJSON(), createRequest, err)
			leaseOpen = true
			r.Status, r.Evidence = "failed", failureEvidence("sdk_public_group_primary_manager_verify", err)
			return r
		}
	}

	sleep(env.interval)
	group := botim.GroupIDRequest{GroupID: created.GroupID}
	invoke := func() error {
		switch c.CaseID {
		case "im.group.create":
			return nil
		case "im.group.info.get":
			_, err = client.Bot.IM.Group.GetInfo(ctx, group)
		case "im.group.members.list":
			_, err = client.Bot.IM.Group.Members(ctx, botim.MemberListRequest{GroupID: created.GroupID})
		case "im.group.profile.rename":
			_, err = client.Bot.IM.Group.UpdateName(ctx, botim.UpdateGroupNameRequest{GroupID: created.GroupID, Name: safeMessage("renamed", now())})
		case "im.group.bulletin.update":
			_, err = client.Bot.IM.Group.UpdateBulletin(ctx, botim.UpdateBulletinRequest{GroupID: created.GroupID, Bulletin: "InfoFlow SDK disposable smoke"})
		case "im.group.members.add":
			if env.safeMember == "" || env.safeMember == env.groupOwner {
				return errors.New("distinct safe member is required")
			}
			_, err = client.Bot.IM.Group.AddMembers(ctx, botim.MembersRequest{GroupID: created.GroupID, MemberList: env.safeMember})
		case "im.group.member.remark.update":
			if _, err = client.Bot.IM.Group.AddMembers(ctx, botim.MembersRequest{GroupID: created.GroupID, MemberList: env.safeMember}); err == nil {
				sleep(env.interval)
				_, err = client.Bot.IM.Group.ModifyUserRemark(ctx, botim.ModifyUserRemarkRequest{ToUserID: env.safeMember, GroupID: strconv.FormatInt(created.GroupID, 10), Remark: "SDK smoke"})
			}
		case "im.group.managers.set":
			if env.safeMember == "" || env.safeMember == env.groupOwner {
				return errors.New("distinct safe member is required")
			}
			if _, err = client.Bot.IM.Group.AddMembers(ctx, botim.MembersRequest{GroupID: created.GroupID, MemberList: env.safeMember}); err == nil {
				sleep(env.interval)
				_, err = client.Bot.IM.Group.SetManagers(ctx, botim.SetManagersRequest{GroupID: created.GroupID, UserEmails: []string{env.safeMember}})
			}
		case "im.group.auth.enable":
			_, err = client.Bot.IM.Group.SupportAuth(ctx, group)
			if err == nil {
				authEnabled = true
			}
		case "im.group.auth.disable":
			if _, err = client.Bot.IM.Group.SupportAuth(ctx, group); err == nil {
				authEnabled = true
				sleep(env.interval)
				_, err = client.Bot.IM.Group.CancelAuth(ctx, group)
				if err == nil {
					authEnabled = false
				}
			}
		case "im.group.menu-visibility.set":
			_, err = client.Bot.IM.Group.UpdateMenuVisible(ctx, botim.UpdateMenuVisibilityRequest{GroupID: created.GroupID, CustomMenus: botim.MenuVisibility{OperationType: "show", MainMenuKeys: nonEmptyString(env.menuMainKey)}})
		case "im.group.sidebar.replace":
			_, err = client.Bot.IM.Group.SetSidebar(ctx, botim.SidebarRequest{GroupID: created.GroupID, SidebarLink: "https://example.com/infoflow-sdk-smoke", AutoOpen: botim.Int(0), CustomSidebar: botim.Int(1)})
		case "im.group.tab.create":
			_, err = client.Bot.IM.Group.AddChatTab(ctx, botim.AddChatTabRequest{ChatID: created.GroupID, TabName: "SDK smoke", TabLink: "https://example.com/infoflow-sdk-smoke"})
		case "im.group.members.remove":
			if _, err = client.Bot.IM.Group.AddMembers(ctx, botim.MembersRequest{GroupID: created.GroupID, MemberList: env.safeMember}); err == nil {
				sleep(env.interval)
				_, err = client.Bot.IM.Group.RemoveMembers(ctx, botim.MembersRequest{GroupID: created.GroupID, MemberList: env.safeMember})
			}
		case "im.group.leave.secondary":
			secondary, clientErr := infoflow.NewClient(infoflow.Config{
				AppKey: env.secondaryAppKey, AppSecret: env.secondaryAppSecret,
				HTTPClient: throttledHTTPClient(env.interval),
			})
			if clientErr != nil {
				return clientErr
			}
			members, listErr := client.Bot.IM.Group.Members(ctx, botim.MemberListRequest{GroupID: created.GroupID})
			if listErr != nil {
				return listErr
			}
			if !rawMembersContainAgent(members.RawJSON(), env.agentID) || !rawMembersContainAgent(members.RawJSON(), env.secondaryAgentID) {
				return errors.New("secondary robot membership precondition failed")
			}
			_, err = secondary.Bot.IM.Group.Quit(ctx, botim.GroupIDRequest{GroupID: created.GroupID})
		case "im.group.disband.cleanup":
			_, err = client.Bot.IM.Group.Disband(ctx, botim.DisbandGroupRequest{GroupID: created.GroupID, GroupOwner: env.groupOwner})
			if err == nil {
				leaseOpen = false
				r.CleanupStatus = "completed"
			}
		default:
			return errors.New("unsupported isolated group case")
		}
		return err
	}
	if err := invoke(); err != nil {
		if c.CaseID == "im.group.menu-visibility.set" {
			writeMenuVisibilityDiagnostic(c, env, created.GroupID, "show", nonEmptyString(env.menuMainKey), err)
		} else {
			writeGroupDebugDiagnostic(c, env, created.GroupID, err)
		}
		r.Status, r.Evidence = "failed", failureEvidence("sdk_public_"+strings.ReplaceAll(c.CaseID, ".", "_"), err)
		if sharedMode && c.CaseID != "im.group.disband.cleanup" {
			leaseOpen = true
		}
	} else {
		r.Status, r.Evidence = "passed", evidence("sdk_public_"+strings.ReplaceAll(c.CaseID, ".", "_"), "redacted_success")
	}
	r.Evidence["disposable_group_created"] = true
	r.Evidence["disposable_group_id_persisted"] = false
	r.Evidence["lease_attempt_count"] = leaseAttempts
	r.Evidence["single_case_operation"] = !sharedMode
	if sharedMode && c.CaseID != "im.group.disband.cleanup" && r.Status == "passed" {
		r.CleanupStatus = "pending_shared_group_cleanup"
		r.Handoff = map[string]string{"group_id": strconv.FormatInt(created.GroupID, 10)}
	}
	return r
}

func runGroupRestoreProbe(ctx context.Context, client *infoflow.Client, env environment, c smokeCase, now func() time.Time, sleep func(time.Duration)) (r result) {
	r = baseResult(c, env.runID, "blocked", "cleanup_not_needed_no_resource_created", "missing_input")
	created, err := client.Bot.IM.Group.Create(ctx, botim.CreateGroupRequest{
		GroupName: safeMessage("restore-probe", now()), GroupOwner: env.groupOwner,
		MemberList: []string{env.groupOwner}, FriendlyLevel: 3, SearchAbility: 0,
	})
	if err != nil {
		r.Status, r.Evidence = "failed", failureEvidence("sdk_public_group_create", err)
		return r
	}
	authEnabled := false
	r.CleanupStatus = "pending_restore_and_disband"
	defer func() {
		restoreAttempts := 0
		var restoreErr error
		if authEnabled {
			for restoreAttempts < 3 {
				restoreAttempts++
				sleep(env.interval)
				_, restoreErr = client.Bot.IM.Group.CancelAuth(context.Background(), botim.GroupIDRequest{GroupID: created.GroupID})
				if restoreErr == nil {
					break
				}
			}
		}
		disbandAttempts := 0
		var disbandErr error
		for disbandAttempts < 3 {
			disbandAttempts++
			sleep(env.interval)
			_, disbandErr = client.Bot.IM.Group.Disband(context.Background(), botim.DisbandGroupRequest{GroupID: created.GroupID, GroupOwner: env.groupOwner})
			if disbandErr == nil {
				break
			}
		}
		if disbandErr != nil {
			r.Status, r.CleanupStatus, r.Evidence = "failed", "cleanup_failed_needs_owner_attention", failureEvidence("sdk_public_group_restore_probe_disband", disbandErr)
		} else if restoreErr != nil {
			r.Status, r.CleanupStatus, r.Evidence = "failed", "completed", failureEvidence("sdk_public_group_restore_probe_cancel_auth", restoreErr)
			r.Evidence["classification"] = "state_restore_failed_but_disband_completed"
		} else {
			r.CleanupStatus = "completed"
			r.Evidence["state_restored_before_disband"] = true
			r.Evidence["final_disband_verified"] = true
		}
		r.Evidence["restore_attempt_count"] = restoreAttempts
		r.Evidence["disband_attempt_count"] = disbandAttempts
		r.Evidence["disposable_group_id_persisted"] = false
	}()

	sleep(env.interval)
	if _, err = client.Bot.IM.Group.UpdateBulletin(ctx, botim.UpdateBulletinRequest{GroupID: created.GroupID, Bulletin: "InfoFlow SDK restore probe"}); err != nil {
		r.Status, r.Evidence = "failed", failureEvidence("sdk_public_group_restore_probe_bulletin", err)
		return r
	}
	sleep(env.interval)
	if _, err = client.Bot.IM.Group.SupportAuth(ctx, botim.GroupIDRequest{GroupID: created.GroupID}); err != nil {
		r.Status, r.Evidence = "failed", failureEvidence("sdk_public_group_restore_probe_support_auth", err)
		return r
	}
	authEnabled = true
	r.Status, r.Evidence = "passed", evidence("sdk_public_group_restore_probe", "target_operations_passed")
	r.Evidence["bulletin_updated"] = true
	r.Evidence["auth_enabled"] = true
	return r
}

var fullGroupRoutes = []string{
	"POST_robot_group_create", "POST_robot_group_disband", "POST_robot_group_quit", "POST_robot_group_getGroupInfo",
	"POST_robot_group_memberList", "POST_robot_group_addMembers", "POST_robot_group_removeMembers", "POST_robot_group_updateName",
	"POST_robot_group_updateBulletin", "PUT_im_group_sidebar", "POST_robot_group_addChatTab", "POST_robot_group_updateMenuVisible",
	"POST_robot_group_supportAuth", "POST_robot_group_cancelAuth", "POST_im_group_managers_set", "POST_im_group_modifyUserRemark",
}

// runFullDisposableGroup creates one group, stops at the first route failure,
// and makes one final disband attempt when a group ID exists. All route status
// values are closed and redacted; no identifier leaves this process.
func runFullDisposableGroup(ctx context.Context, client *infoflow.Client, env environment, c smokeCase, now func() time.Time, sleep func(time.Duration)) (r result) {
	states := make(map[string]string, len(fullGroupRoutes))
	diagnostics := make(map[string]map[string]any)
	for _, route := range fullGroupRoutes {
		states[route] = "blocked_not_run"
	}
	states["POST_robot_group_quit"] = "not_applicable_preserves_final_disband"
	r = baseResult(c, env.runID, "blocked", "not_required", "unsupported_case")
	if env.agentID <= 0 {
		states["POST_robot_group_create"] = "blocked_missing_agent_id"
		r.Evidence = fullGroupEvidence(states, diagnostics)
		return r
	}
	created, err := client.Bot.IM.Group.Create(ctx, botim.CreateGroupRequest{
		GroupName: safeMessage("full-disposable-group", now()), GroupOwner: env.groupOwner,
		MemberList: smokeGroupMembers(env.groupOwner, env.safeMember), RobotList: []int64{env.agentID}, RobotManagers: []int64{env.agentID}, FriendlyLevel: 3, SearchAbility: 0,
	})
	if err != nil {
		states["POST_robot_group_create"] = "failed_" + classify(err)
		diagnostics["POST_robot_group_create"] = platformDiagnosticEvidence(err)
		r.Status, r.Evidence = "failed", fullGroupEvidence(states, diagnostics)
		return r
	}
	states["POST_robot_group_create"] = "passed"
	defer func() {
		sleep(env.interval)
		_, cleanupErr := client.Bot.IM.Group.Disband(context.Background(), botim.DisbandGroupRequest{GroupID: created.GroupID, GroupOwner: env.groupOwner})
		if cleanupErr != nil {
			states["POST_robot_group_disband"] = "failed_" + classify(cleanupErr)
			diagnostics["POST_robot_group_disband"] = platformDiagnosticEvidence(cleanupErr)
			r.Status, r.CleanupStatus = "failed", "cleanup_failed_needs_owner_attention"
		} else {
			states["POST_robot_group_disband"] = "passed"
			r.CleanupStatus = "completed"
		}
		r.Evidence = fullGroupEvidence(states, diagnostics)
	}()

	group := botim.GroupIDRequest{GroupID: created.GroupID}
	failed := false
	enabled := env.resumeAfter == ""
	call := func(route string, invoke func() error) {
		if !enabled {
			states[route] = "not_attempted_prior_workflow"
			if route == env.resumeAfter {
				enabled = true
			}
			return
		}
		if failed {
			return
		}
		if err := invoke(); err != nil {
			states[route] = "failed_" + classify(err)
			diagnostics[route] = platformDiagnosticEvidence(err)
			failed = true
			return
		}
		states[route] = "passed"
	}
	call("POST_robot_group_getGroupInfo", func() error { _, err := client.Bot.IM.Group.GetInfo(ctx, group); return err })
	call("POST_robot_group_memberList", func() error {
		_, err := client.Bot.IM.Group.Members(ctx, botim.MemberListRequest{GroupID: created.GroupID})
		return err
	})
	if env.safeMember == "" || env.safeMember == env.groupOwner {
		states["POST_robot_group_addMembers"] = "not_applicable_no_distinct_safe_member"
		states["POST_robot_group_removeMembers"] = "not_applicable_no_distinct_safe_member"
	} else {
		members := botim.MembersRequest{GroupID: created.GroupID, MemberList: env.safeMember}
		// The fixture creates the group with its safe member already present, so
		// remove it once and then add it back to cover both member mutations.
		call("POST_robot_group_removeMembers", func() error { _, err := client.Bot.IM.Group.RemoveMembers(ctx, members); return err })
		call("POST_robot_group_addMembers", func() error { _, err := client.Bot.IM.Group.AddMembers(ctx, members); return err })
	}
	call("POST_robot_group_updateName", func() error {
		_, err := client.Bot.IM.Group.UpdateName(ctx, botim.UpdateGroupNameRequest{GroupID: created.GroupID, Name: safeMessage("renamed", now())})
		return err
	})
	call("POST_robot_group_updateBulletin", func() error {
		_, err := client.Bot.IM.Group.UpdateBulletin(ctx, botim.UpdateBulletinRequest{GroupID: created.GroupID, Bulletin: "InfoFlow SDK disposable smoke"})
		return err
	})
	call("PUT_im_group_sidebar", func() error {
		_, err := client.Bot.IM.Group.SetSidebar(ctx, botim.SidebarRequest{GroupID: created.GroupID, SidebarLink: "https://example.com/infoflow-sdk-smoke", AutoOpen: botim.Int(0), CustomSidebar: botim.Int(1)})
		return err
	})
	call("POST_robot_group_addChatTab", func() error {
		_, err := client.Bot.IM.Group.AddChatTab(ctx, botim.AddChatTabRequest{ChatID: created.GroupID, TabName: "SDK smoke", TabLink: "https://example.com/infoflow-sdk-smoke"})
		return err
	})
	call("POST_robot_group_updateMenuVisible", func() error {
		_, err := client.Bot.IM.Group.UpdateMenuVisible(ctx, botim.UpdateMenuVisibilityRequest{GroupID: created.GroupID, CustomMenus: botim.MenuVisibility{OperationType: "show", MainMenuKeys: nonEmptyString(env.menuMainKey)}})
		return err
	})
	call("POST_robot_group_supportAuth", func() error { _, err := client.Bot.IM.Group.SupportAuth(ctx, group); return err })
	call("POST_robot_group_cancelAuth", func() error { _, err := client.Bot.IM.Group.CancelAuth(ctx, group); return err })
	call("POST_im_group_managers_set", func() error {
		_, err := client.Bot.IM.Group.SetManagers(ctx, botim.SetManagersRequest{GroupID: created.GroupID, RobotAgentIDs: []int64{env.agentID}})
		return err
	})
	call("POST_im_group_modifyUserRemark", func() error {
		_, err := client.Bot.IM.Group.ModifyUserRemark(ctx, botim.ModifyUserRemarkRequest{ToUserID: env.groupOwner, GroupID: strconv.FormatInt(created.GroupID, 10), Remark: "SDK smoke"})
		return err
	})
	if failed {
		for _, route := range fullGroupRoutes {
			if states[route] == "blocked_not_run" {
				states[route] = "blocked_prior_route_failure"
			}
		}
		r.Status = "failed"
	} else {
		r.Status = "passed"
	}
	return r
}

func nonEmptyString(value string) []string {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return []string{value}
}

// fullGroupEvidence preserves a closed status matrix and attaches diagnostics
// only to a route that actually failed. Diagnostics contain precisely the four
// safe fields approved for real-service smoke; raw response bytes, targets and
// request bodies never leave the adapter process.
func fullGroupEvidence(states map[string]string, diagnostics map[string]map[string]any) map[string]any {
	return smokeRouteEvidence("sdk_public_group_lifecycle_workspace", states, diagnostics)
}

func smokeRouteEvidence(method string, states map[string]string, diagnostics map[string]map[string]any) map[string]any {
	return routeEvidence(method, states, diagnostics)
}

func routeEvidence(method string, states map[string]string, diagnostics map[string]map[string]any) map[string]any {
	routes := make(map[string]map[string]any, len(fullGroupRoutes))
	for route, status := range states {
		entry := map[string]any{"status": status}
		if diagnostic, ok := diagnostics[route]; ok {
			entry["diagnostics"] = diagnostic
		}
		routes[route] = entry
	}
	return map[string]any{"method": method, "route_matrix": routes, "sensitive_values_redacted": true}
}

func groupEvidence(operations map[string]string) map[string]any {
	return map[string]any{"method": "sdk_public_group_lifecycle_workspace", "operations": operations, "sensitive_values_redacted": true}
}

func cleanupFor(caseID string) string {
	switch caseID {
	case "robot.shortcut_commands.set.noop", "robot.shortcut_commands.append.restore", "robot.menu.update.restore":
		return "manual_owner_cleanup_required"
	default:
		return "not_required"
	}
}

func webhookFixtureInputs(env environment) (string, string, string, error) {
	callbackURL := strings.TrimSpace(env.generatedCallbackURL)
	token := strings.TrimSpace(env.generatedCallbackToken)
	aesKey := strings.TrimSpace(env.generatedCallbackAESKey)
	if callbackURL == "" || token == "" || aesKey == "" {
		return "", "", "", errors.New("missing_generated_webhook_material")
	}
	return callbackURL, token, aesKey, nil
}

func webhookReceiverAESKey(runnerAESKey string) string {
	digest := sha256.Sum256([]byte("infoflow-go-smoke-webhook-receiver\x00" + runnerAESKey))
	return base64.RawURLEncoding.EncodeToString(digest[:aes.BlockSize])
}

func webhookFixtureEvidence(method, classification, callbackURL, token, aesKey string) map[string]any {
	evidence := map[string]any{
		"method":                    method,
		"classification":            classification,
		"callback_target_generated": callbackURL != "",
		"callback_url_source":       "runner_injected",
		"callback_token_source":     "runner_injected",
		"callback_aes_key_source":   "runner_injected",
		"callback_url_present":      callbackURL != "",
		"callback_token_present":    token != "",
		"callback_aes_key_present":  aesKey != "",
		"credentials_persisted":     false,
		"sensitive_values_redacted": true,
	}
	if token != "" {
		evidence["callback_token_length"] = len(token)
	}
	if aesKey != "" {
		evidence["callback_aes_key_length"] = len(aesKey)
	}
	return evidence
}

func runWebhookCallbackRegistrationCase(ctx context.Context, client *infoflow.Client, env environment, c smokeCase) (r result) {
	r = baseResult(c, env.runID, "blocked", "not_required", "missing_input")
	callbackURL, token, aesKey, fixtureErr := webhookFixtureInputs(env)
	if fixtureErr != nil {
		r.Evidence = webhookFixtureEvidence("sdk_public_webhook_register", fixtureErr.Error(), callbackURL, token, aesKey)
		return r
	}
	_, callErr := client.Bot.Webhook.Register(ctx, webhook.Registration{
		CallbackURL: callbackURL, Token: token, EncodingAESKey: aesKey,
	})
	r.Evidence = webhookFixtureEvidence("sdk_public_webhook_register", "callback_registered_process_only", callbackURL, token, aesKey)
	if callErr != nil {
		r.Status, r.Evidence = "failed", mergeEvidence(r.Evidence, failureEvidence("sdk_public_webhook_register", callErr))
		return r
	}
	r.Status, r.CleanupStatus = "passed", "not_required"
	r.Evidence["cleanup_required"] = false
	return r
}

func newWebhookFixtureReceiver(token, aesKey string, now func() time.Time, dispatcher *events.Dispatcher) (*webhook.Receiver, error) {
	return webhook.NewReceiver(webhook.Options{
		Dispatcher: dispatcher, CheckToken: token, EncodingAESKey: aesKey, Now: now,
	})
}

func runWebhookChallengeCase(ctx context.Context, env environment, c smokeCase, now func() time.Time) (r result) {
	r = baseResult(c, env.runID, "blocked", "not_required", "missing_input")
	callbackURL, token, aesKey, fixtureErr := webhookFixtureInputs(env)
	if fixtureErr != nil {
		r.Evidence = webhookFixtureEvidence("sdk_public_webhook_receiver", fixtureErr.Error(), callbackURL, token, aesKey)
		return r
	}
	dispatcher := events.NewDispatcher(events.Options{})
	receiver, receiverErr := newWebhookFixtureReceiver(token, webhookReceiverAESKey(aesKey), now, dispatcher)
	if receiverErr != nil {
		r.Status, r.Evidence = "failed", webhookFixtureEvidence("sdk_public_webhook_receiver", "receiver_construction_failed", callbackURL, token, aesKey)
		return r
	}
	timestamp := strconv.FormatInt(now().Unix(), 10)
	randomNonce := "sdk-smoke-webhook-nonce"
	digest := md5.Sum([]byte(randomNonce + timestamp + token))
	challenge := "sdk-smoke-webhook-challenge"
	request := webhook.Request{
		Method:  http.MethodPost,
		Headers: http.Header{"Content-Type": []string{"application/x-www-form-urlencoded; charset=utf-8"}},
		Body: []byte(url.Values{
			"echostr":   []string{challenge},
			"signature": []string{hex.EncodeToString(digest[:])},
			"timestamp": []string{timestamp},
			"rn":        []string{randomNonce},
		}.Encode()),
	}
	response := receiver.Handle(ctx, request)
	r.Evidence = webhookFixtureEvidence("sdk_public_webhook_receiver", "challenge_handled", callbackURL, token, aesKey)
	r.Evidence["challenge_handled"] = response.Status == http.StatusOK && response.Body == challenge
	r.Evidence["challenge_status"] = response.Status
	r.Evidence["challenge_response_valid"] = response.Status == http.StatusOK && response.Body == challenge
	r.Evidence["response_body_redacted"] = true
	if !r.Evidence["challenge_handled"].(bool) {
		r.Status = "failed"
		return r
	}
	r.Status = "passed"
	return r
}

func runWebhookEncryptedEventCase(ctx context.Context, env environment, c smokeCase, now func() time.Time) (r result) {
	r = baseResult(c, env.runID, "blocked", "not_required", "missing_input")
	callbackURL, token, aesKey, fixtureErr := webhookFixtureInputs(env)
	if fixtureErr != nil {
		r.Evidence = webhookFixtureEvidence("sdk_public_webhook_receiver", fixtureErr.Error(), callbackURL, token, aesKey)
		return r
	}
	dispatcher := events.NewDispatcher(events.Options{})
	eventCount := 0
	if err := dispatcher.On("private.text", func(context.Context, events.Event) error {
		eventCount++
		return nil
	}); err != nil {
		r.Status, r.Evidence = "failed", webhookFixtureEvidence("sdk_public_webhook_receiver", "fixture_handler_registration_failed", callbackURL, token, aesKey)
		return r
	}
	receiverAESKey := webhookReceiverAESKey(aesKey)
	receiver, receiverErr := newWebhookFixtureReceiver(token, receiverAESKey, now, dispatcher)
	if receiverErr != nil {
		r.Status, r.Evidence = "failed", webhookFixtureEvidence("sdk_public_webhook_receiver", "receiver_construction_failed", callbackURL, token, aesKey)
		return r
	}
	payload := []byte(`{"MsgType":"text","MsgId":"sdk-smoke-webhook-event","Content":"process-local fixture"}`)
	encrypted, encryptErr := encryptWebhookFixture(receiverAESKey, payload)
	if encryptErr != nil {
		r.Status, r.Evidence = "failed", webhookFixtureEvidence("sdk_public_webhook_receiver", "fixture_encryption_failed", callbackURL, token, aesKey)
		return r
	}
	messageJSON, _ := json.Marshal(map[string]string{"Encrypt": encrypted})
	request := webhook.Request{
		Method:  http.MethodPost,
		Headers: http.Header{"Content-Type": []string{"application/x-www-form-urlencoded; charset=utf-8"}},
		Body:    []byte(url.Values{"messageJson": []string{string(messageJSON)}}.Encode()),
	}
	response := receiver.Handle(ctx, request)
	r.Evidence = webhookFixtureEvidence("sdk_public_webhook_receiver", "encrypted_event_handled", callbackURL, token, aesKey)
	r.Evidence["encrypted_event_handled"] = response.Status == http.StatusOK && eventCount == 1
	r.Evidence["encrypted_event_status"] = response.Status
	r.Evidence["event_count"] = eventCount
	r.Evidence["event_types"] = []string{"private.text"}
	r.Evidence["event_payload_redacted"] = true
	r.Evidence["receiver_aes_key_source"] = "derived_in_memory_from_runner_input"
	if !r.Evidence["encrypted_event_handled"].(bool) {
		r.Status = "failed"
		return r
	}
	r.Status = "passed"
	return r
}

func encryptWebhookFixture(encodedKey string, plaintext []byte) (string, error) {
	key, err := base64.RawURLEncoding.DecodeString(encodedKey)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	padding := block.BlockSize() - len(plaintext)%block.BlockSize()
	padded := append(append([]byte(nil), plaintext...), bytes.Repeat([]byte{byte(padding)}, padding)...)
	ciphertext := make([]byte, len(padded))
	for offset := 0; offset < len(padded); offset += block.BlockSize() {
		block.Encrypt(ciphertext[offset:offset+block.BlockSize()], padded[offset:offset+block.BlockSize()])
	}
	return base64.RawURLEncoding.EncodeToString(ciphertext), nil
}

func disconnectWebSocketSession(session *infows.Session) error {
	if session == nil {
		return nil
	}
	cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return session.Disconnect(cleanupCtx)
}

// runWebSocketReconnectCase uses only SDK-controlled disconnects. Each
// session is closed in its own finally path, including when Connect fails.
func runWebSocketReconnectCase(ctx context.Context, client *infoflow.Client, env environment, c smokeCase, sleep func(time.Duration)) (r result) {
	r = baseResult(c, env.runID, "blocked", "not_required", "missing_input")
	connectAttempts := 0
	disconnectAttempts := 0
	firstConnected := false
	secondConnected := false
	disabled := false
	var firstCleanupErr error
	var secondCleanupErr error
	first, firstErr := client.Bot.WebSocket.NewSession(infows.SessionOptions{AutoRegister: &disabled})
	if firstErr == nil {
		connectAttempts++
		firstErr = first.Connect(ctx)
		firstConnected = firstErr == nil
	}
	if first != nil {
		disconnectAttempts++
		firstCleanupErr = disconnectWebSocketSession(first)
		if firstErr == nil && firstCleanupErr != nil {
			firstErr = firstCleanupErr
		}
	}

	var second *infows.Session
	var secondErr error
	if firstErr == nil {
		sleep(env.interval)
		second, secondErr = client.Bot.WebSocket.NewSession(infows.SessionOptions{AutoRegister: &disabled})
		if secondErr == nil {
			connectAttempts++
			secondErr = second.Connect(ctx)
			secondConnected = secondErr == nil
		}
	}
	if second != nil {
		disconnectAttempts++
		secondCleanupErr = disconnectWebSocketSession(second)
		if secondErr == nil && secondCleanupErr != nil {
			secondErr = secondCleanupErr
		}
	}

	cleanupCompleted := firstCleanupErr == nil && secondCleanupErr == nil
	if firstErr != nil {
		r.Status, r.Evidence = "failed", failureEvidence("sdk_public_websocket_reconnect_first_connect", firstErr)
	} else if secondErr != nil {
		r.Status, r.Evidence = "failed", failureEvidence("sdk_public_websocket_reconnect_second_connect", secondErr)
	} else {
		r.Status, r.Evidence = "passed", evidence("sdk_public_websocket_reconnect", "connect_disconnect_reconnect_disconnect_completed")
	}
	r.Evidence["connect_attempts"] = connectAttempts
	r.Evidence["disconnect_attempts"] = disconnectAttempts
	r.Evidence["first_connected"] = firstConnected
	r.Evidence["second_connected"] = secondConnected
	r.Evidence["endpoint_details_persisted"] = false
	r.Evidence["cleanup_proof"] = "all_created_sessions_disconnected"
	if cleanupCompleted {
		r.CleanupStatus = "completed"
	} else {
		r.CleanupStatus = "cleanup_failed_needs_owner_attention"
		r.Evidence["cleanup_proof"] = "session_disconnect_failed"
	}
	return r
}

// runWebSocketEventReceiveCase uses the shared safe group as an explicit
// trigger target. The WebSocket app is kept separate from the primary app so
// the adapter follows the unified smoke.env contract when the two differ.
func runWebSocketEventReceiveCase(ctx context.Context, client *infoflow.Client, env environment, c smokeCase) (r result) {
	r = baseResult(c, env.runID, "blocked", "not_required", "missing_input")
	if env.groupID <= 0 {
		r.Evidence = evidence("sdk_public_websocket_event_receive_and_ack", "missing_trigger_group")
		return r
	}
	wsClient, err := infoflow.NewClient(infoflow.Config{
		AppKey: env.wsAppKey, AppSecret: env.wsAppSecret,
		HTTPClient: throttledHTTPClient(env.interval),
	})
	if err != nil {
		r.Status, r.Evidence = "failed", failureEvidence("sdk_public_websocket_event_receive_and_ack", err)
		return r
	}

	eventCount := 0
	eventCh := make(chan events.Event, 8)
	handler := func(_ context.Context, event events.Event) error {
		eventCount++
		select {
		case eventCh <- event:
		default:
		}
		return nil
	}
	if err := wsClient.Bot.Events.On("group.*", handler); err != nil {
		r.Status, r.Evidence = "failed", failureEvidence("sdk_public_websocket_event_listener", err)
		return r
	}
	defer wsClient.Bot.Events.Off("group.*", handler)

	enabled := true
	session, err := wsClient.Bot.WebSocket.NewSession(infows.SessionOptions{AutoRegister: &enabled, AutoRegisterDelay: 10 * time.Millisecond})
	if err != nil {
		r.Status, r.Evidence = "failed", failureEvidence("sdk_public_websocket_event_session", err)
		return r
	}
	cleanupErr := error(nil)
	defer func() {
		cleanupErr = disconnectWebSocketSession(session)
		if cleanupErr == nil {
			r.CleanupStatus = "completed"
			r.Evidence["cleanup_method"] = "session_disconnect"
			r.Evidence["cleanup_proof"] = "created_session_disconnected"
		} else {
			r.CleanupStatus = "cleanup_failed_needs_owner_attention"
			r.Evidence["cleanup_method"] = "session_disconnect"
			r.Evidence["cleanup_proof"] = "session_disconnect_failed"
		}
	}()

	if err := session.Connect(ctx); err != nil {
		r.Status, r.Evidence = "failed", failureEvidence("sdk_public_websocket_event_connect", err)
		return r
	}
	if err := waitRegistrationBounded(ctx, session, 30*time.Second); err != nil {
		r.Status, r.Evidence = "blocked", evidence("sdk_public_websocket_event_receive_and_ack", "callback_registration_settle_timeout")
		return r
	}
	if err := waitWebSocketRegistrationSettle(ctx); err != nil {
		r.Status, r.Evidence = "blocked", evidence("sdk_public_websocket_event_receive_and_ack", "callback_registration_settle_timeout")
		return r
	}
	triggerAccepted, err := sendWebSocketTrigger(ctx, client, env)
	if err != nil {
		r.Status, r.Evidence = "failed", failureEvidence("sdk_public_websocket_event_trigger", err)
		return r
	}

	waitCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	select {
	case <-eventCh:
		r.Status = "passed"
		r.Evidence = evidence("sdk_public_websocket_event_receive_and_ack", "event_received_and_auto_acknowledged")
		r.Evidence["event_count"] = eventCount
		r.Evidence["ack_mode"] = "sdk_auto_ack"
		r.Evidence["trigger_target_configured"] = true
		r.Evidence["trigger_accepted"] = triggerAccepted
	case <-waitCtx.Done():
		r.Status = "blocked"
		r.Evidence = evidence("sdk_public_websocket_event_receive_and_ack", "event_not_observed")
		r.Evidence["event_count"] = eventCount
		r.Evidence["trigger_target_configured"] = true
		r.Evidence["trigger_accepted"] = triggerAccepted
	}
	return r
}

func waitWebSocketRegistrationSettle(ctx context.Context) error {
	timer := time.NewTimer(500 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func sendWebSocketTrigger(ctx context.Context, client *infoflow.Client, env environment) (bool, error) {
	text := safeMessage("websocket-event", time.Now())
	body := []botim.GroupBody{{Type: "TEXT", Content: text}}
	if !websocketTriggerOmitsAt(env.wsTriggerMode) {
		if env.wsAppID <= 0 {
			return false, errors.New("websocket trigger app id is required when trigger mode includes at")
		}
		body = append(body, botim.GroupBody{Type: "AT", AtAgentIDs: []int64{env.wsAppID}})
	}
	result, err := client.Bot.IM.Message.SendGroupMessage(ctx, botim.SendGroupMessageRequest{
		GroupID: env.groupID,
		Type:    "TEXT",
		Body:    body,
	})
	return err == nil && result.MessageID > 0, err
}

func websocketTriggerOmitsAt(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "self_group_message_no_at", "group_message_no_at", "no_at":
		return true
	default:
		return false
	}
}

func generatedCallbackFixture(runID string) (string, string, error) {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return "", "", errors.New("missing_generated_callback_fixture")
	}
	hash := sha256.Sum256([]byte(runID))
	value := fmt.Sprintf("%x", hash[:])
	return "https://smoke.invalid/callback/" + value[:32], value[:32], nil
}

func runGeneratedCallbackUpdateCase(ctx context.Context, client *infoflow.Client, env environment, c smokeCase) (r result) {
	r = baseResult(c, env.runID, "blocked", "not_required", "missing_input")
	callbackURL, token := env.generatedCallbackURL, env.generatedCallbackToken
	urlSource, tokenSource := "runner_injected", "runner_injected"
	defer func() {
		if r.Evidence == nil {
			r.Evidence = map[string]any{}
		}
		r.Evidence["cleanup_required"] = false
		r.Evidence["callback_url_present"] = callbackURL != ""
		r.Evidence["callback_token_present"] = token != ""
		r.Evidence["callback_url_source"] = urlSource
		r.Evidence["callback_token_source"] = tokenSource
		r.Evidence["callback_aes_key_present"] = env.generatedCallbackAESKey != ""
		if token != "" {
			r.Evidence["callback_token_length"] = len(token)
		}
	}()
	if callbackURL == "" || token == "" {
		fallbackURL, fallbackToken, fallbackErr := generatedCallbackFixture(env.runID)
		if fallbackErr != nil {
			r.Evidence = evidence("sdk_public_robot_callback_update", fallbackErr.Error())
			return r
		}
		if callbackURL == "" {
			callbackURL, urlSource = fallbackURL, "generated_fallback"
		}
		if token == "" {
			token, tokenSource = fallbackToken, "generated_fallback"
		}
	}
	_, err := client.Bot.Robot.UpdateCallbackURL(ctx, botrobot.CallbackUpdateRequest{
		CallbackURL: callbackURL, Token: token, EncodingAESKey: env.generatedCallbackAESKey, ReceiveMsgState: 1,
	})
	if err != nil {
		r.Status, r.Evidence = "failed", failureEvidence("sdk_public_robot_callback_update", err)
		return r
	}
	r.Status, r.Evidence = "passed", evidence("sdk_public_robot_callback_update", "generated_callback_update_sent")
	return r
}

func menuSnapshotEvidence(method string, menus []botrobot.MenuItem, classification string) map[string]any {
	encoded, _ := json.Marshal(menus)
	hash := sha256.Sum256(encoded)
	return map[string]any{
		"method":                    method,
		"classification":            classification,
		"menu_count":                len(menus),
		"menu_snapshot_sha256":      fmt.Sprintf("%x", hash),
		"menu_content_persisted":    false,
		"sensitive_values_redacted": true,
	}
}

func runRobotMenuUpdateRestoreCase(ctx context.Context, client *infoflow.Client, env environment, c smokeCase, sleep func(time.Duration)) (r result) {
	r = baseResult(c, env.runID, "blocked", cleanupFor(c.CaseID), "missing_input")
	interval := env.interval
	if interval < robotMenuMinimumInterval {
		interval = robotMenuMinimumInterval
	}
	defer func() {
		if r.Evidence == nil {
			r.Evidence = map[string]any{}
		}
		r.Evidence["request_interval_seconds"] = interval.Seconds()
		r.Evidence["request_interval_enforced"] = true
	}()
	replacement, source, fixtureErr := robotMenuReplacement(env)
	if fixtureErr != nil {
		r.CleanupStatus = "not_required"
		r.Evidence = evidence("sdk_public_robot_menu_update_restore", fixtureErr.Error())
		return r
	}

	snapshotResult, err := client.Bot.IM.Menu.Get(ctx)
	if err != nil {
		r.CleanupStatus, r.Evidence = "not_required", failureEvidence("sdk_public_robot_menu_snapshot", err)
		return r
	}
	if len(snapshotResult.Menus) == 0 {
		r.CleanupStatus, r.Evidence = "not_required", evidence("sdk_public_robot_menu_update_restore", "empty_current_menu_cannot_restore")
		return r
	}
	sleep(interval)
	_, updateErr := client.Bot.IM.Menu.Update(ctx, replacement)
	sleep(interval)
	_, restoreErr := client.Bot.IM.Menu.Update(ctx, snapshotResult.Menus)
	if restoreErr != nil {
		r.Status, r.CleanupStatus, r.Evidence = "failed", "cleanup_failed_needs_owner_attention", failureEvidence("sdk_public_robot_menu_restore", restoreErr)
		r.Evidence["update_attempted"] = true
		return r
	}
	if updateErr != nil {
		r.Status, r.CleanupStatus, r.Evidence = "failed", "completed", failureEvidence("sdk_public_robot_menu_update", updateErr)
		r.Evidence["restore_status"] = "completed"
		return r
	}
	r.Status, r.CleanupStatus, r.Evidence = "passed", "completed", menuSnapshotEvidence("sdk_public_robot_menu_update_restore", snapshotResult.Menus, "temporary_update_restored")
	r.Evidence["restore_status"] = "completed"
	r.Evidence["replacement_source"] = source
	return r
}

func robotMenuReplacement(env environment) ([]botrobot.MenuItem, string, error) {
	if strings.TrimSpace(env.restoreMenuJSON) != "" {
		var replacement []botrobot.MenuItem
		if err := json.Unmarshal([]byte(env.restoreMenuJSON), &replacement); err != nil {
			return nil, "", errors.New("restore_safe_menu_configuration_invalid")
		}
		if len(replacement) == 0 {
			return nil, "", errors.New("restore_safe_menu_configuration_empty")
		}
		return replacement, "explicit_override", nil
	}
	runID := strings.TrimSpace(env.runID)
	if runID == "" {
		return nil, "", errors.New("missing_safe_menu_fixture")
	}
	hash := sha256.Sum256([]byte(runID))
	eventKey := "codex-smoke-" + fmt.Sprintf("%x", hash[:4])
	return []botrobot.MenuItem{{Name: "smoke", Action: &botrobot.MenuAction{DataType: "push", EventKey: eventKey}}}, "derived_from_run_id", nil
}

func positiveID(value string) int64 {
	id, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

func agentID(getenv func(string) string) int64 { return positiveID(getenv("INFOFLOW_AGENT_ID")) }

func safeMessage(kind string, now time.Time) string {
	return "InfoFlow Go SDK safe-online " + kind + " smoke " + strconv.FormatInt(now.UnixMilli(), 10)
}

func shortcutCommandName(now time.Time) string {
	return "codex-smoke-" + strconv.FormatInt(now.UnixMilli(), 10)
}

func shortcutCommandSnapshot(raw json.RawMessage) ([]botrobot.ShortcutCommandGroup, error) {
	current := raw
	for depth := 0; depth < 3; depth++ {
		var node map[string]json.RawMessage
		if err := json.Unmarshal(current, &node); err != nil {
			return nil, errors.New("shortcut snapshot response is malformed")
		}
		if encoded, ok := node["all_commands"]; ok {
			var commands []botrobot.ShortcutCommandGroup
			if err := json.Unmarshal(encoded, &commands); err != nil || commands == nil {
				return nil, errors.New("shortcut snapshot commands are malformed")
			}
			return commands, nil
		}
		next, ok := node["data"]
		if !ok {
			break
		}
		current = next
	}
	return nil, errors.New("shortcut snapshot commands are absent")
}

func shortcutSnapshotEvidence(method string, commands []botrobot.ShortcutCommandGroup, classification string) map[string]any {
	commandCount := 0
	for _, group := range commands {
		commandCount += len(group.Commands)
	}
	return map[string]any{
		"method":                     method,
		"classification":             classification,
		"snapshot_group_count":       len(commands),
		"snapshot_command_count":     commandCount,
		"snapshot_content_persisted": false,
		"sensitive_values_redacted":  true,
	}
}

func runShortcutCommandsCase(ctx context.Context, client *infoflow.Client, env environment, c smokeCase, now func() time.Time, sleep func(time.Duration)) result {
	r := baseResult(c, env.runID, "blocked", cleanupFor(c.CaseID), "missing_input")
	snapshotResult, err := client.Bot.Robot.GetShortcutCommands(ctx)
	if err != nil {
		r.Status, r.CleanupStatus, r.Evidence = "failed", "not_needed_no_mutation", failureEvidence("sdk_public_shortcut_commands_snapshot", err)
		return r
	}
	snapshot, err := shortcutCommandSnapshot(snapshotResult.RawJSON())
	if err != nil {
		r.Status, r.CleanupStatus, r.Evidence = "failed", "not_needed_no_mutation", failureEvidence("sdk_public_shortcut_commands_snapshot", err)
		return r
	}
	evidence := shortcutSnapshotEvidence("sdk_public_shortcut_commands_workflow", snapshot, "snapshot_memory_only")
	sleep(env.interval)
	if c.CaseID == "robot.shortcut_commands.set.noop" {
		_, err = client.Bot.Robot.SetShortcutCommands(ctx, snapshot)
		if err != nil {
			r.Status, r.CleanupStatus, r.Evidence = "failed", "completed", failureEvidence("sdk_public_shortcut_commands_set_noop", err)
			r.Evidence["snapshot_content_persisted"] = false
			return r
		}
		evidence["classification"] = "noop_snapshot_reapplied"
		evidence["restore_status"] = "not_needed_no_change"
		r.Status, r.CleanupStatus, r.Evidence = "passed", "completed", evidence
		return r
	}

	temporary := []botrobot.ShortcutCommandGroup{{Type: 4, Commands: []botrobot.ShortcutCommand{{Name: shortcutCommandName(now()), Description: "InfoFlow SDK temporary smoke command"}}}}
	_, appendErr := client.Bot.Robot.AppendShortcutCommands(ctx, temporary)
	sleep(env.interval)
	_, restoreErr := client.Bot.Robot.SetShortcutCommands(ctx, snapshot)
	if restoreErr != nil {
		r.Status, r.CleanupStatus, r.Evidence = "failed", "cleanup_failed_needs_owner_attention", failureEvidence("sdk_public_shortcut_commands_restore", restoreErr)
		r.Evidence["snapshot_content_persisted"] = false
		return r
	}
	if appendErr != nil {
		r.Status, r.CleanupStatus, r.Evidence = "failed", "completed", failureEvidence("sdk_public_shortcut_commands_append", appendErr)
		r.Evidence["restore_status"] = "completed"
		return r
	}
	evidence["classification"] = "temporary_append_restored"
	evidence["restore_status"] = "completed"
	r.Status, r.CleanupStatus, r.Evidence = "passed", "completed", evidence
	return r
}

func streamingContents() map[string]any {
	text := func(value string) map[string]string { return map[string]string{"type": "text", "content": value} }
	return map[string]any{
		"card_init": text("1"), "answer_summary": text("safe-online smoke"), "ai_markdown": text(""),
		"status_info": text("safe-online smoke"), "thinking_aio": text(""), "think_star_img": text("ast/think_star_static.png"),
		"think_status_img": text("ast/thinking_yes.png"), "think_status_color": text("#5C6473"), "think_status_text": text("safe-online smoke"),
		"think_arrow_img": text("ast/arrow_down.png"), "think_layout_install": text("1"), "status_info_1_install": text("0"),
		"flex_item_status_info_1_install": text("0"), "dc_print_end": text("1"),
	}
}

func streamingCreatePayload(env environment, group bool, now time.Time) json.RawMessage {
	clientID := now.UnixMilli()
	receiverID, receiverType := any(env.userID), "user"
	if group {
		receiverID, receiverType = strconv.FormatInt(env.groupID, 10), "group"
	}
	payload, _ := json.Marshal(map[string]any{
		"contents": streamingContents(), "meta": map[string]any{"client_msg_id": clientID, "client_send_time": now.UnixMilli(), "interactivity_expire": 7776000, "interactivity_mode": "normal", "modify_expire": 7776000, "offline_notify_txt": "safe-online smoke", "template": map[string]any{"name": "streaming_render", "version": 30}},
		"type": 1, "content_id": strconv.FormatInt(clientID, 10), "receiver_id": receiverID, "receiver_type": receiverType, "scene": "IM-server", "user_msg": false,
	})
	return payload
}

func runStreamingCardCase(ctx context.Context, client *infoflow.Client, env environment, c smokeCase, now func() time.Time, sleep func(time.Duration)) result {
	r := baseResult(c, env.runID, "blocked", "not_required", "missing_input")
	group := strings.HasSuffix(c.CaseID, ".group")
	update := strings.Contains(c.CaseID, ".update.")
	created, err := client.Bot.IM.Message.CreateStreamingCard(ctx, streamingCreatePayload(env, group, now()))
	if err != nil {
		r.Status, r.Evidence = "failed", failureEvidence("sdk_public_streaming_card_create", err)
		return r
	}
	modifyToken, err := streamingModifyToken(created)
	if err != nil {
		r.Status, r.Evidence = "failed", failureEvidence("sdk_public_streaming_card_create", err)
		return r
	}
	targetType := "user"
	if group {
		targetType = "group"
	}
	if !update {
		r.Status, r.Evidence = "passed", evidence("sdk_public_streaming_card_create", "modify_token_redacted")
		r.Evidence["target_type"] = targetType
		return r
	}
	sleep(env.interval)
	payload := streamingUserUpdatePayload(env, modifyToken)
	method := "sdk_public_streaming_card_update_user"
	call := client.Bot.IM.Message.UpdateUserStreamingCard
	if group {
		payload = streamingGroupUpdatePayload(env, modifyToken)
		method = "sdk_public_streaming_card_update_group"
		call = client.Bot.IM.Message.UpdateGroupStreamingCard
	}
	response, err := call(ctx, payload)
	if err != nil {
		r.Status, r.Evidence = "failed", failureEvidence(method, err)
		return r
	}
	if !streamingResponseOK(response) {
		r.Status, r.Evidence = "failed", failureEvidence(method, errors.New("streaming update response is not successful"))
		return r
	}
	r.Status, r.Evidence = "passed", evidence("sdk_public_streaming_card_create_update", "modify_token_memory_only")
	r.Evidence["target_type"] = targetType
	r.Evidence["created_in_process"] = true
	return r
}

func streamingModifyToken(raw json.RawMessage) (string, error) {
	var response struct {
		Code string `json:"code"`
		Data struct {
			ModifyToken string `json:"modify_token"`
			Receivers   []struct {
				ModifyToken string `json:"modify_token"`
			} `json:"receivers"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &response); err != nil || response.Code != "ok" {
		return "", errors.New("streaming create response is not successful")
	}
	if response.Data.ModifyToken != "" {
		return response.Data.ModifyToken, nil
	}
	if len(response.Data.Receivers) > 0 && response.Data.Receivers[0].ModifyToken != "" {
		return response.Data.Receivers[0].ModifyToken, nil
	}
	return "", errors.New("streaming response lacks modify token")
}

func streamingUserUpdatePayload(env environment, token string) json.RawMessage {
	payload, _ := json.Marshal(map[string]any{"modify_token": token, "new_personal_msg_content": []any{map[string]any{"user_ids": []string{env.userID}, "personal_msg_content": streamingContents(), "notify_msg_content": nil}}})
	return payload
}

func streamingGroupUpdatePayload(env environment, token string) json.RawMessage {
	payload, _ := json.Marshal(map[string]any{"modify_token": token, "new_dynamic_msg_content": streamingContents(), "version": 111, "notify_list": []any{map[string]any{"to_type": 2, "to_ids": []string{strconv.FormatInt(env.groupID, 10)}}}})
	return payload
}

func streamingResponseOK(raw json.RawMessage) bool {
	var response struct {
		Code string `json:"code"`
	}
	return json.Unmarshal(raw, &response) == nil && response.Code == "ok"
}

// serialRoundTripper throttles every actual request, including the implicit
// token request before a public SDK call. It deliberately does not retry.
// A fresh adapter process still waits after every case result, while this
// transport covers multi-request cases such as send+revoke and create+update.
type serialRoundTripper struct {
	base     http.RoundTripper
	interval time.Duration
	mu       sync.Mutex
	last     time.Time
}

type requestCounter struct {
	mu    sync.Mutex
	count int
}

func (counter *requestCounter) add() {
	if counter == nil {
		return
	}
	counter.mu.Lock()
	counter.count++
	counter.mu.Unlock()
}

func (counter *requestCounter) Value() int {
	if counter == nil {
		return 0
	}
	counter.mu.Lock()
	defer counter.mu.Unlock()
	return counter.count
}

type countedRoundTripper struct {
	base    http.RoundTripper
	counter *requestCounter
}

func countedHTTPClient(interval time.Duration, counter *requestCounter) *http.Client {
	return &http.Client{Transport: &countedRoundTripper{
		base:    &serialRoundTripper{base: http.DefaultTransport, interval: interval},
		counter: counter,
	}}
}

func (transport *countedRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	if transport == nil || transport.base == nil {
		return nil, errors.New("counted transport is unavailable")
	}
	transport.counter.add()
	return transport.base.RoundTrip(request)
}

func throttledHTTPClient(interval time.Duration) *http.Client {
	return &http.Client{Transport: &serialRoundTripper{base: http.DefaultTransport, interval: interval}}
}

type workflowCaptureTransport struct {
	base  http.RoundTripper
	trace *workflowTrace
}

func capturedWorkflowHTTPClient(interval time.Duration, trace *workflowTrace) *http.Client {
	return &http.Client{Transport: &workflowCaptureTransport{
		base:  &serialRoundTripper{base: http.DefaultTransport, interval: interval},
		trace: trace,
	}}
}

func (t *workflowCaptureTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if t == nil || t.base == nil {
		return nil, errors.New("workflow capture transport is unavailable")
	}
	if t.trace != nil && strings.HasSuffix(request.URL.Path, "/robot2c/auth/grant") {
		var body []byte
		if request.Body != nil {
			body, _ = io.ReadAll(request.Body)
			_ = request.Body.Close()
		}
		request.Body = io.NopCloser(bytes.NewReader(body))
		t.trace.mu.Lock()
		t.trace.grantRequest = map[string]any{
			"method": request.Method,
			"path":   request.URL.Path,
			"header_names": map[string]any{
				"Content-Type":  request.Header.Get("Content-Type") != "",
				"Authorization": request.Header.Get("Authorization") != "",
				"Ugate-Token":   request.Header.Get("Ugate-Token") != "",
				"Robot2c-Token": request.Header.Get("Robot2c-Token") != "",
			},
			"body_shape":                redactedJSONShape(body),
			"sensitive_values_redacted": true,
		}
		t.trace.mu.Unlock()
		t.trace.mark("grant.request", time.Now())
	}
	response, err := t.base.RoundTrip(request)
	if response == nil || t.trace == nil || !strings.HasSuffix(request.URL.Path, "/robot2c/auth/grant") {
		return response, err
	}
	body, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	response.Body = io.NopCloser(bytes.NewReader(body))
	if readErr == nil {
		var decoded any
		_ = json.Unmarshal(body, &decoded)
		match := authAlreadyGrantedMatch(decoded)
		t.trace.mu.Lock()
		t.trace.grantResponse = map[string]any{
			"http_status":               response.StatusCode,
			"request_id_present":        requestIDLikePresent(decoded) || response.Header.Get("X-Request-Id") != "" || response.Header.Get("Request-Id") != "" || response.Header.Get("LOGID") != "" || response.Header.Get("X-LOGID") != "",
			"envelope_shape":            redactedJSONShape(body),
			"token_present":             tokenLikePresent(decoded),
			"sensitive_values_redacted": true,
		}
		t.trace.authMatch = match
		t.trace.mu.Unlock()
		t.trace.mark("grant.response", time.Now())
	}
	return response, err
}

func requestIDLikePresent(value any) bool {
	switch current := value.(type) {
	case map[string]any:
		for key, child := range current {
			lower := strings.ToLower(key)
			if lower == "requestid" || lower == "request_id" || lower == "logid" || lower == "log_id" {
				return child != nil && strings.TrimSpace(fmt.Sprint(child)) != ""
			}
			if requestIDLikePresent(child) {
				return true
			}
		}
	case []any:
		for _, child := range current {
			if requestIDLikePresent(child) {
				return true
			}
		}
	}
	return false
}

func tokenLikePresent(value any) bool {
	switch current := value.(type) {
	case map[string]any:
		for key, child := range current {
			if strings.Contains(strings.ToLower(key), "token") && child != nil && strings.TrimSpace(fmt.Sprint(child)) != "" {
				return true
			}
			if tokenLikePresent(child) {
				return true
			}
		}
	case []any:
		for _, child := range current {
			if tokenLikePresent(child) {
				return true
			}
		}
	}
	return false
}

func (t *serialRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	t.mu.Lock()
	if wait := t.interval - time.Since(t.last); wait > 0 {
		time.Sleep(wait)
	}
	t.last = time.Now()
	t.mu.Unlock()
	return t.base.RoundTrip(request)
}

func baseResult(c smokeCase, runID, status, cleanup, reason string) result {
	e := evidence("adapter", reason)
	if c.ObservationPolicy != "" {
		e["observation_policy"] = c.ObservationPolicy
	}
	return result{SchemaVersion: 1, RunID: runID, Language: "go", CaseID: c.CaseID, RouteID: c.RouteID, Status: status, CleanupStatus: cleanup, Evidence: e}
}

func evidence(method, classification string) map[string]any {
	return map[string]any{"method": method, "classification": classification, "sensitive_values_redacted": true}
}

// failureEvidence keeps live failures within the owner-approved four-field
// diagnostic boundary. The method label identifies the exercised public SDK
// surface but does not reveal targets, request payloads, or raw responses.
func failureEvidence(method string, err error) map[string]any {
	diagnostics := platformDiagnosticEvidence(err)
	return map[string]any{
		"method":                    method,
		"diagnostics":               diagnostics,
		"sensitive_values_redacted": true,
	}
}

func writeGroupDebugDiagnostic(c smokeCase, env environment, groupID int64, err error) {
	directory := env.diagnosticDir
	if directory == "" {
		return
	}
	diagnostic := map[string]any{
		"schema_version": 1, "run_id": env.runID, "language": "go",
		"case_id": c.CaseID, "route_id": c.RouteID,
		"request":       map[string]any{"case_id": c.CaseID, "group_id": groupID},
		"response":      json.RawMessage(diagnosticErrorRaw(err)),
		"response_meta": platformDiagnosticEvidence(err), "sensitive_values_redacted": true,
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return
	}
	data, err := json.MarshalIndent(diagnostic, "", "  ")
	if err != nil {
		return
	}
	name := strings.NewReplacer(".", "_", "/", "_").Replace(c.CaseID) + ".json"
	_ = os.WriteFile(filepath.Join(directory, name), append(data, '\n'), 0o600)
}

func writeGroupAdminPreconditionDiagnostic(c smokeCase, env environment, groupID int64, failRobotIDs []int64, rawCreateResponse json.RawMessage, request botim.CreateGroupRequest, err error) {
	directory := env.diagnosticDir
	if directory == "" {
		return
	}
	requestJSON, marshalErr := json.Marshal(request)
	if marshalErr != nil {
		return
	}
	diagnostic := map[string]any{
		"schema_version": 1, "run_id": env.runID, "language": "go",
		"case_id": c.CaseID, "route_id": c.RouteID,
		"request": map[string]any{
			"group_id_present": groupID > 0, "create_request_shape": redactedJSONShape(requestJSON),
		},
		"create_response_shape": redactedJSONShape(rawCreateResponse),
		"decoded_create_result": map[string]any{
			"group_id_present":       groupID > 0,
			"fail_robot_count":       len(failRobotIDs),
			"fail_robot_ids_present": failRobotIDs != nil,
		},
		"response_shape":            redactedJSONShape(diagnosticErrorRaw(err)),
		"response_meta":             platformDiagnosticEvidence(err),
		"sensitive_values_redacted": true,
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return
	}
	data, err := json.MarshalIndent(diagnostic, "", "  ")
	if err != nil {
		return
	}
	name := strings.NewReplacer(".", "_", "/", "_").Replace(c.CaseID) + ".admin-precondition.json"
	_ = os.WriteFile(filepath.Join(directory, name), append(data, '\n'), 0o600)
}

func writeMenuVisibilityDiagnostic(c smokeCase, env environment, groupID int64, operationType string, mainMenuKeys []string, err error) {
	directory := env.diagnosticDir
	if directory == "" {
		return
	}
	keyHash := sha256.Sum256([]byte(strings.Join(mainMenuKeys, "\x00")))
	diagnostic := map[string]any{
		"schema_version": 1, "run_id": env.runID, "language": "go",
		"case_id": c.CaseID, "route_id": c.RouteID,
		"request": map[string]any{
			"group_id": groupID,
			"customMenus": map[string]any{
				"operationType":        operationType,
				"mainMenuKeys_present": len(mainMenuKeys) > 0,
				"mainMenuKeys_count":   len(mainMenuKeys),
				"mainMenuKeys_sha256":  fmt.Sprintf("%x", keyHash),
			},
		},
		"response_shape":            redactedJSONShape(diagnosticErrorRaw(err)),
		"response_meta":             platformDiagnosticEvidence(err),
		"sensitive_values_redacted": true,
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return
	}
	data, err := json.MarshalIndent(diagnostic, "", "  ")
	if err != nil {
		return
	}
	name := strings.NewReplacer(".", "_", "/", "_").Replace(c.CaseID) + ".json"
	_ = os.WriteFile(filepath.Join(directory, name), append(data, '\n'), 0o600)
}

// createDiagnosticEvidence is deliberately closed-schema: it reads an error
// only to extract platform code/message and request correlation fields, then
// discards the response. It never serializes raw bodies, request payloads,
// identifiers for people/groups, or credentials.
func createDiagnosticEvidence(err error) map[string]any {
	// This diagnostic intentionally has a tighter output schema than every
	// other smoke case.  Its only permitted values are the four fields the
	// owner authorized.  Missing values are explicit rather than guessed.
	result := map[string]any{
		"http_status":        "absent",
		"platform_errcode":   "absent",
		"platform_errmsg":    "absent",
		"request_id_present": false,
	}
	var authErr *sdkerrors.AuthError
	if errors.As(err, &authErr) {
		if strings.TrimSpace(authErr.Code) != "" {
			result["platform_errcode"] = authErr.Code
		}
		result["platform_errmsg"] = sanitizeDiagnosticMessage(authErr.Message)
		mergeRequestCorrelation(result, authErr.RawJSON())
		return result
	}
	var business *sdkerrors.BusinessError
	if errors.As(err, &business) {
		if strings.TrimSpace(business.Code) != "" {
			result["platform_errcode"] = business.Code
		}
		result["platform_errmsg"] = sanitizeDiagnosticMessage(business.Message)
		// Some legacy envelopes put the only useful diagnostic in root msg or
		// errmsg while the SDK's normalized BusinessError message is empty.
		// Reuse the same redacting parser without persisting the raw response.
		mergePlatformEnvelope(result, business.RawJSON())
		mergeRequestCorrelation(result, business.RawJSON())
		return result
	}
	var httpErr *sdkerrors.HTTPError
	if errors.As(err, &httpErr) {
		result["http_status"] = httpErr.StatusCode
		mergePlatformEnvelope(result, httpErr.Body())
		return result
	}
	var malformed *sdkerrors.MalformedResponseError
	if errors.As(err, &malformed) {
		mergePlatformEnvelope(result, malformed.RawResponse())
	}
	return result
}

// platformDiagnosticEvidence is the owner-authorized, closed schema used by
// the create-to-disband diagnostic. Keep its keys aligned with the task
// contract and explicitly mark every unavailable field as absent.
func platformDiagnosticEvidence(err error) map[string]any {
	legacy := createDiagnosticEvidence(err)
	httpStatus := "absent"
	if status, ok := legacy["http_status"].(int); ok && status > 0 {
		httpStatus = strconv.Itoa(status)
	}
	result := map[string]any{
		"http_status":        httpStatus,
		"platform_code":      legacy["platform_errcode"],
		"platform_message":   legacy["platform_errmsg"],
		"request_id_present": legacy["request_id_present"],
	}
	var business *sdkerrors.BusinessError
	if errors.As(err, &business) && strings.TrimSpace(business.RequestID) != "" {
		result["request_id_present"] = true
	}
	var malformed *sdkerrors.MalformedResponseError
	if errors.As(err, &malformed) && strings.TrimSpace(malformed.RequestID) != "" {
		result["request_id_present"] = true
	}
	return result
}

func mergeRequestCorrelation(result map[string]any, raw []byte) {
	var envelope map[string]json.RawMessage
	if json.Unmarshal(raw, &envelope) != nil {
		return
	}
	for _, key := range []string{"requestId", "request_id", "logid", "logId"} {
		var value string
		if json.Unmarshal(envelope[key], &value) == nil && strings.TrimSpace(value) != "" {
			result["request_id_present"] = true
			return
		}
	}
}

func mergePlatformEnvelope(result map[string]any, raw []byte) {
	var envelope map[string]json.RawMessage
	if json.Unmarshal(raw, &envelope) != nil {
		return
	}
	if result["platform_errcode"] == "absent" {
		for _, key := range []string{"errcode", "code", "bizCode"} {
			var stringCode string
			if json.Unmarshal(envelope[key], &stringCode) == nil && stringCode != "" && !strings.EqualFold(stringCode, "ok") {
				result["platform_errcode"] = stringCode
				break
			}
			var numericCode int64
			if json.Unmarshal(envelope[key], &numericCode) == nil && numericCode != 0 {
				result["platform_errcode"] = strconv.FormatInt(numericCode, 10)
				break
			}
		}
	}
	if result["platform_errmsg"] == "absent" {
		for _, key := range []string{"errmsg", "message", "msg"} {
			var message string
			if json.Unmarshal(envelope[key], &message) == nil && message != "" {
				result["platform_errmsg"] = sanitizeDiagnosticMessage(message)
				break
			}
		}
	}
	mergeRequestCorrelation(result, raw)
}

var (
	diagnosticEmail      = regexp.MustCompile(`(?i)\b[A-Z0-9._%+-]+@[A-Z0-9.-]+\.[A-Z]{2,}\b`)
	diagnosticOwnerValue = regexp.MustCompile(`(?i)\b(groupOwner|owner)\s*[:=]\s*[^\s,;]+`)
	diagnosticGroupID    = regexp.MustCompile(`(?i)\b(groupId|chatId)\s*[:=]\s*\d+`)
	diagnosticLongNumber = regexp.MustCompile(`\b\d{7,}\b`)
)

func sanitizeDiagnosticMessage(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "absent"
	}
	value = diagnosticEmail.ReplaceAllString(value, "[redacted-email]")
	value = diagnosticOwnerValue.ReplaceAllString(value, "owner=[redacted-owner]")
	value = diagnosticGroupID.ReplaceAllString(value, "groupId=[redacted-group-id]")
	return diagnosticLongNumber.ReplaceAllString(value, "[redacted-number]")
}
func classify(error) string                  { return "sdk_or_platform_error_redacted" }
func write(output io.Writer, r result) error { return json.NewEncoder(output).Encode(r) }
