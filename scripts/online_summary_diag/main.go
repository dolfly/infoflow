package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	infoflow "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/events"
	infows "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/websocket"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/user"
	userim "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/user/im"
)

type capture struct {
	mu       sync.Mutex
	requests []capturedRequest
}

type capturedRequest struct {
	Method          string              `json:"method"`
	URL             string              `json:"url"`
	Headers         map[string][]string `json:"headers"`
	Body            string              `json:"body"`
	HTTPStatus      int                 `json:"http_status"`
	ResponseHeaders map[string][]string `json:"response_headers"`
	ResponseBody    string              `json:"response_body"`
}

func (c *capture) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	var err error
	if req.Body != nil {
		body, err = io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
	}
	req.Body = io.NopCloser(strings.NewReader(string(body)))
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	responseBody, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return nil, readErr
	}
	resp.Body = io.NopCloser(strings.NewReader(string(responseBody)))
	if strings.HasSuffix(req.URL.Path, "/im/robot/summary") {
		record := capturedRequest{
			Method: req.Method, URL: req.URL.String(), Headers: redactHeaders(req.Header), Body: string(body),
			HTTPStatus: resp.StatusCode, ResponseHeaders: redactHeaders(resp.Header), ResponseBody: string(responseBody),
		}
		c.mu.Lock()
		c.requests = append(c.requests, record)
		c.mu.Unlock()
	}
	return resp, nil
}

func redactHeaders(headers http.Header) map[string][]string {
	out := make(map[string][]string, len(headers))
	for key, values := range headers {
		copyValues := append([]string(nil), values...)
		lower := strings.ToLower(key)
		if lower == "authorization" || strings.Contains(lower, "token") || lower == "cookie" || lower == "set-cookie" {
			copyValues = []string{"[REDACTED]"}
		}
		out[key] = copyValues
	}
	return out
}

func readEnvFile(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	values := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		values[strings.TrimSpace(key)] = strings.Trim(strings.TrimSpace(value), "\"'")
	}
	return values, nil
}

func writeArtifact(path string, record capturedRequest, ack userim.SummaryResult, err error, registered bool) error {
	artifact := map[string]any{
		"method":                          "POST /im/robot/summary",
		"diagnostic_only_not_async_smoke": true,
		"callback_registered":             registered,
		"ack_request_id":                  ack.RequestID,
		"ack_task_id":                     ack.TaskID,
		"error":                           errorString(err),

		"request": record,
	}
	data, marshalErr := json.MarshalIndent(artifact, "", "  ")
	if marshalErr != nil {
		return marshalErr
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o600)
}

func errorString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) != 4 {
		return errors.New("usage: online_summary_diag <node-env> <ugate-cache> <artifact>")
	}
	env, err := readEnvFile(os.Args[1])
	if err != nil {
		return err
	}
	cache, err := os.ReadFile(os.Args[2])
	if err != nil {
		return err
	}
	var token struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(cache, &token); err != nil || strings.TrimSpace(token.Token) == "" {
		return errors.New("UGate cache token field is missing")
	}
	appKey := env["INFOFLOW_APP_ID"]
	appSecret := env["INFOFLOW_APP_SECRET"]
	if appKey == "" || appSecret == "" {
		return errors.New("Node .env app credentials are missing")
	}
	captureTransport := &capture{}
	client, err := infoflow.NewClient(infoflow.Config{
		AppKey: appKey, AppSecret: appSecret,
		HTTPClient: &http.Client{Transport: captureTransport, Timeout: 30 * time.Second},
		User:       user.Config{UGateToken: token.Token},
	})
	if err != nil {
		return err
	}
	if os.Getenv("INFOFLOW_DIAGNOSTIC_HTTP_ONLY") == "1" {
		end := time.Now().UnixMilli()
		ack, callErr := client.User.IM.Message.CreateSummary(context.Background(), userim.CreateSummaryRequest{
			ChatID: "12250027", ChatType: "2", StartTime: end - int64(time.Hour/time.Millisecond), EndTime: end,
		})
		captureTransport.mu.Lock()
		if len(captureTransport.requests) == 0 {
			captureTransport.mu.Unlock()
			return errors.New("summary request was not captured")
		}
		record := captureTransport.requests[len(captureTransport.requests)-1]
		captureTransport.mu.Unlock()
		if err := writeArtifact(os.Args[3], record, ack, callErr, false); err != nil {
			return err
		}
		fmt.Printf("ACK_ARTIFACT=%s\n", os.Args[3])
		fmt.Printf("ACK_HTTP_STATUS=%d\n", record.HTTPStatus)
		fmt.Printf("ACK_RESPONSE_BYTES=%d\n", len(record.ResponseBody))
		return nil
	}
	eventCh := make(chan events.Event, 1)
	if err := client.Bot.Events.On("event.message_summary_result", func(_ context.Context, event events.Event) error {
		select {
		case eventCh <- event:
		default:
		}
		return nil
	}); err != nil {
		return err
	}
	enabled := true
	maxReconnectAttempts := 0
	session, err := client.Bot.WebSocket.NewSession(infows.SessionOptions{
		AutoRegister: &enabled, AutoRegisterDelay: 10 * time.Millisecond,
		EndpointTimeout: 20 * time.Second, ConnectTimeout: 20 * time.Second,
		MaxReconnectAttempts: &maxReconnectAttempts,
	})
	if err != nil {
		return err
	}
	ctx := context.Background()
	connectCtx, cancelConnect := context.WithTimeout(ctx, 25*time.Second)
	defer cancelConnect()
	if err := session.Connect(connectCtx); err != nil {
		return fmt.Errorf("stage=websocket_connect: %w", err)
	}
	defer func() { _ = session.Disconnect(context.Background()) }()
	registrationCtx, cancelRegistration := context.WithTimeout(ctx, 60*time.Second)
	defer cancelRegistration()
	if err := session.WaitRegistration(registrationCtx); err != nil {
		return fmt.Errorf("websocket callback registration failed: %w", err)
	}
	end := time.Now().UnixMilli()
	ack, callErr := client.User.IM.Message.CreateSummary(ctx, userim.CreateSummaryRequest{
		ChatID: "12250027", ChatType: "2", StartTime: end - int64(time.Hour/time.Millisecond), EndTime: end,
	})
	captureTransport.mu.Lock()
	if len(captureTransport.requests) == 0 {
		captureTransport.mu.Unlock()
		return errors.New("summary request was not captured")
	}
	record := captureTransport.requests[len(captureTransport.requests)-1]
	captureTransport.mu.Unlock()
	if err := writeArtifact(os.Args[3], record, ack, callErr, true); err != nil {
		return err
	}
	fmt.Printf("ACK_ARTIFACT=%s\n", os.Args[3])
	fmt.Printf("ACK_HTTP_STATUS=%d\n", record.HTTPStatus)
	fmt.Printf("ACK_RESPONSE_BYTES=%d\n", len(record.ResponseBody))
	if callErr != nil {
		return nil
	}
	waitCtx, cancelWait := context.WithTimeout(ctx, 600*time.Second)
	defer cancelWait()
	select {
	case event := <-eventCh:
		fmt.Printf("EVENT_RECEIVED=%s\n", event.Type)
	case <-waitCtx.Done():
		fmt.Println("EVENT_WAIT=timeout")
	}
	return nil
}
