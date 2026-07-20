package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	infoflow "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk"
)

type fakeSmokeSender struct {
	events       *[]string
	userID       string
	userMessage  string
	groupID      int64
	groupMessage string
	userErr      error
	groupErr     error
}

func (s *fakeSmokeSender) sendToUser(_ context.Context, userID, message string) error {
	*s.events = append(*s.events, "user")
	s.userID = userID
	s.userMessage = message
	return s.userErr
}

func (s *fakeSmokeSender) sendToGroup(_ context.Context, groupID int64, message string) error {
	*s.events = append(*s.events, "group")
	s.groupID = groupID
	s.groupMessage = message
	return s.groupErr
}

func envGetter(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func TestRunAdapterRequiresExplicitGateBeforeReadingConfigurationOrCreatingSender(t *testing.T) {
	var requested []string
	factoryCalls := 0
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	exitCode := runAdapter(context.Background(), adapterDependencies{
		getenv: func(name string) string {
			requested = append(requested, name)
			return ""
		},
		newSender: func(infoflow.Config) (smokeSender, error) {
			factoryCalls++
			return nil, errors.New("must not be called")
		},
		sleep: func(time.Duration) { t.Fatal("sleep called without gate") },
		newMessages: func() (string, string, error) {
			t.Fatal("message generation called without gate")
			return "", "", nil
		},
		stdout: &stdout,
		stderr: &stderr,
	})

	if exitCode == 0 {
		t.Fatal("runAdapter() exit code = 0 without explicit gate")
	}
	if factoryCalls != 0 {
		t.Fatalf("sender factory called %d times without gate", factoryCalls)
	}
	if len(requested) != 1 || requested[0] != "INFOFLOW_RUN_SAFE_ONLINE_SMOKE" {
		t.Fatalf("environment keys read before gate = %v", requested)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty on blocked gate", stdout.String())
	}
	if got := stderr.String(); !strings.Contains(got, `"status":"blocked"`) ||
		!strings.Contains(got, `"error_type":"gate_required"`) {
		t.Fatalf("redacted gate output = %q", got)
	}
}

func TestRunAdapterUsesPublicFlowSequentiallyAndRedactsOutput(t *testing.T) {
	const (
		appKey       = "private-app-key"
		appSecret    = "private-app-secret"
		userID       = "private-safe-user"
		groupID      = int64(24680)
		userMessage  = "private-generated-user-message"
		groupMessage = "private-generated-group-message"
	)
	env := map[string]string{
		"INFOFLOW_RUN_SAFE_ONLINE_SMOKE":          "1",
		"INFOFLOW_APP_KEY":                        appKey,
		"INFOFLOW_APP_SECRET":                     appSecret,
		"INFOFLOW_TEST_USER":                      userID,
		"INFOFLOW_TEST_GROUP_ID":                  "24680",
		"INFOFLOW_SMOKE_REQUEST_INTERVAL_SECONDS": "0.8",
		"INFOFLOW_SMOKE_RUN_ID":                   "20260715T010203Z-go-l1",
	}
	var events []string
	sender := &fakeSmokeSender{events: &events}
	var receivedConfig infoflow.Config
	var slept time.Duration
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	exitCode := runAdapter(context.Background(), adapterDependencies{
		getenv: envGetter(env),
		newSender: func(cfg infoflow.Config) (smokeSender, error) {
			receivedConfig = cfg
			return sender, nil
		},
		sleep: func(duration time.Duration) {
			events = append(events, "sleep")
			slept = duration
		},
		newMessages: func() (string, string, error) {
			return userMessage, groupMessage, nil
		},
		stdout: &stdout,
		stderr: &stderr,
	})

	if exitCode != 0 {
		t.Fatalf("runAdapter() exit code = %d; stderr=%q", exitCode, stderr.String())
	}
	if receivedConfig.AppKey != appKey || receivedConfig.AppSecret != appSecret {
		t.Fatal("sender factory did not receive injected credentials")
	}
	if got := strings.Join(events, ","); got != "user,sleep,group" {
		t.Fatalf("adapter order = %q, want user,sleep,group", got)
	}
	if slept != 800*time.Millisecond {
		t.Fatalf("sleep duration = %v, want 800ms", slept)
	}
	if sender.userID != userID || sender.groupID != groupID {
		t.Fatal("adapter did not use the injected safe targets")
	}
	if sender.userMessage != userMessage || sender.groupMessage != groupMessage || userMessage == groupMessage {
		t.Fatal("adapter did not use distinct in-memory messages")
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty on success", stderr.String())
	}
	output := stdout.String()
	for _, sensitive := range []string{appKey, appSecret, userID, "24680", userMessage, groupMessage} {
		if strings.Contains(output, sensitive) {
			t.Errorf("adapter output contains sensitive value %q: %s", sensitive, output)
		}
	}
	for _, stable := range []string{
		`"status":"passed"`,
		"POST_auth_app_access_token",
		"POST_app_message_send",
		"POST_robot_msg_groupmsgsend",
		`"sensitive_values_redacted":true`,
	} {
		if !strings.Contains(output, stable) {
			t.Errorf("adapter output missing %q: %s", stable, output)
		}
	}
}

func TestRunAdapterRejectsIntervalBelowMinimumBeforeCreatingSender(t *testing.T) {
	env := map[string]string{
		"INFOFLOW_RUN_SAFE_ONLINE_SMOKE":          "1",
		"INFOFLOW_APP_KEY":                        "private-app-key",
		"INFOFLOW_APP_SECRET":                     "private-app-secret",
		"INFOFLOW_TEST_USER":                      "private-user",
		"INFOFLOW_TEST_GROUP_ID":                  "123",
		"INFOFLOW_SMOKE_REQUEST_INTERVAL_SECONDS": "0.79",
		"INFOFLOW_SMOKE_RUN_ID":                   "20260715T010203Z-go-l1",
	}
	factoryCalls := 0
	messageCalls := 0
	var stderr bytes.Buffer
	exitCode := runAdapter(context.Background(), adapterDependencies{
		getenv: envGetter(env),
		newSender: func(infoflow.Config) (smokeSender, error) {
			factoryCalls++
			return nil, nil
		},
		sleep: func(time.Duration) { t.Fatal("sleep called for invalid interval") },
		newMessages: func() (string, string, error) {
			messageCalls++
			return "user", "group", nil
		},
		stdout: io.Discard,
		stderr: &stderr,
	})

	if exitCode == 0 || factoryCalls != 0 || messageCalls != 0 {
		t.Fatalf("invalid interval exit=%d factoryCalls=%d messageCalls=%d", exitCode, factoryCalls, messageCalls)
	}
	if got := stderr.String(); !strings.Contains(got, `"status":"blocked"`) ||
		!strings.Contains(got, `"error_type":"configuration"`) {
		t.Fatalf("redacted interval output = %q", got)
	}
}

func TestRunAdapterStopsOnFirstFailureAndEmitsOnlyRedactedType(t *testing.T) {
	const sensitiveServiceMessage = "private-service-error-with-target-and-message"
	env := map[string]string{
		"INFOFLOW_RUN_SAFE_ONLINE_SMOKE":          "1",
		"INFOFLOW_APP_KEY":                        "private-app-key",
		"INFOFLOW_APP_SECRET":                     "private-app-secret",
		"INFOFLOW_TEST_USER":                      "private-user",
		"INFOFLOW_TEST_GROUP_ID":                  "123",
		"INFOFLOW_SMOKE_REQUEST_INTERVAL_SECONDS": "0.8",
		"INFOFLOW_SMOKE_RUN_ID":                   "20260715T010203Z-go-l1",
	}
	var events []string
	sender := &fakeSmokeSender{
		events:  &events,
		userErr: &infoflow.BusinessError{Code: "private-code", Message: sensitiveServiceMessage},
	}
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	exitCode := runAdapter(context.Background(), adapterDependencies{
		getenv:    envGetter(env),
		newSender: func(infoflow.Config) (smokeSender, error) { return sender, nil },
		sleep:     func(time.Duration) { t.Fatal("sleep called after first failure") },
		newMessages: func() (string, string, error) {
			return "private-user-message", "private-group-message", nil
		},
		stdout: &stdout,
		stderr: &stderr,
	})

	if exitCode == 0 {
		t.Fatal("runAdapter() exit code = 0 on business failure")
	}
	if got := strings.Join(events, ","); got != "user" {
		t.Fatalf("events after first failure = %q, want user", got)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want empty on failure", stdout.String())
	}
	output := stderr.String()
	if !strings.Contains(output, `"error_type":"business"`) ||
		!strings.Contains(output, `"stage":"send_to_user"`) {
		t.Fatalf("redacted failure output = %q", output)
	}
	for _, sensitive := range []string{
		"private-app-key",
		"private-app-secret",
		"private-user",
		"123",
		"private-code",
		sensitiveServiceMessage,
		"private-user-message",
		"private-group-message",
	} {
		if strings.Contains(output, sensitive) {
			t.Errorf("failure output contains sensitive value %q: %s", sensitive, output)
		}
	}
}

func TestNewSmokeMessagesAreDistinctAndNonEmpty(t *testing.T) {
	userMessage, groupMessage, err := newSmokeMessages()
	if err != nil {
		t.Fatalf("newSmokeMessages() error = %v", err)
	}
	if userMessage == "" || groupMessage == "" || userMessage == groupMessage {
		t.Fatalf("generated messages are not distinct non-empty values")
	}
}
