package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	infoflow "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk"
)

const minimumRequestInterval = 800 * time.Millisecond

type smokeSender interface {
	sendToUser(context.Context, string, string) error
	sendToGroup(context.Context, int64, string) error
}

type infoFlowSmokeSender struct {
	client *infoflow.Client
}

func (s *infoFlowSmokeSender) sendToUser(ctx context.Context, userID, message string) error {
	_, err := s.client.Bot.IM.Message.SendToUser(ctx, userID, message)
	return err
}

func (s *infoFlowSmokeSender) sendToGroup(ctx context.Context, groupID int64, message string) error {
	_, err := s.client.Bot.IM.Message.SendToGroup(ctx, groupID, message)
	return err
}

type adapterDependencies struct {
	getenv      func(string) string
	newSender   func(infoflow.Config) (smokeSender, error)
	sleep       func(time.Duration)
	newMessages func() (string, string, error)
	stdout      io.Writer
	stderr      io.Writer
}

type adapterConfig struct {
	appKey          string
	appSecret       string
	userID          string
	groupID         int64
	requestInterval time.Duration
	runID           string
}

type adapterRouteResult struct {
	RouteID  string `json:"route_id"`
	Status   string `json:"status"`
	Evidence string `json:"evidence"`
}

type adapterResult struct {
	SchemaVersion           int                  `json:"schema_version"`
	RunID                   string               `json:"run_id,omitempty"`
	Language                string               `json:"language"`
	SuiteID                 string               `json:"suite_id"`
	Status                  string               `json:"status"`
	CleanupStatus           string               `json:"cleanup_status"`
	ErrorType               string               `json:"error_type,omitempty"`
	Stage                   string               `json:"stage,omitempty"`
	Routes                  []adapterRouteResult `json:"routes,omitempty"`
	SensitiveValuesRedacted bool                 `json:"sensitive_values_redacted"`
}

func main() {
	os.Exit(runAdapter(context.Background(), adapterDependencies{
		getenv:      os.Getenv,
		newSender:   newInfoFlowSmokeSender,
		sleep:       time.Sleep,
		newMessages: newSmokeMessages,
		stdout:      os.Stdout,
		stderr:      os.Stderr,
	}))
}

func runAdapter(ctx context.Context, dependencies adapterDependencies) int {
	// This must remain the first read and first branch: ordinary builds and
	// tests cannot inspect credentials, generate messages, or create a client.
	if dependencies.getenv("INFOFLOW_RUN_SAFE_ONLINE_SMOKE") != "1" {
		writeAdapterResult(dependencies.stderr, adapterResult{
			Status:    "blocked",
			ErrorType: "gate_required",
			Stage:     "gate",
		})
		return 2
	}

	config, err := readAdapterConfig(dependencies.getenv)
	if err != nil {
		writeAdapterResult(dependencies.stderr, adapterResult{
			Status:    "blocked",
			ErrorType: "configuration",
			Stage:     "configuration",
		})
		return 2
	}

	userMessage, groupMessage, err := dependencies.newMessages()
	if err != nil {
		writeAdapterResult(dependencies.stderr, adapterResult{
			RunID:     config.runID,
			Status:    "failed",
			ErrorType: "internal",
			Stage:     "message_generation",
		})
		return 1
	}

	sender, err := dependencies.newSender(infoflow.Config{
		AppKey:    config.appKey,
		AppSecret: config.appSecret,
	})
	if err != nil {
		writeAdapterResult(dependencies.stderr, adapterResult{
			RunID:     config.runID,
			Status:    "failed",
			ErrorType: classifyError(err),
			Stage:     "client_construction",
		})
		return 1
	}

	if err := sender.sendToUser(ctx, config.userID, userMessage); err != nil {
		writeAdapterResult(dependencies.stderr, adapterResult{
			RunID:     config.runID,
			Status:    "failed",
			ErrorType: classifyError(err),
			Stage:     "send_to_user",
		})
		return 1
	}

	dependencies.sleep(config.requestInterval)
	if err := sender.sendToGroup(ctx, config.groupID, groupMessage); err != nil {
		writeAdapterResult(dependencies.stderr, adapterResult{
			RunID:     config.runID,
			Status:    "failed",
			ErrorType: classifyError(err),
			Stage:     "send_to_group",
		})
		return 1
	}

	if err := writeAdapterResult(dependencies.stdout, adapterResult{
		RunID:  config.runID,
		Status: "passed",
		Routes: []adapterRouteResult{
			{RouteID: "POST_auth_app_access_token", Status: "passed", Evidence: "implicit_first_use"},
			{RouteID: "POST_app_message_send", Status: "passed", Evidence: "sdk_public_send_to_user"},
			{RouteID: "POST_robot_msg_groupmsgsend", Status: "passed", Evidence: "sdk_public_send_to_group"},
		},
	}); err != nil {
		return 1
	}
	return 0
}

func readAdapterConfig(getenv func(string) string) (adapterConfig, error) {
	config := adapterConfig{
		appKey:    getenv("INFOFLOW_APP_KEY"),
		appSecret: getenv("INFOFLOW_APP_SECRET"),
		userID:    getenv("INFOFLOW_TEST_USER"),
		runID:     strings.TrimSpace(getenv("INFOFLOW_SMOKE_RUN_ID")),
	}
	if strings.TrimSpace(config.appKey) == "" ||
		strings.TrimSpace(config.appSecret) == "" ||
		strings.TrimSpace(config.userID) == "" ||
		!validRunID(config.runID) {
		return adapterConfig{}, errors.New("invalid smoke configuration")
	}

	groupID, err := strconv.ParseInt(strings.TrimSpace(getenv("INFOFLOW_TEST_GROUP_ID")), 10, 64)
	if err != nil || groupID <= 0 {
		return adapterConfig{}, errors.New("invalid smoke configuration")
	}
	config.groupID = groupID

	intervalText := strings.TrimSpace(getenv("INFOFLOW_SMOKE_REQUEST_INTERVAL_SECONDS"))
	if intervalText == "" {
		intervalText = "0.8"
	}
	intervalSeconds, err := strconv.ParseFloat(intervalText, 64)
	maxDurationSeconds := float64(time.Duration(1<<63-1)) / float64(time.Second)
	if err != nil || math.IsNaN(intervalSeconds) || math.IsInf(intervalSeconds, 0) ||
		intervalSeconds > maxDurationSeconds {
		return adapterConfig{}, errors.New("invalid smoke configuration")
	}
	config.requestInterval = time.Duration(intervalSeconds * float64(time.Second))
	if config.requestInterval < minimumRequestInterval {
		return adapterConfig{}, errors.New("invalid smoke configuration")
	}
	return config, nil
}

func validRunID(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for _, character := range value {
		if (character >= 'a' && character <= 'z') ||
			(character >= 'A' && character <= 'Z') ||
			(character >= '0' && character <= '9') ||
			character == '-' || character == '_' || character == '.' {
			continue
		}
		return false
	}
	return true
}

func newInfoFlowSmokeSender(config infoflow.Config) (smokeSender, error) {
	client, err := infoflow.NewClient(config)
	if err != nil {
		return nil, err
	}
	return &infoFlowSmokeSender{client: client}, nil
}

func newSmokeMessages() (string, string, error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", "", err
	}
	base := "InfoFlow Go SDK safe-online smoke " + hex.EncodeToString(nonce[:])
	return base + " user", base + " group", nil
}

func classifyError(err error) string {
	var configError *infoflow.ConfigError
	if errors.As(err, &configError) {
		return "configuration"
	}
	var authError *infoflow.AuthError
	if errors.As(err, &authError) {
		return "authentication"
	}
	var httpError *infoflow.HTTPError
	if errors.As(err, &httpError) {
		return "http"
	}
	var businessError *infoflow.BusinessError
	if errors.As(err, &businessError) {
		return "business"
	}
	var malformedError *infoflow.MalformedResponseError
	if errors.As(err, &malformedError) {
		return "malformed_response"
	}
	return "unknown"
}

func writeAdapterResult(writer io.Writer, result adapterResult) error {
	result.SchemaVersion = 1
	result.Language = "go"
	result.SuiteID = "l1-text"
	result.CleanupStatus = "not_required"
	result.SensitiveValuesRedacted = true
	return json.NewEncoder(writer).Encode(result)
}
