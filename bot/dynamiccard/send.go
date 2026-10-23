package dynamiccard

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"

	dcinternal "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/internal/dynamiccard"
)

// Fixed wire values of the send-unified-msg route.
const (
	// SendToTypeSingle marks a single-chat target (wire header.toType).
	SendToTypeSingle = "SINGLE"
	// SendToTypeGroup marks a group-chat target (wire header.toType).
	SendToTypeGroup = "GROUP"
	// SendMsgTypeInteractive is the fixed header.msgType value.
	SendMsgTypeInteractive = "INTERACTIVE"
	// SendRoleRobot is the fixed header.role value.
	SendRoleRobot = "robot"
	// SendSessionIDKey is the header.extra key that carries sessionId.
	SendSessionIDKey = "sessionId"
)

// SendRequest is one sendUnifiedMsg request. Exactly one of ToUser and GroupID
// must be non-blank; the SDK derives header.toType and header.toId from it.
// SessionID is passed through verbatim to header.extra.sessionId and is omitted
// when empty. Content must be scheme "1" (empty is normalized to "1"). Raw is
// an escape hatch: it only supplements fields the SDK did not already set, so a
// raw known field can never override the SDK-built value.
type SendRequest struct {
	ToUser    string
	GroupID   string
	SessionID string
	Content   *DynamicCardContent
	Raw       map[string]json.RawMessage
}

// CardRef is the normalized result of a successful send. All platform
// identifiers are strings so a 19-digit msgKey never loses precision. Secret is
// sensitive and must never be logged.
type CardRef struct {
	CardID    string
	Secret    string
	MsgKey    string
	MsgSeqID  string
	MessageID string
	CTime     string
	Raw       json.RawMessage
}

// RawJSON returns the original send response, defensively copied.
func (r CardRef) RawJSON() json.RawMessage {
	return json.RawMessage(append([]byte(nil), r.Raw...))
}

// Send posts one dynamic message to a single user or a group and returns the
// normalized CardRef. Local P0/P1 validation failures return a
// *DynamicCardError with CategoryValidation without sending a request. A
// gateway or business failure is returned as the unified error; send is never
// retried automatically, including for 6001 and 9001.
func (s Service) Send(ctx context.Context, request SendRequest) (CardRef, error) {
	payload, err := buildSendPayload(request)
	if err != nil {
		return CardRef{}, err
	}
	response, err := s.post(ctx, dcinternal.RouteSend, payload, OperationSend)
	if err != nil {
		return CardRef{}, err
	}
	return parseCardRef(response)
}

func buildSendPayload(request SendRequest) (map[string]json.RawMessage, error) {
	hasUser := strings.TrimSpace(request.ToUser) != ""
	hasGroup := strings.TrimSpace(request.GroupID) != ""
	switch {
	case hasUser && hasGroup:
		return nil, newValidationError("target", "toUser and groupId are mutually exclusive")
	case !hasUser && !hasGroup:
		return nil, newValidationError("target", "one of toUser or groupId is required")
	}
	if request.Content == nil {
		return nil, newValidationError("content", "must not be nil")
	}
	if request.Content.Scheme != "" && request.Content.Scheme != SchemeV1 {
		return nil, newValidationError("scheme", `must be "1"`)
	}
	if len(request.Content.Body.Children) == 0 {
		return nil, newValidationError("content.body.children", "must not be empty")
	}
	if _, err := ValidateContent(request.Content); err != nil {
		return nil, err
	}

	toType := SendToTypeSingle
	toID := map[string]string{"toUser": request.ToUser}
	if hasGroup {
		toType = SendToTypeGroup
		toID = map[string]string{"groupId": request.GroupID}
	}
	header := map[string]any{
		"toType":  toType,
		"toId":    toID,
		"msgType": SendMsgTypeInteractive,
		"role":    SendRoleRobot,
	}
	if request.SessionID != "" {
		header["extra"] = map[string]string{SendSessionIDKey: request.SessionID}
	}
	contents := DynamicCardContent{Scheme: SchemeV1, Body: request.Content.Body}
	known := map[string]any{
		"message": map[string]any{
			"header":   header,
			"contents": contents,
		},
	}
	encoded, err := json.Marshal(known)
	if err != nil {
		return nil, newValidationError("content", "cannot be encoded: "+err.Error())
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		return nil, newValidationError("content", "cannot be encoded: "+err.Error())
	}
	return mergeUnknownFields(fields, request.Raw)
}

// mergeUnknownFields adds raw fields that the SDK did not set. Known fields win
// at every level; when both sides are objects they are merged recursively so
// unknown nested fields survive. Invalid raw JSON is rejected locally.
func mergeUnknownFields(known, raw map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	for name, value := range raw {
		trimmed := bytes.TrimSpace(value)
		if len(trimmed) == 0 {
			continue
		}
		if !json.Valid(trimmed) {
			return nil, newValidationError("raw."+name, "must be valid JSON")
		}
		existing, exists := known[name]
		if !exists {
			known[name] = append(json.RawMessage(nil), trimmed...)
			continue
		}
		if merged, ok := mergeJSONObjects(existing, trimmed, name); ok {
			known[name] = merged
		}
	}
	return known, nil
}

// protectedRawField reports whether raw may never merge into a known field
// subtree. header.toId is fully derived from the validated target, so a raw
// value cannot inject the other target type or a second target.
func protectedRawField(path []string) bool {
	return len(path) == 3 && path[0] == "message" && path[1] == "header" && path[2] == "toId"
}

// mergeJSONObjects merges two JSON objects, keeping every known key. It reports
// false when either side is not an object, in which case the known value wins.
func mergeJSONObjects(known, raw json.RawMessage, path ...string) (json.RawMessage, bool) {
	if protectedRawField(path) {
		return known, false
	}
	var knownFields map[string]json.RawMessage
	if err := json.Unmarshal(known, &knownFields); err != nil || knownFields == nil {
		return nil, false
	}
	var rawFields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rawFields); err != nil || rawFields == nil {
		return nil, false
	}
	for name, value := range rawFields {
		trimmed := bytes.TrimSpace(value)
		if len(trimmed) == 0 {
			continue
		}
		existing, exists := knownFields[name]
		if !exists {
			knownFields[name] = append(json.RawMessage(nil), trimmed...)
			continue
		}
		if merged, ok := mergeJSONObjects(existing, trimmed, append(path, name)...); ok {
			knownFields[name] = merged
		}
	}
	encoded, err := json.Marshal(knownFields)
	if err != nil {
		return nil, false
	}
	return encoded, true
}

func parseCardRef(response CardResponse) (CardRef, error) {
	if len(response.Payload) == 0 {
		return CardRef{}, missingResponseField("business payload", OperationSend, response)
	}
	var payload struct {
		Data struct {
			Partial *struct {
				MsgKey json.RawMessage `json:"msgkey"`
			} `json:"partial"`
			Extra     map[string]json.RawMessage `json:"extra"`
			CardID    json.RawMessage            `json:"card_id"`
			MessageID json.RawMessage            `json:"messageid"`
			MsgSeqID  json.RawMessage            `json:"msgseqid"`
			CTime     json.RawMessage            `json:"ctime"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Payload, &payload); err != nil {
		return CardRef{}, missingResponseField("business data", OperationSend, response)
	}
	cardID := scalarJSONValue(payload.Data.Extra["card_id"])
	if cardID == "" {
		cardID = scalarJSONValue(payload.Data.CardID)
	}
	if cardID == "" {
		return CardRef{}, missingResponseField("card_id", OperationSend, response)
	}
	ref := CardRef{
		CardID:    cardID,
		Secret:    scalarJSONValue(payload.Data.Extra["secret"]),
		MsgSeqID:  scalarJSONValue(payload.Data.MsgSeqID),
		MessageID: scalarJSONValue(payload.Data.MessageID),
		CTime:     scalarJSONValue(payload.Data.CTime),
		Raw:       response.RawJSON(),
	}
	if payload.Data.Partial != nil {
		ref.MsgKey = scalarJSONValue(payload.Data.Partial.MsgKey)
	}
	return ref, nil
}

// scalarJSONValue renders a scalar JSON value as text without losing precision.
// Strings are returned as-is, numbers keep their literal digits, and null or
// absent values become "".
func scalarJSONValue(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return ""
		}
		return text
	}
	if trimmed[0] == '{' || trimmed[0] == '[' {
		return ""
	}
	return string(trimmed)
}
