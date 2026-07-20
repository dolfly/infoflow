package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/events"
	infows "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/websocket"
)

type fakeRunner struct {
	phases []string
	errors map[string]error
}

type cancellationRunner struct {
	cancel            context.CancelFunc
	phases            []string
	restoreContextErr error
}

type registrationOrderingRunner struct {
	registrationEntered chan struct{}
	releaseRegistration chan struct{}
	restoreStarted      chan struct{}
}

func (runner *registrationOrderingRunner) RunPhase(ctx context.Context, routeID string) error {
	switch routeID {
	case "POST_robot_callback_update_ws":
		close(runner.registrationEntered)
		<-runner.releaseRegistration
		return ctx.Err()
	case "POST_robot_callback_restore":
		close(runner.restoreStarted)
		return nil
	default:
		return ctx.Err()
	}
}

func (runner *cancellationRunner) RunPhase(ctx context.Context, routeID string) error {
	runner.phases = append(runner.phases, routeID)
	if routeID == "WS_event_dispatch" {
		runner.cancel()
		return context.Canceled
	}
	if routeID == "POST_robot_callback_restore" {
		runner.restoreContextErr = ctx.Err()
		return nil
	}
	return ctx.Err()
}

func (runner *fakeRunner) RunPhase(_ context.Context, routeID string) error {
	runner.phases = append(runner.phases, routeID)
	return runner.errors[routeID]
}

func testEnvironment(mode string) map[string]string {
	values := map[string]string{
		"INFOFLOW_RUN_SAFE_ONLINE_REALTIME_SMOKE":       "1",
		"INFOFLOW_REALTIME_SMOKE_MODE":                  mode,
		"INFOFLOW_SMOKE_RUN_ID":                         "20260715T010203Z-go-realtime",
		"INFOFLOW_APP_KEY":                              "private-app-key",
		"INFOFLOW_APP_SECRET":                           "private-app-secret",
		"INFOFLOW_REALTIME_SMOKE_PHASE_TIMEOUT_SECONDS": "1",
		"INFOFLOW_WEBHOOK_RESTORE_URL":                  "https://private-restore.example.test/original",
		"INFOFLOW_WEBHOOK_RESTORE_TOKEN":                "private-restore-token",
		"INFOFLOW_WEBHOOK_RESTORE_ENCODING_AES_KEY":     "private-restore-aes",
	}
	if mode == modeWebhook {
		values["INFOFLOW_WEBHOOK_CALLBACK_URL"] = "https://private-callback.example.test/live"
		values["INFOFLOW_WEBHOOK_CALLBACK_TOKEN"] = "private-callback-token"
		values["INFOFLOW_WEBHOOK_ENCODING_AES_KEY"] = "private-callback-aes"
		values["INFOFLOW_WEBHOOK_LISTEN_ADDRESS"] = "127.0.0.1:18080"
	}
	return values
}

func mapEnvironment(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func TestAdapterGateIsTheOnlyEnvironmentReadBeforeReturning(t *testing.T) {
	var requested []string
	factoryCalls := 0
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	exitCode := runAdapter(context.Background(), adapterDependencies{
		getenv: func(name string) string {
			requested = append(requested, name)
			return ""
		},
		newRunner: func(smokeConfig) (phaseRunner, error) {
			factoryCalls++
			return nil, errors.New("must not construct")
		},
		stdout: &stdout, stderr: &stderr,
	})
	if exitCode == 0 || factoryCalls != 0 {
		t.Fatalf("exit=%d factoryCalls=%d", exitCode, factoryCalls)
	}
	if len(requested) != 1 || requested[0] != "INFOFLOW_RUN_SAFE_ONLINE_REALTIME_SMOKE" {
		t.Fatalf("environment reads before gate = %v", requested)
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), `"error_type":"gate_required"`) {
		t.Fatalf("stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
}

func TestAdapterRunsWebSocketRoutePhasesSequentiallyAndRedactsOutput(t *testing.T) {
	values := testEnvironment(modeWebSocket)
	runner := &fakeRunner{errors: make(map[string]error)}
	var received smokeConfig
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	exitCode := runAdapter(context.Background(), adapterDependencies{
		getenv: mapEnvironment(values),
		newRunner: func(config smokeConfig) (phaseRunner, error) {
			received = config
			return runner, nil
		},
		stdout: &stdout, stderr: &stderr,
	})
	if exitCode != 0 || stderr.Len() != 0 {
		t.Fatalf("exit=%d stderr=%q", exitCode, stderr.String())
	}
	if received.appKey != values["INFOFLOW_APP_KEY"] || received.appSecret != values["INFOFLOW_APP_SECRET"] {
		t.Fatal("runner did not receive in-memory credentials")
	}
	want := []string{
		"POST_ws_endpoint_allocate", "WS_connect", "WS_heartbeat", "POST_robot_callback_update_ws",
		"WS_event_dispatch", "WS_ack", "WS_passive_reconnect", "WS_manual_disconnect",
		"POST_robot_callback_restore",
	}
	if strings.Join(runner.phases, ",") != strings.Join(want, ",") {
		t.Fatalf("phases = %v", runner.phases)
	}
	output := stdout.String()
	for _, sensitive := range []string{
		received.appKey, received.appSecret, received.restoreURL, received.restoreToken, received.restoreAESKey,
	} {
		if strings.Contains(output, sensitive) {
			t.Fatalf("output contains sensitive value %q: %s", sensitive, output)
		}
	}
	for _, expected := range []string{`"status":"passed"`, `"cleanup_status":"passed"`,
		`"route_id":"WS_passive_reconnect"`, `"sensitive_values_redacted":true`} {
		if !strings.Contains(output, expected) {
			t.Errorf("output missing %q: %s", expected, output)
		}
	}
}

func TestAdapterUsesIndependentCleanupContextAfterCancellation(t *testing.T) {
	values := testEnvironment(modeWebSocket)
	ctx, cancel := context.WithCancel(context.Background())
	runner := &cancellationRunner{cancel: cancel}
	var stderr bytes.Buffer
	exitCode := runAdapter(ctx, adapterDependencies{
		getenv:    mapEnvironment(values),
		newRunner: func(smokeConfig) (phaseRunner, error) { return runner, nil },
		stdout:    io.Discard, stderr: &stderr,
	})
	if exitCode == 0 {
		t.Fatal("cancelled smoke unexpectedly passed")
	}
	if runner.restoreContextErr != nil {
		t.Fatalf("restore inherited cancelled context: %v", runner.restoreContextErr)
	}
	if len(runner.phases) == 0 || runner.phases[len(runner.phases)-1] != "POST_robot_callback_restore" {
		t.Fatalf("phases = %v", runner.phases)
	}
	if !strings.Contains(stderr.String(), `"cleanup_status":"passed"`) {
		t.Fatalf("result = %q", stderr.String())
	}
}

func TestAdapterWaitsForSynchronousRegistrationBeforeSignalCleanup(t *testing.T) {
	values := testEnvironment(modeWebSocket)
	ctx, cancel := context.WithCancel(context.Background())
	runner := &registrationOrderingRunner{
		registrationEntered: make(chan struct{}),
		releaseRegistration: make(chan struct{}),
		restoreStarted:      make(chan struct{}),
	}
	completed := make(chan int, 1)
	go func() {
		completed <- runAdapter(ctx, adapterDependencies{
			getenv:    mapEnvironment(values),
			newRunner: func(smokeConfig) (phaseRunner, error) { return runner, nil },
			stdout:    io.Discard, stderr: io.Discard,
		})
	}()
	select {
	case <-runner.registrationEntered:
	case <-time.After(time.Second):
		t.Fatal("registration phase did not start")
	}
	cancel()
	select {
	case <-runner.restoreStarted:
		t.Fatal("restore started before synchronous registration completed")
	case <-time.After(50 * time.Millisecond):
	}
	close(runner.releaseRegistration)
	select {
	case <-runner.restoreStarted:
	case <-time.After(time.Second):
		t.Fatal("restore did not start after registration completed")
	}
	if exitCode := <-completed; exitCode == 0 {
		t.Fatal("cancelled adapter unexpectedly passed")
	}
}

func TestWebSocketSmokeDisablesDelayedRegistrationAndGeneratesOpaqueToken(t *testing.T) {
	options := webSocketSmokeSessionOptions(smokeConfig{
		wsGateway: "gateway.example.test", wsConnectHost: "connect.example.test",
	})
	if options.AutoRegister == nil || *options.AutoRegister {
		t.Fatalf("AutoRegister = %#v, want explicit false", options.AutoRegister)
	}
	token, err := newCallbackToken(strings.NewReader("0123456789abcdef"))
	if err != nil || token != "30313233343536373839616263646566" {
		t.Fatalf("callback token = %q, err=%v", token, err)
	}
}

func TestWebSocketBusinessLatchIgnoresLifecycleWildcardAndAcceptsData(t *testing.T) {
	runner, err := newWebSocketRunner(smokeConfig{
		appKey: "test-app-key", appSecret: "test-app-secret",
		wsGateway: "gateway.example.test", wsConnectHost: "connect.example.test",
	})
	if err != nil {
		t.Fatalf("newWebSocketRunner() error = %v", err)
	}
	for _, route := range []string{"connected", "disconnected", "heartbeat", "error", "response"} {
		if err := runner.client.Bot.Events.Dispatch(
			context.Background(), route, events.NewEvent(route, nil, nil),
		); err != nil {
			t.Fatalf("Dispatch(%q) error = %v", route, err)
		}
	}
	if got := runner.businessCount.Load(); got != 0 {
		t.Fatalf("lifecycle wildcard advanced business latch to %d", got)
	}

	if err := runner.client.Bot.Events.DispatchPayload(
		context.Background(), map[string]any{"MsgType": "text"}, []byte(`{"MsgType":"text"}`),
	); err != nil {
		t.Fatalf("DispatchPayload(DATA) error = %v", err)
	}
	if got := runner.businessCount.Load(); got != 1 {
		t.Fatalf("DATA business latch = %d, want 1", got)
	}
}

type passiveReconnectAllocator struct {
	count atomic.Int32
}

func (allocator *passiveReconnectAllocator) Allocate(context.Context) (infows.Endpoint, error) {
	allocator.count.Add(1)
	return infows.Endpoint{URL: "wss://reconnect.example.test/socket"}, nil
}

type passiveReconnectTransport struct {
	closed atomic.Bool
}

func (*passiveReconnectTransport) Write(context.Context, []byte) error { return nil }
func (transport *passiveReconnectTransport) Close() error {
	transport.closed.Store(true)
	return nil
}

type passiveReconnectDialer struct {
	mu         sync.Mutex
	transports []*passiveReconnectTransport
}

func (dialer *passiveReconnectDialer) Dial(
	_ context.Context,
	_ string,
	_ infows.DialOptions,
	_ infows.TransportCallbacks,
) (infows.Transport, error) {
	transport := &passiveReconnectTransport{}
	dialer.mu.Lock()
	dialer.transports = append(dialer.transports, transport)
	dialer.mu.Unlock()
	return transport, nil
}

func (dialer *passiveReconnectDialer) snapshot() []*passiveReconnectTransport {
	dialer.mu.Lock()
	defer dialer.mu.Unlock()
	return append([]*passiveReconnectTransport(nil), dialer.transports...)
}

func TestWebSocketPassiveReconnectPhaseInterruptsReconnectsAndManualDisconnectStaysClosed(t *testing.T) {
	diagnostics := newDiagnosticCounts()
	allocator := &passiveReconnectAllocator{}
	delegate := &passiveReconnectDialer{}
	interrupt := newSmokeInterruptDialer(delegate)
	autoRegister := false
	session, err := infows.NewSession(infows.SessionOptions{
		Dispatcher:        events.NewDispatcher(events.Options{}),
		EndpointAllocator: allocator,
		Dialer:            interrupt,
		Observer:          diagnostics,
		AutoRegister:      &autoRegister,
		ReconnectInterval: time.Millisecond,
		HeartbeatInterval: time.Hour,
	})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := session.Connect(ctx); err != nil {
		t.Fatalf("Connect() error = %v", err)
	}
	runner := &webSocketRunner{
		session: session, diagnostics: diagnostics, connected: true, interruptDialer: interrupt,
	}

	if err := runner.RunPhase(ctx, "WS_passive_reconnect"); err != nil {
		t.Fatalf("WS_passive_reconnect error = %v", err)
	}
	transports := delegate.snapshot()
	if allocator.count.Load() != 2 || len(transports) != 2 || !transports[0].closed.Load() ||
		session.State() != infows.StateConnected {
		t.Fatalf("allocations=%d transports=%d firstClosed=%t state=%s",
			allocator.count.Load(), len(transports), transports[0].closed.Load(), session.State())
	}

	if err := runner.RunPhase(ctx, "WS_manual_disconnect"); err != nil {
		t.Fatalf("WS_manual_disconnect error = %v", err)
	}
	dialsAfterDisconnect := len(delegate.snapshot())
	time.Sleep(20 * time.Millisecond)
	if session.State() != infows.StateDisconnected || len(delegate.snapshot()) != dialsAfterDisconnect {
		t.Fatalf("manual disconnect reopened: state=%s dials=%d->%d",
			session.State(), dialsAfterDisconnect, len(delegate.snapshot()))
	}
}

func TestAdapterDoesNotHideEarlierCleanupFailure(t *testing.T) {
	values := testEnvironment(modeWebSocket)
	runner := &fakeRunner{errors: map[string]error{
		"WS_manual_disconnect": failed("disconnect"),
	}}
	var stderr bytes.Buffer
	exitCode := runAdapter(context.Background(), adapterDependencies{
		getenv:    mapEnvironment(values),
		newRunner: func(smokeConfig) (phaseRunner, error) { return runner, nil },
		stdout:    io.Discard, stderr: &stderr,
	})
	if exitCode != 1 || !strings.Contains(stderr.String(), `"cleanup_status":"failed"`) {
		t.Fatalf("exit=%d result=%q", exitCode, stderr.String())
	}
}

func TestAdapterRestoresWebhookModeAfterEarlierFailureAndNeverRendersError(t *testing.T) {
	values := testEnvironment(modeWebhook)
	const privateFailure = "private-decrypted-message-in-error"
	runner := &fakeRunner{errors: map[string]error{
		"WEBHOOK_decrypt_dedupe_dispatch": errors.New(privateFailure),
	}}
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	exitCode := runAdapter(context.Background(), adapterDependencies{
		getenv:    mapEnvironment(values),
		newRunner: func(smokeConfig) (phaseRunner, error) { return runner, nil },
		stdout:    &stdout, stderr: &stderr,
	})
	if exitCode != 1 || stdout.Len() != 0 {
		t.Fatalf("exit=%d stdout=%q", exitCode, stdout.String())
	}
	want := []string{
		"POST_robot_callback_update_webhook", "WEBHOOK_public_challenge",
		"WEBHOOK_decrypt_dedupe_dispatch", "POST_robot_callback_restore",
	}
	if strings.Join(runner.phases, ",") != strings.Join(want, ",") {
		t.Fatalf("phases = %v", runner.phases)
	}
	output := stderr.String()
	for _, sensitive := range []string{
		values["INFOFLOW_APP_KEY"], values["INFOFLOW_APP_SECRET"],
		values["INFOFLOW_WEBHOOK_CALLBACK_URL"], values["INFOFLOW_WEBHOOK_CALLBACK_TOKEN"],
		values["INFOFLOW_WEBHOOK_ENCODING_AES_KEY"], values["INFOFLOW_WEBHOOK_RESTORE_URL"],
		values["INFOFLOW_WEBHOOK_RESTORE_TOKEN"], values["INFOFLOW_WEBHOOK_RESTORE_ENCODING_AES_KEY"],
		privateFailure,
	} {
		if strings.Contains(output, sensitive) {
			t.Fatalf("output contains sensitive value %q: %s", sensitive, output)
		}
	}
	if !strings.Contains(output, `"cleanup_status":"passed"`) ||
		!strings.Contains(output, `"error_type":"runtime"`) {
		t.Fatalf("redacted failure output = %q", output)
	}
}

func TestAdapterOwnerWaiverAllowsMissingRestoreSecretsAndReportsNotApplicable(t *testing.T) {
	values := testEnvironment(modeWebhook)
	values["INFOFLOW_REALTIME_SMOKE_FINAL_MODE"] = "websocket"
	delete(values, "INFOFLOW_WEBHOOK_RESTORE_URL")
	delete(values, "INFOFLOW_WEBHOOK_RESTORE_TOKEN")
	delete(values, "INFOFLOW_WEBHOOK_RESTORE_ENCODING_AES_KEY")
	runner := &fakeRunner{errors: map[string]error{
		"POST_robot_callback_restore": &phaseError{
			status: "not_applicable", category: "owner_waiver_final_websocket_mode",
		},
	}}
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	exitCode := runAdapter(context.Background(), adapterDependencies{
		getenv: mapEnvironment(values),
		newRunner: func(config smokeConfig) (phaseRunner, error) {
			if config.ownerWaiver != ownerWaiverFinalWebSocketMode {
				t.Fatalf("owner waiver = %q", config.ownerWaiver)
			}
			return runner, nil
		},
		stdout: &stdout, stderr: &stderr,
	})
	if exitCode != 0 || stderr.Len() != 0 {
		t.Fatalf("exit=%d stderr=%q", exitCode, stderr.String())
	}
	output := stdout.String()
	for _, expected := range []string{
		`"owner_waiver":"final_websocket_mode"`,
		`"route_id":"POST_robot_callback_restore","status":"not_applicable"`,
		`"cleanup_status":"passed"`,
	} {
		if !strings.Contains(output, expected) {
			t.Fatalf("waiver output missing %q: %s", expected, output)
		}
	}
}

func TestOwnerWaiverRestorePhasesDoNotCallRegistrationClients(t *testing.T) {
	config := smokeConfig{ownerWaiver: ownerWaiverFinalWebSocketMode}
	for name, runner := range map[string]phaseRunner{
		"websocket": &webSocketRunner{config: config, restoreRequired: true},
		"webhook":   &webhookRunner{config: config, restoreRequired: true},
	} {
		t.Run(name, func(t *testing.T) {
			err := runner.RunPhase(context.Background(), "POST_robot_callback_restore")
			var typed *phaseError
			if !errors.As(err, &typed) || typed.status != "not_applicable" ||
				typed.category != "owner_waiver_final_websocket_mode" {
				t.Fatalf("restore waiver error = %#v", err)
			}
		})
	}
}

func TestAdapterRejectsIncompleteWebhookConfigBeforeRunnerConstruction(t *testing.T) {
	values := testEnvironment(modeWebhook)
	delete(values, "INFOFLOW_WEBHOOK_RESTORE_TOKEN")
	factoryCalls := 0
	var stderr bytes.Buffer
	exitCode := runAdapter(context.Background(), adapterDependencies{
		getenv: mapEnvironment(values),
		newRunner: func(smokeConfig) (phaseRunner, error) {
			factoryCalls++
			return nil, nil
		},
		stdout: io.Discard, stderr: &stderr,
	})
	if exitCode == 0 || factoryCalls != 0 || !strings.Contains(stderr.String(), `"error_type":"configuration"`) {
		t.Fatalf("exit=%d factoryCalls=%d stderr=%q", exitCode, factoryCalls, stderr.String())
	}
}
