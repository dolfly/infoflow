package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	infoflow "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/events"
	realtime "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/events"
	infows "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/websocket"
)

func readEnv(path string) (map[string]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if ok {
			out[strings.TrimSpace(key)] = strings.Trim(strings.TrimSpace(value), "\"'")
		}
	}
	return out, nil
}

type status struct {
	path        string
	state       string
	diagnostics []realtime.Diagnostic
	events      []map[string]any
}

func (s *status) write() {
	data, _ := json.MarshalIndent(map[string]any{
		"mode": "websocket_connection_only", "updated_at": time.Now().UTC(), "state": s.state,
		"diagnostics": s.diagnostics, "event_receipts": s.events,
	}, "", "  ")
	_ = os.WriteFile(s.path, append(data, '\n'), 0o600)
}

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: online_ws_diag <node-env> <status-json>")
		os.Exit(2)
	}
	env, err := readEnv(os.Args[1])
	if err != nil {
		fail(err)
	}
	appKey, appSecret := env["INFOFLOW_APP_ID"], env["INFOFLOW_APP_SECRET"]
	if appKey == "" || appSecret == "" {
		fail(errors.New("Node .env app credentials are missing"))
	}
	s := &status{path: os.Args[2], state: "starting"}
	s.write()
	observer := realtime.DiagnosticHandler(func(d realtime.Diagnostic) {
		s.diagnostics = append(s.diagnostics, d)
		s.write()
		fmt.Printf("DIAGNOSTIC event=%s operation=%s result=%s error=%s request_id=%s\n", d.Event, d.Operation, d.Result, d.ErrorType, d.RequestID)
	})
	client, err := infoflow.NewClient(infoflow.Config{AppKey: appKey, AppSecret: appSecret, Realtime: infoflow.RealtimeConfig{Diagnostics: observer}})
	if err != nil {
		fail(err)
	}
	_ = client.Bot.Events.On("connected", func(_ context.Context, event events.Event) error {
		s.state = "connected"
		s.write()
		fmt.Printf("CONNECTION_ID=%v\n", event.Payload()["connectionId"])
		return nil
	})
	_ = client.Bot.Events.On("heartbeat", func(_ context.Context, _ events.Event) error { s.state = "connected_heartbeat"; s.write(); return nil })
	// Keep the summary route registered for the next explicitly authorized
	// runner start. Only normalized routing metadata is persisted; payload and
	// message contents are deliberately discarded.
	_ = client.Bot.Events.On("event.message_summary_result", func(_ context.Context, event events.Event) error {
		s.events = append(s.events, map[string]any{
			"route": event.Type, "chat_type": event.ChatType, "message_type": event.MessageType,
			"event_type": event.EventType, "trigger_type": event.TriggerType, "timestamp": event.Timestamp,
		})
		s.write()
		return nil
	})
	enabled := true
	session, err := client.Bot.WebSocket.NewSession(infows.SessionOptions{AutoRegister: &enabled, AutoRegisterDelay: 10 * time.Millisecond, EndpointTimeout: 20 * time.Second, ConnectTimeout: 20 * time.Second})
	if err != nil {
		fail(err)
	}
	connectCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s.state = "connecting"
	s.write()
	if err := session.Connect(connectCtx); err != nil {
		s.state = "connect_failed"
		s.write()
		fail(fmt.Errorf("stage=websocket_connect: %w", err))
	}
	regCtx, cancelReg := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelReg()
	if err := session.WaitRegistration(regCtx); err != nil {
		s.state = "registration_failed"
		s.write()
		fail(fmt.Errorf("stage=callback_registration: %w", err))
	}
	s.state = "connected_registered"
	s.write()
	fmt.Printf("WS_CONNECTED_AND_REGISTERED=%s\nPID=%d\n", s.path, os.Getpid())
	select {}
}

func fail(err error) { fmt.Fprintf(os.Stderr, "WS_FAILED=%v\n", err); os.Exit(1) }
