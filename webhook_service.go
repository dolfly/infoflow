package infoflow

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/events"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/webhook"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/internal/auth"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/internal/realtime"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/internal/sdkerrors"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/internal/transport"
)

// WebhookService creates receivers on the Client's shared dispatcher and
// changes callback mode through the existing authenticated runtime.
type WebhookService struct {
	dispatcher *events.Dispatcher
	transport  *transport.Client
	tokens     *auth.TokenManager
	logIDs     *clientMessageIDGenerator
	realtime   RealtimeConfig
}

func (s WebhookService) NewReceiver(options webhook.Options) (*webhook.Receiver, error) {
	if options.Dispatcher == nil {
		options.Dispatcher = s.dispatcher
	}
	if options.Observer == nil && options.Diagnostics == nil {
		options.Observer = s.realtime.resolvedObserver()
	}
	if options.OnError == nil {
		options.OnError = s.realtime.OnError
	}
	return webhook.NewReceiver(options)
}

type webhookRegistrationRequest struct {
	CallbackURL    string `json:"recallUrl"`
	Token          string `json:"token"`
	EncodingAESKey string `json:"encodingAesKey"`
	ReceiveState   int    `json:"receiveMsgState"`
}

func (s WebhookService) Register(ctx context.Context, registration webhook.Registration) (webhook.RegistrationResult, error) {
	if ctx == nil {
		return webhook.RegistrationResult{}, sdkerrors.NewConfig("context", "must not be nil")
	}
	callbackURL, err := url.Parse(registration.CallbackURL)
	if err != nil || callbackURL.Scheme != "https" || callbackURL.Host == "" || callbackURL.User != nil ||
		strings.TrimSpace(registration.CallbackURL) != registration.CallbackURL {
		return webhook.RegistrationResult{}, sdkerrors.NewConfig("CallbackURL", "must be an absolute HTTPS URL")
	}
	if strings.TrimSpace(registration.Token) == "" {
		return webhook.RegistrationResult{}, sdkerrors.NewConfig("Token", "must not be blank")
	}
	if strings.TrimSpace(registration.EncodingAESKey) == "" {
		return webhook.RegistrationResult{}, sdkerrors.NewConfig("EncodingAESKey", "must not be blank")
	}
	ctx, requestID := realtime.EnsureRequestID(ctx)
	observer := s.realtime.resolvedObserver()
	realtime.Emit(observer, realtime.Diagnostic{
		Level: "debug", Event: "webhook.registration.start", Component: "webhook",
		Operation: "registration", Route: "POST_robot_callback_update", Result: "started", RequestID: requestID,
	})
	token, err := s.tokens.Token(ctx)
	if err != nil {
		s.registrationFailure(ctx, "authentication")
		return webhook.RegistrationResult{}, err
	}
	logID := strconv.FormatInt(s.logIDs.Next(), 10)
	raw, err := s.transport.PostSensitiveJSONWithHeaders(
		ctx,
		"/imRobot/updateReCallUrl",
		webhookRegistrationRequest{
			CallbackURL: registration.CallbackURL, Token: registration.Token,
			EncodingAESKey: registration.EncodingAESKey, ReceiveState: 1,
		},
		token,
		http.Header{
			"Content-Type":        []string{"application/json; charset=utf-8"},
			"LOGID":               []string{logID},
			"X-OP-ACCESS-CHANNEL": []string{"sdk"},
		},
	)
	if err != nil {
		s.registrationFailure(ctx, "http")
		return webhook.RegistrationResult{}, err
	}
	result, err := decodeCallbackRegistration(raw)
	if err != nil {
		s.registrationFailure(ctx, "business_or_malformed")
		return webhook.RegistrationResult{}, err
	}
	realtime.Emit(observer, realtime.Diagnostic{
		Level: "info", Event: "webhook.registration.success", Component: "webhook",
		Operation: "registration", Route: "POST_robot_callback_update", Result: "success", RequestID: requestID,
	})
	return result, nil
}

func (s WebhookService) registrationFailure(ctx context.Context, category string) {
	runtimeError := realtime.RuntimeError{
		Component: "webhook", Operation: "registration", Category: category, Route: "POST_robot_callback_update",
	}
	realtime.Report(s.realtime.OnError, runtimeError)
	realtime.Emit(s.realtime.resolvedObserver(), realtime.Diagnostic{
		Level: "warn", Event: "webhook.registration.failure", Component: "webhook",
		Operation: "registration", Route: "POST_robot_callback_update", Result: "failure", ErrorType: category,
		RequestID: realtime.RequestID(ctx),
	})
}

func decodeCallbackRegistration(raw []byte) (webhook.RegistrationResult, error) {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return webhook.RegistrationResult{}, sdkerrors.NewMalformed("callback registration response is invalid", raw, err)
	}
	topCode := rawString(envelope["code"])
	if topCode == "" {
		return webhook.RegistrationResult{}, sdkerrors.NewMalformed("callback registration code is missing", raw, nil)
	}
	message := rawString(envelope["message"])
	if message == "" {
		message = rawString(envelope["msg"])
	}
	if topCode != "ok" {
		return webhook.RegistrationResult{}, sdkerrors.NewBusiness(topCode, message, raw)
	}
	var data map[string]json.RawMessage
	if len(envelope["data"]) == 0 || json.Unmarshal(envelope["data"], &data) != nil {
		return webhook.RegistrationResult{}, sdkerrors.NewMalformed("callback registration data is invalid", raw, nil)
	}
	nestedCode := rawScalar(data["code"])
	if nestedCode == "" {
		nestedCode = "0"
	}
	if nestedMessage := rawString(data["msg"]); nestedMessage != "" {
		message = nestedMessage
	}
	if nestedCode != "0" && nestedCode != "200" {
		return webhook.RegistrationResult{}, sdkerrors.NewBusiness(nestedCode, message, raw)
	}
	code, _ := strconv.ParseInt(nestedCode, 10, 64)
	return webhook.NewRegistrationResult(code, message, rawScalar(data["logId"]), raw), nil
}

func rawString(raw json.RawMessage) string {
	var value string
	_ = json.Unmarshal(raw, &value)
	return value
}

func rawScalar(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	if raw[0] == '"' {
		return rawString(raw)
	}
	return string(raw)
}
