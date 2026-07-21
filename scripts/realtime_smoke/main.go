// Command realtime_smoke runs an owner-authorized, sequential realtime smoke.
// It never writes credentials, callback configuration, endpoint URLs, raw
// frames, decrypted payloads, or message content to its result stream.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	infoflow "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/events"
	realtime "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/events"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/webhook"
	infows "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/websocket"
)

const (
	modeWebSocket                       = "websocket"
	modeWebhook                         = "webhook"
	ownerWaiverFinalWebSocketMode       = "final_websocket_mode"
	ownerWaiverFinalWebSocketModeEnvVal = "websocket"
)

type phase struct {
	routeID string
	cleanup bool
}

var phasesByMode = map[string][]phase{
	modeWebSocket: {
		{routeID: "POST_ws_endpoint_allocate"},
		{routeID: "WS_connect"},
		{routeID: "WS_heartbeat"},
		{routeID: "POST_robot_callback_update_ws"},
		{routeID: "WS_event_dispatch"},
		{routeID: "WS_ack"},
		{routeID: "WS_passive_reconnect"},
		{routeID: "WS_manual_disconnect", cleanup: true},
		{routeID: "POST_robot_callback_restore", cleanup: true},
	},
	modeWebhook: {
		{routeID: "POST_robot_callback_update_webhook"},
		{routeID: "WEBHOOK_public_challenge"},
		{routeID: "WEBHOOK_decrypt_dedupe_dispatch"},
		{routeID: "POST_robot_callback_restore", cleanup: true},
	},
}

type smokeConfig struct {
	mode           string
	runID          string
	appKey         string
	appSecret      string
	baseURL        string
	phaseTimeout   time.Duration
	wsGateway      string
	wsConnectHost  string
	callbackURL    string
	callbackToken  string
	callbackAESKey string
	restoreURL     string
	restoreToken   string
	restoreAESKey  string
	listenAddress  string
	ownerWaiver    string
}

type phaseError struct {
	status   string
	category string
}

func (e *phaseError) Error() string { return "realtime smoke phase did not pass" }

func blocked(category string) error {
	return &phaseError{status: "blocked", category: category}
}

func failed(category string) error {
	return &phaseError{status: "failed", category: category}
}

type phaseRunner interface {
	RunPhase(context.Context, string) error
}

type adapterDependencies struct {
	getenv    func(string) string
	newRunner func(smokeConfig) (phaseRunner, error)
	stdout    io.Writer
	stderr    io.Writer
}

type routeResult struct {
	RouteID   string `json:"route_id"`
	Status    string `json:"status"`
	Evidence  string `json:"evidence"`
	ErrorType string `json:"error_type,omitempty"`
}

type adapterResult struct {
	SchemaVersion           int           `json:"schema_version"`
	RunID                   string        `json:"run_id,omitempty"`
	Language                string        `json:"language"`
	SuiteID                 string        `json:"suite_id"`
	Mode                    string        `json:"mode,omitempty"`
	OwnerWaiver             string        `json:"owner_waiver,omitempty"`
	Status                  string        `json:"status"`
	CleanupStatus           string        `json:"cleanup_status"`
	ErrorType               string        `json:"error_type,omitempty"`
	Stage                   string        `json:"stage,omitempty"`
	Routes                  []routeResult `json:"routes,omitempty"`
	SensitiveValuesRedacted bool          `json:"sensitive_values_redacted"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(runAdapter(ctx, adapterDependencies{
		getenv: os.Getenv, newRunner: newLiveRunner, stdout: os.Stdout, stderr: os.Stderr,
	}))
}

func runAdapter(ctx context.Context, dependencies adapterDependencies) int {
	// This must remain the first environment read and first branch. Without the
	// exact gate, the command does not inspect credentials or construct a client.
	if dependencies.getenv("INFOFLOW_RUN_SAFE_ONLINE_REALTIME_SMOKE") != "1" {
		writeResult(dependencies.stderr, adapterResult{
			Status: "blocked", CleanupStatus: "not_started", ErrorType: "gate_required", Stage: "gate",
		})
		return 2
	}

	config, err := readConfig(dependencies.getenv)
	if err != nil {
		writeResult(dependencies.stderr, adapterResult{
			Status: "blocked", CleanupStatus: "not_started", ErrorType: "configuration", Stage: "configuration",
		})
		return 2
	}
	runner, err := dependencies.newRunner(config)
	if err != nil {
		writeResult(dependencies.stderr, adapterResult{
			RunID: config.runID, Mode: config.mode, Status: "failed", CleanupStatus: "not_started",
			ErrorType: "construction", Stage: "runner_construction",
		})
		return 1
	}

	result := adapterResult{
		RunID: config.runID, Mode: config.mode, OwnerWaiver: config.ownerWaiver,
		Status: "passed", CleanupStatus: "not_required",
	}
	for _, current := range phasesByMode[config.mode] {
		phaseParent := ctx
		if current.cleanup {
			// Once a callback mode may have changed, cleanup gets its own bounded
			// context even when SIGINT/SIGTERM cancelled the active smoke phase.
			phaseParent = context.Background()
		}
		phaseContext, cancel := context.WithTimeout(phaseParent, config.phaseTimeout)
		err := runner.RunPhase(phaseContext, current.routeID)
		cancel()
		route := routeResult{RouteID: current.routeID, Status: "passed", Evidence: "sdk_public_path"}
		if err != nil {
			route.Status, route.ErrorType = safeFailure(err)
			route.Evidence = "redacted_route_outcome"
			if route.Status == "not_applicable" {
				route.Evidence = "owner_waiver_final_websocket_mode"
				route.ErrorType = ""
			} else if route.Status == "failed" {
				result.Status = "failed"
			} else if result.Status == "passed" {
				result.Status = "blocked"
			}
		}
		result.Routes = append(result.Routes, route)
		if current.cleanup {
			result.CleanupStatus = combineCleanupStatus(result.CleanupStatus, route.Status)
		}
	}

	writer := dependencies.stdout
	exitCode := 0
	if result.Status != "passed" {
		writer = dependencies.stderr
		exitCode = 2
		if result.Status == "failed" || result.CleanupStatus == "failed" {
			exitCode = 1
		}
	}
	if writeResult(writer, result) != nil {
		return 1
	}
	return exitCode
}

func combineCleanupStatus(current, next string) string {
	if next == "not_applicable" {
		if current == "not_required" {
			return "passed"
		}
		return current
	}
	if current == "not_applicable" {
		return next
	}
	if current == "not_required" {
		return next
	}
	if current == "failed" || next == "failed" {
		return "failed"
	}
	if current == "blocked" || next == "blocked" {
		return "blocked"
	}
	return "passed"
}

func safeFailure(err error) (string, string) {
	var typed *phaseError
	if errors.As(err, &typed) {
		if typed.status == "blocked" {
			return "blocked", typed.category
		}
		if typed.status == "not_applicable" {
			return "not_applicable", typed.category
		}
		return "failed", typed.category
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return "blocked", "live_input_timeout"
	}
	return "failed", "runtime"
}

func writeResult(writer io.Writer, result adapterResult) error {
	result.SchemaVersion = 1
	result.Language = "go"
	result.SuiteID = "realtime"
	result.SensitiveValuesRedacted = true
	return json.NewEncoder(writer).Encode(result)
}

func readConfig(getenv func(string) string) (smokeConfig, error) {
	config := smokeConfig{
		mode:   strings.TrimSpace(getenv("INFOFLOW_REALTIME_SMOKE_MODE")),
		runID:  strings.TrimSpace(getenv("INFOFLOW_SMOKE_RUN_ID")),
		appKey: getenv("INFOFLOW_APP_KEY"), appSecret: getenv("INFOFLOW_APP_SECRET"),
		baseURL:       strings.TrimSpace(getenv("INFOFLOW_BASE_URL")),
		wsGateway:     strings.TrimSpace(getenv("INFOFLOW_WS_GATEWAY")),
		wsConnectHost: strings.TrimSpace(getenv("INFOFLOW_WS_CONNECT_DOMAIN")),
		restoreURL:    getenv("INFOFLOW_WEBHOOK_RESTORE_URL"),
		restoreToken:  getenv("INFOFLOW_WEBHOOK_RESTORE_TOKEN"),
		restoreAESKey: getenv("INFOFLOW_WEBHOOK_RESTORE_ENCODING_AES_KEY"),
	}
	finalMode := getenv("INFOFLOW_REALTIME_SMOKE_FINAL_MODE")
	if finalMode != "" {
		if finalMode != ownerWaiverFinalWebSocketModeEnvVal {
			return smokeConfig{}, errors.New("invalid realtime smoke configuration")
		}
		config.ownerWaiver = ownerWaiverFinalWebSocketMode
	}
	if _, exists := phasesByMode[config.mode]; !exists || !validRunID(config.runID) ||
		strings.TrimSpace(config.appKey) == "" || strings.TrimSpace(config.appSecret) == "" {
		return smokeConfig{}, errors.New("invalid realtime smoke configuration")
	}
	secondsText := strings.TrimSpace(getenv("INFOFLOW_REALTIME_SMOKE_PHASE_TIMEOUT_SECONDS"))
	if secondsText == "" {
		secondsText = "60"
	}
	seconds, err := strconv.ParseUint(secondsText, 10, 31)
	if err != nil || seconds == 0 {
		return smokeConfig{}, errors.New("invalid realtime smoke configuration")
	}
	config.phaseTimeout = time.Duration(seconds) * time.Second
	if config.ownerWaiver == "" && (!absoluteHTTPS(config.restoreURL) ||
		strings.TrimSpace(config.restoreToken) == "" || strings.TrimSpace(config.restoreAESKey) == "") {
		return smokeConfig{}, errors.New("invalid realtime smoke configuration")
	}
	if config.mode == modeWebhook {
		config.callbackURL = getenv("INFOFLOW_WEBHOOK_CALLBACK_URL")
		config.callbackToken = getenv("INFOFLOW_WEBHOOK_CALLBACK_TOKEN")
		config.callbackAESKey = getenv("INFOFLOW_WEBHOOK_ENCODING_AES_KEY")
		config.listenAddress = strings.TrimSpace(getenv("INFOFLOW_WEBHOOK_LISTEN_ADDRESS"))
		if !absoluteHTTPS(config.callbackURL) || strings.TrimSpace(config.callbackToken) == "" ||
			strings.TrimSpace(config.callbackAESKey) == "" || config.listenAddress == "" {
			return smokeConfig{}, errors.New("invalid realtime smoke configuration")
		}
	}
	return config, nil
}

func validRunID(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for _, character := range value {
		if character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' ||
			character >= '0' && character <= '9' || strings.ContainsRune("-_.", character) {
			continue
		}
		return false
	}
	return true
}

func absoluteHTTPS(value string) bool {
	parsed, err := url.Parse(value)
	return err == nil && parsed.Scheme == "https" && parsed.Host != "" && parsed.User == nil &&
		parsed.Fragment == "" && strings.TrimSpace(value) == value
}

type diagnosticCounts struct {
	mu     sync.Mutex
	counts map[string]int
	notify chan struct{}
}

func newDiagnosticCounts() *diagnosticCounts {
	return &diagnosticCounts{counts: make(map[string]int), notify: make(chan struct{}, 1)}
}

func (counts *diagnosticCounts) Observe(record realtime.Diagnostic) {
	counts.mu.Lock()
	counts.counts[record.Event]++
	counts.mu.Unlock()
	select {
	case counts.notify <- struct{}{}:
	default:
	}
}

func (counts *diagnosticCounts) count(event string) int {
	counts.mu.Lock()
	defer counts.mu.Unlock()
	return counts.counts[event]
}

func (counts *diagnosticCounts) wait(ctx context.Context, predicate func() bool) error {
	for !predicate() {
		select {
		case <-ctx.Done():
			return blocked("live_input_timeout")
		case <-counts.notify:
		}
	}
	return nil
}

func newLiveRunner(config smokeConfig) (phaseRunner, error) {
	switch config.mode {
	case modeWebSocket:
		return newWebSocketRunner(config)
	case modeWebhook:
		return newWebhookRunner(config)
	default:
		return nil, errors.New("unsupported realtime smoke mode")
	}
}

type webSocketRunner struct {
	client          *infoflow.Client
	session         *infows.Session
	config          smokeConfig
	diagnostics     *diagnosticCounts
	interruptDialer *smokeInterruptDialer
	businessCount   atomic.Int64
	heartbeatCount  atomic.Int64
	callbackToken   string
	connected       bool
	restoreRequired bool
}

func newWebSocketRunner(config smokeConfig) (*webSocketRunner, error) {
	callbackToken, err := newCallbackToken(rand.Reader)
	if err != nil {
		return nil, err
	}
	diagnostics := newDiagnosticCounts()
	clientConfig := infoflow.Config{
		AppKey: config.appKey, AppSecret: config.appSecret,
		Realtime: infoflow.RealtimeConfig{Observer: diagnostics},
	}
	if config.baseURL != "" {
		clientConfig.BaseURL = config.baseURL
	}
	client, err := infoflow.NewClient(clientConfig)
	if err != nil {
		return nil, err
	}
	runner := &webSocketRunner{
		client: client, config: config, diagnostics: diagnostics, callbackToken: callbackToken,
	}
	if err := client.Bot.Events.On("*", func(_ context.Context, event events.Event) error {
		if isBusinessEvent(event) {
			runner.businessCount.Add(1)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if err := client.Bot.Events.On("heartbeat", func(context.Context, events.Event) error {
		runner.heartbeatCount.Add(1)
		return nil
	}); err != nil {
		return nil, err
	}
	interruptDialer := newSmokeInterruptDialer(infows.NewCoderDialer(clientConfig.HTTPClient))
	options := webSocketSmokeSessionOptions(config)
	options.Dialer = interruptDialer
	session, err := client.Bot.WebSocket.NewSession(options)
	if err != nil {
		return nil, err
	}
	runner.session = session
	runner.interruptDialer = interruptDialer
	return runner, nil
}

func isBusinessEvent(event events.Event) bool {
	return event.ChatType == events.ChatPrivate || event.ChatType == events.ChatGroup ||
		strings.HasPrefix(event.Type, "event.") || strings.HasPrefix(event.Type, "trigger.")
}

func newCallbackToken(reader io.Reader) (string, error) {
	raw := make([]byte, 16)
	if _, err := io.ReadFull(reader, raw); err != nil {
		return "", errors.New("realtime smoke callback token generation failed")
	}
	return hex.EncodeToString(raw), nil
}

func webSocketSmokeSessionOptions(config smokeConfig) infows.SessionOptions {
	autoRegister := false
	return infows.SessionOptions{
		Gateway: config.wsGateway, ConnectDomain: config.wsConnectHost, AutoRegister: &autoRegister,
	}
}

// smokeInterruptDialer wraps the production dialer without retaining endpoint
// URLs, headers, credentials, or frames. It exposes only the currently active
// transport so the owner-authorized smoke can manufacture one passive loss.
type smokeInterruptDialer struct {
	delegate infows.Dialer
	mu       sync.Mutex
	current  *smokeInterruptTransport
	dials    uint64
}

type smokeInterruptTransport struct {
	delegate      infows.Transport
	onClose       func()
	closeOnce     sync.Once
	interruptOnce sync.Once
	closeErr      error
}

func newSmokeInterruptDialer(delegate infows.Dialer) *smokeInterruptDialer {
	return &smokeInterruptDialer{delegate: delegate}
}

func (dialer *smokeInterruptDialer) Dial(
	ctx context.Context,
	endpointURL string,
	options infows.DialOptions,
	callbacks infows.TransportCallbacks,
) (infows.Transport, error) {
	transport, err := dialer.delegate.Dial(ctx, endpointURL, options, callbacks)
	if err != nil {
		return nil, err
	}
	wrapped := &smokeInterruptTransport{delegate: transport, onClose: callbacks.OnClose}
	dialer.mu.Lock()
	dialer.current = wrapped
	dialer.dials++
	dialer.mu.Unlock()
	return wrapped, nil
}

func (dialer *smokeInterruptDialer) interruptCurrent() error {
	dialer.mu.Lock()
	current := dialer.current
	dialer.mu.Unlock()
	if current == nil {
		return errors.New("realtime smoke transport is not connected")
	}
	return current.interrupt()
}

func (dialer *smokeInterruptDialer) count() uint64 {
	dialer.mu.Lock()
	defer dialer.mu.Unlock()
	return dialer.dials
}

func (transport *smokeInterruptTransport) Write(ctx context.Context, payload []byte) error {
	return transport.delegate.Write(ctx, payload)
}

func (transport *smokeInterruptTransport) Close() error {
	transport.closeOnce.Do(func() {
		transport.closeErr = transport.delegate.Close()
	})
	return transport.closeErr
}

func (transport *smokeInterruptTransport) interrupt() error {
	transport.interruptOnce.Do(func() {
		_ = transport.Close()
		if transport.onClose != nil {
			transport.onClose()
		}
	})
	return transport.closeErr
}

func (runner *webSocketRunner) RunPhase(ctx context.Context, routeID string) error {
	switch routeID {
	case "POST_ws_endpoint_allocate":
		if err := runner.session.Connect(ctx); err != nil {
			return failed("connect")
		}
		runner.connected = true
		return nil
	case "WS_connect":
		if !runner.connected || runner.session.State() != infows.StateConnected {
			return blocked("dependency_not_ready")
		}
		return nil
	case "WS_heartbeat":
		if !runner.connected {
			return blocked("dependency_not_ready")
		}
		return runner.diagnostics.wait(ctx, func() bool { return runner.heartbeatCount.Load() > 0 })
	case "POST_robot_callback_update_ws":
		if !runner.connected {
			return blocked("dependency_not_ready")
		}
		// Mark restoration required before the sensitive POST: a transport
		// failure can leave the platform outcome uncertain. This synchronous
		// call must finish before runAdapter starts any cleanup or restoration.
		runner.restoreRequired = true
		if err := runner.client.Bot.WebSocket.Register(ctx, runner.callbackToken); err != nil {
			return failed("registration")
		}
		return nil
	case "WS_event_dispatch":
		if !runner.connected {
			return blocked("dependency_not_ready")
		}
		return runner.diagnostics.wait(ctx, func() bool { return runner.businessCount.Load() > 0 })
	case "WS_ack":
		if !runner.connected {
			return blocked("dependency_not_ready")
		}
		return runner.diagnostics.wait(ctx, func() bool { return runner.diagnostics.count("ws.ack.success") > 0 })
	case "WS_passive_reconnect":
		if !runner.connected || runner.interruptDialer == nil {
			return blocked("dependency_not_ready")
		}
		schedules := runner.diagnostics.count("ws.reconnect.schedule")
		connections := runner.diagnostics.count("ws.connect.success")
		dials := runner.interruptDialer.count()
		if err := runner.interruptDialer.interruptCurrent(); err != nil {
			return failed("passive_interrupt")
		}
		return runner.diagnostics.wait(ctx, func() bool {
			return runner.diagnostics.count("ws.reconnect.schedule") > schedules &&
				runner.diagnostics.count("ws.connect.success") > connections &&
				runner.interruptDialer.count() > dials
		})
	case "WS_manual_disconnect":
		if !runner.connected && runner.session.State() == infows.StateDisconnected {
			return blocked("not_connected")
		}
		if err := runner.session.Disconnect(ctx); err != nil {
			return failed("disconnect")
		}
		runner.connected = false
		return nil
	case "POST_robot_callback_restore":
		if runner.config.ownerWaiver == ownerWaiverFinalWebSocketMode {
			return &phaseError{status: "not_applicable", category: "owner_waiver_final_websocket_mode"}
		}
		if !runner.restoreRequired {
			return blocked("callback_not_mutated")
		}
		_, err := runner.client.Bot.Webhook.Register(ctx, webhook.Registration{
			CallbackURL: runner.config.restoreURL, Token: runner.config.restoreToken,
			EncodingAESKey: runner.config.restoreAESKey,
		})
		if err != nil {
			return failed("callback_restore")
		}
		runner.restoreRequired = false
		return nil
	default:
		return failed("unknown_phase")
	}
}

type webhookRunner struct {
	client          *infoflow.Client
	receiver        *webhook.Receiver
	config          smokeConfig
	diagnostics     *diagnosticCounts
	dispatched      atomic.Int64
	server          *http.Server
	listener        net.Listener
	registered      bool
	restoreRequired bool
}

func newWebhookRunner(config smokeConfig) (*webhookRunner, error) {
	diagnostics := newDiagnosticCounts()
	clientConfig := infoflow.Config{
		AppKey: config.appKey, AppSecret: config.appSecret,
		Realtime: infoflow.RealtimeConfig{Observer: diagnostics},
	}
	if config.baseURL != "" {
		clientConfig.BaseURL = config.baseURL
	}
	client, err := infoflow.NewClient(clientConfig)
	if err != nil {
		return nil, err
	}
	runner := &webhookRunner{client: client, config: config, diagnostics: diagnostics}
	if err := client.Bot.Events.On("*", func(context.Context, events.Event) error {
		runner.dispatched.Add(1)
		return nil
	}); err != nil {
		return nil, err
	}
	receiver, err := client.Bot.Webhook.NewReceiver(webhook.Options{
		CheckToken: config.callbackToken, EncodingAESKey: config.callbackAESKey,
	})
	if err != nil {
		return nil, err
	}
	runner.receiver = receiver
	return runner, nil
}

func (runner *webhookRunner) RunPhase(ctx context.Context, routeID string) error {
	switch routeID {
	case "POST_robot_callback_update_webhook":
		if err := runner.startServer(); err != nil {
			return failed("callback_listener")
		}
		runner.restoreRequired = true
		_, err := runner.client.Bot.Webhook.Register(ctx, webhook.Registration{
			CallbackURL: runner.config.callbackURL, Token: runner.config.callbackToken,
			EncodingAESKey: runner.config.callbackAESKey,
		})
		if err != nil {
			return failed("registration")
		}
		runner.registered = true
		return nil
	case "WEBHOOK_public_challenge":
		if !runner.registered {
			return blocked("dependency_not_ready")
		}
		return runner.diagnostics.wait(ctx, func() bool {
			return runner.diagnostics.count("webhook.challenge.success") > 0
		})
	case "WEBHOOK_decrypt_dedupe_dispatch":
		if !runner.registered {
			return blocked("dependency_not_ready")
		}
		return runner.diagnostics.wait(ctx, func() bool { return runner.dispatched.Load() > 0 })
	case "POST_robot_callback_restore":
		defer runner.stopServer()
		if runner.config.ownerWaiver == ownerWaiverFinalWebSocketMode {
			return &phaseError{status: "not_applicable", category: "owner_waiver_final_websocket_mode"}
		}
		if !runner.restoreRequired {
			return blocked("callback_not_mutated")
		}
		_, err := runner.client.Bot.Webhook.Register(ctx, webhook.Registration{
			CallbackURL: runner.config.restoreURL, Token: runner.config.restoreToken,
			EncodingAESKey: runner.config.restoreAESKey,
		})
		if err != nil {
			return failed("callback_restore")
		}
		runner.restoreRequired = false
		return nil
	default:
		return failed("unknown_phase")
	}
}

func (runner *webhookRunner) startServer() error {
	if runner.listener != nil {
		return nil
	}
	listener, err := net.Listen("tcp", runner.config.listenAddress)
	if err != nil {
		return err
	}
	runner.listener = listener
	runner.server = &http.Server{
		Handler: http.HandlerFunc(runner.handleHTTP), ReadHeaderTimeout: 10 * time.Second,
		ErrorLog: log.New(io.Discard, "", 0),
	}
	go func() { _ = runner.server.Serve(listener) }()
	return nil
}

func (runner *webhookRunner) handleHTTP(writer http.ResponseWriter, request *http.Request) {
	body, err := io.ReadAll(io.LimitReader(request.Body, 20<<20+1))
	if err != nil {
		writer.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(writer, "invalid request")
		return
	}
	response := runner.receiver.Handle(request.Context(), webhook.Request{
		Method: request.Method, Query: request.URL.Query(), Headers: request.Header.Clone(), Body: body,
	})
	writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
	writer.WriteHeader(response.Status)
	_, _ = io.WriteString(writer, response.Body)
}

func (runner *webhookRunner) stopServer() {
	if runner.server == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = runner.server.Shutdown(ctx)
}
