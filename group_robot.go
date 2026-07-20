package infoflow

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/internal/auth"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/internal/envelope"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/internal/sdkerrors"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/internal/transport"
)

// GroupService manages documented robot-owned groups.
type GroupService struct {
	transport *transport.Client
	tokens    *auth.TokenManager
}
type RobotService struct {
	transport *transport.Client
	tokens    *auth.TokenManager
	logIDs    *clientMessageIDGenerator
}
type RawResult struct{ raw json.RawMessage }

func (r RawResult) RawJSON() json.RawMessage { return append(json.RawMessage(nil), r.raw...) }

type GroupSidebar struct {
	AutoOpen      int    `json:"autoOpen"`
	CustomSidebar int    `json:"customSidebar"`
	Link          string `json:"link"`
}
type CreateGroupRequest struct {
	GroupName     string        `json:"groupName"`
	GroupOwner    string        `json:"groupOwner"`
	MemberList    []string      `json:"memberList,omitempty"`
	RobotList     []int64       `json:"robotList,omitempty"`
	FriendlyLevel int           `json:"friendlyLevel"`
	SearchAbility int           `json:"searchAbility"`
	Managers      []string      `json:"managers,omitempty"`
	RobotManagers []int64       `json:"robotManagers,omitempty"`
	GroupSidebar  *GroupSidebar `json:"groupSidebar,omitempty"`
}
type CreateGroupResult struct {
	GroupID      int64    `json:"groupId"`
	FailMembers  []string `json:"failMembers"`
	FailRobotIDs []int64  `json:"failRobotIds"`
	raw          json.RawMessage
}

func (r CreateGroupResult) RawJSON() json.RawMessage { return append(json.RawMessage(nil), r.raw...) }

type GroupIDRequest struct {
	GroupID int64 `json:"groupId"`
}
type DisbandGroupRequest struct {
	GroupID    int64  `json:"groupId"`
	GroupOwner string `json:"groupOwner"`
}
type MemberListRequest struct {
	GroupID    int64 `json:"groupId"`
	RecallType int   `json:"recallType,omitempty"`
}
type MembersRequest struct {
	GroupID     int64  `json:"groupId"`
	MemberList  string `json:"memberList"`
	AgentIDList string `json:"agentIdList"`
}
type UpdateGroupNameRequest struct {
	GroupID int64  `json:"groupId"`
	Name    string `json:"name"`
}
type UpdateBulletinRequest struct {
	GroupID  int64  `json:"groupId"`
	Bulletin string `json:"bulletin"`
}
type SidebarRequest struct {
	GroupID       int64  `json:"groupId"`
	SidebarLink   string `json:"sidebarLink"`
	AutoOpen      int    `json:"autoOpen"`
	CustomSidebar int    `json:"customSidebar"`
}
type AddChatTabRequest struct {
	ChatID  int64  `json:"chatId"`
	TabName string `json:"tabName"`
	TabLink string `json:"tabLink"`
}
type MenuVisibility struct {
	OperationType string   `json:"operationType"`
	MainMenuKeys  []string `json:"mainMenuKeys,omitempty"`
	SubMenuKeys   []string `json:"subMenuKeys,omitempty"`
}
type UpdateMenuVisibilityRequest struct {
	GroupID     int64          `json:"groupId"`
	CustomMenus MenuVisibility `json:"customMenus"`
}
type SetManagersRequest struct {
	GroupID       int64    `json:"groupId"`
	UserEmails    []string `json:"userEmails,omitempty"`
	RobotAgentIDs []int64  `json:"robotAgentIds,omitempty"`
}
type ModifyUserRemarkRequest struct {
	ToUserID string `json:"toUserId"`
	GroupID  string `json:"groupId"`
	Remark   string `json:"remark"`
}

func validGroupID(ctx context.Context, id int64) error {
	if ctx == nil {
		return sdkerrors.NewConfig("context", "must not be nil")
	}
	if id <= 0 {
		return sdkerrors.NewConfig("groupID", "must be positive")
	}
	return nil
}
func (s *GroupService) call(ctx context.Context, route string, body any) (RawResult, error) {
	return s.callWithResponseValidator(ctx, route, body, success)
}

func (s *GroupService) callWithResponseValidator(ctx context.Context, route string, body any, validate func([]byte) error) (RawResult, error) {
	if ctx == nil {
		return RawResult{}, sdkerrors.NewConfig("context", "must not be nil")
	}
	t, e := s.tokens.Token(ctx)
	if e != nil {
		return RawResult{}, e
	}
	raw, e := s.transport.PostJSON(ctx, route, body, t)
	if e != nil {
		return RawResult{}, e
	}
	if e = validate(raw); e != nil {
		return RawResult{}, e
	}
	return RawResult{append(json.RawMessage(nil), raw...)}, nil
}
func success(raw []byte) error {
	return successWithNestedErrcode(raw, 0)
}

func shortcutCommandSuccess(raw []byte) error {
	return successWithNestedErrcode(raw, 0, 200)
}

func successWithNestedErrcode(raw []byte, allowed ...int) error {
	var x struct {
		Code    any             `json:"code"`
		ErrCode int             `json:"errcode"`
		ErrMsg  string          `json:"errmsg"`
		Data    json.RawMessage `json:"data"`
	}
	if e := json.Unmarshal(raw, &x); e != nil {
		return sdkerrors.NewMalformed("group response is invalid", raw, e)
	}
	if x.ErrCode != 0 {
		return sdkerrors.NewBusiness(strconv.Itoa(x.ErrCode), x.ErrMsg, raw)
	}
	if s, ok := x.Code.(string); ok && s != "ok" {
		return sdkerrors.NewBusiness(s, "", raw)
	}
	if len(x.Data) > 0 {
		var d struct {
			ErrCode int    `json:"errcode"`
			Code    int    `json:"code"`
			ErrMsg  string `json:"errmsg"`
			Message string `json:"message"`
			BizCode int    `json:"bizCode"`
		}
		_ = json.Unmarshal(x.Data, &d)
		if !containsInt(allowed, d.ErrCode) {
			return sdkerrors.NewBusiness(strconv.Itoa(d.ErrCode), d.ErrMsg, raw)
		}
		if d.Code != 0 && d.Code != 200 {
			return sdkerrors.NewBusiness(strconv.Itoa(d.Code), d.Message, raw)
		}
		if d.BizCode != 0 && d.BizCode != 200 {
			return sdkerrors.NewBusiness(strconv.Itoa(d.BizCode), d.Message, raw)
		}
	}
	return nil
}

func containsInt(values []int, target int) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
func (s *GroupService) Create(ctx context.Context, r CreateGroupRequest) (CreateGroupResult, error) {
	if ctx == nil || strings.TrimSpace(r.GroupName) == "" || strings.TrimSpace(r.GroupOwner) == "" || r.FriendlyLevel < 1 || r.FriendlyLevel > 3 || r.SearchAbility < 0 || r.SearchAbility > 1 {
		return CreateGroupResult{}, sdkerrors.NewConfig("group", "name, owner, friendly level, and search ability are required")
	}
	token, e := s.tokens.Token(ctx)
	if e != nil {
		return CreateGroupResult{}, e
	}
	raw, e := s.transport.PostJSON(ctx, "/robot/group/create", r, token)
	if e != nil {
		return CreateGroupResult{}, e
	}
	payload, e := envelope.DecodeGroupCreateBFlex(raw)
	if e != nil {
		return CreateGroupResult{}, e
	}
	var result CreateGroupResult
	if e = json.Unmarshal(payload, &result); e != nil || result.GroupID <= 0 {
		return CreateGroupResult{}, sdkerrors.NewMalformed("group create result is invalid", raw, e)
	}
	result.raw = append(json.RawMessage(nil), raw...)
	return result, nil
}
func (s *GroupService) Disband(ctx context.Context, r DisbandGroupRequest) (RawResult, error) {
	if e := validGroupID(ctx, r.GroupID); e != nil {
		return RawResult{}, e
	}
	if strings.TrimSpace(r.GroupOwner) == "" {
		return RawResult{}, sdkerrors.NewConfig("groupOwner", "must not be blank")
	}
	return s.call(ctx, "/robot/group/disband", r)
}

// Quit removes the robot application from a group. It is deliberately
// separate from Disband: a robot that has quit may no longer be permitted to
// clean up a disposable group.
func (s *GroupService) Quit(ctx context.Context, r GroupIDRequest) (RawResult, error) {
	if e := validGroupID(ctx, r.GroupID); e != nil {
		return RawResult{}, e
	}
	return s.call(ctx, "/im/group/quit", r)
}

func (s *GroupService) GetInfo(ctx context.Context, r GroupIDRequest) (RawResult, error) {
	if e := validGroupID(ctx, r.GroupID); e != nil {
		return RawResult{}, e
	}
	return s.call(ctx, "/robot/group/getGroupInfo", r)
}
func (s *GroupService) Members(ctx context.Context, r MemberListRequest) (RawResult, error) {
	if e := validGroupID(ctx, r.GroupID); e != nil {
		return RawResult{}, e
	}
	return s.call(ctx, "/robot/group/memberList", r)
}
func (s *GroupService) AddMembers(ctx context.Context, r MembersRequest) (RawResult, error) {
	if e := validGroupID(ctx, r.GroupID); e != nil {
		return RawResult{}, e
	}
	if r.MemberList == "" && r.AgentIDList == "" {
		return RawResult{}, sdkerrors.NewConfig("members", "at least one member is required")
	}
	return s.call(ctx, "/robot/group/addMembers", r)
}
func (s *GroupService) RemoveMembers(ctx context.Context, r MembersRequest) (RawResult, error) {
	if e := validGroupID(ctx, r.GroupID); e != nil {
		return RawResult{}, e
	}
	return s.call(ctx, "/robot/group/removeMembers", r)
}
func (s *GroupService) UpdateName(ctx context.Context, r UpdateGroupNameRequest) (RawResult, error) {
	if e := validGroupID(ctx, r.GroupID); e != nil {
		return RawResult{}, e
	}
	if strings.TrimSpace(r.Name) == "" {
		return RawResult{}, sdkerrors.NewConfig("name", "must not be blank")
	}
	return s.call(ctx, "/robot/group/updateName", r)
}
func (s *GroupService) UpdateBulletin(ctx context.Context, r UpdateBulletinRequest) (RawResult, error) {
	if e := validGroupID(ctx, r.GroupID); e != nil {
		return RawResult{}, e
	}
	return s.call(ctx, "/robot/group/updateBulletin", r)
}
func (s *GroupService) SetSidebar(ctx context.Context, r SidebarRequest) (RawResult, error) {
	if e := validGroupID(ctx, r.GroupID); e != nil {
		return RawResult{}, e
	}
	if r.AutoOpen < 0 || r.AutoOpen > 1 || r.CustomSidebar < 0 || r.CustomSidebar > 1 {
		return RawResult{}, sdkerrors.NewConfig("sidebar", "flags must be 0 or 1")
	}
	t, e := s.tokens.Token(ctx)
	if e != nil {
		return RawResult{}, e
	}
	raw, e := s.transport.PutJSON(ctx, "/im/group/sidebar", r, t)
	if e != nil {
		return RawResult{}, e
	}
	if e = success(raw); e != nil {
		return RawResult{}, e
	}
	return RawResult{raw}, nil
}
func (s *GroupService) AddChatTab(ctx context.Context, r AddChatTabRequest) (RawResult, error) {
	if e := validGroupID(ctx, r.ChatID); e != nil {
		return RawResult{}, e
	}
	if strings.TrimSpace(r.TabName) == "" || strings.TrimSpace(r.TabLink) == "" {
		return RawResult{}, sdkerrors.NewConfig("tab", "name and link required")
	}
	return s.call(ctx, "/robot/group/addChatTab", r)
}
func (s *GroupService) UpdateMenuVisible(ctx context.Context, r UpdateMenuVisibilityRequest) (RawResult, error) {
	if e := validGroupID(ctx, r.GroupID); e != nil {
		return RawResult{}, e
	}
	if r.CustomMenus.OperationType != "show" && r.CustomMenus.OperationType != "hide" {
		return RawResult{}, sdkerrors.NewConfig("operationType", "must be show or hide")
	}
	return s.call(ctx, "/robot/group/updateMenuVisible", r)
}
func (s *GroupService) SupportAuth(ctx context.Context, r GroupIDRequest) (RawResult, error) {
	if e := validGroupID(ctx, r.GroupID); e != nil {
		return RawResult{}, e
	}
	return s.call(ctx, "/robot/group/supportAuth", r)
}
func (s *GroupService) CancelAuth(ctx context.Context, r GroupIDRequest) (RawResult, error) {
	if e := validGroupID(ctx, r.GroupID); e != nil {
		return RawResult{}, e
	}
	return s.call(ctx, "/robot/group/cancelAuth", r)
}
func (s *GroupService) SetManagers(ctx context.Context, r SetManagersRequest) (RawResult, error) {
	if e := validGroupID(ctx, r.GroupID); e != nil {
		return RawResult{}, e
	}
	if len(r.UserEmails)+len(r.RobotAgentIDs) == 0 || len(r.UserEmails)+len(r.RobotAgentIDs) > 19 {
		return RawResult{}, sdkerrors.NewConfig("managers", "must contain 1 to 19 entries")
	}
	// The route contract (and Node/Java SDKs) requires both manager arrays on
	// the wire. In particular, a user-only update must send
	// robotAgentIds: [] rather than silently omitting that field.
	users := append([]string(nil), r.UserEmails...)
	robots := append([]int64(nil), r.RobotAgentIDs...)
	if users == nil {
		users = []string{}
	}
	if robots == nil {
		robots = []int64{}
	}
	wire := struct {
		GroupID       int64    `json:"groupId"`
		UserEmails    []string `json:"userEmails"`
		RobotAgentIDs []int64  `json:"robotAgentIds"`
	}{GroupID: r.GroupID, UserEmails: users, RobotAgentIDs: robots}
	return s.call(ctx, "/im/group/managers/set", wire)
}
func (s *GroupService) ModifyUserRemark(ctx context.Context, r ModifyUserRemarkRequest) (RawResult, error) {
	if ctx == nil || strings.TrimSpace(r.ToUserID) == "" || strings.TrimSpace(r.GroupID) == "" || strings.TrimSpace(r.Remark) == "" {
		return RawResult{}, sdkerrors.NewConfig("remark", "user, group, and remark required")
	}
	// The public input remains an email-or-uuap string, while this route's wire
	// contract requires the UUAP prefix rather than a full email address.
	wire := r
	wire.ToUserID = strings.SplitN(strings.TrimSpace(r.ToUserID), "@", 2)[0]
	if wire.ToUserID == "" {
		return RawResult{}, sdkerrors.NewConfig("toUserID", "must contain a uuap prefix")
	}
	return s.call(ctx, "/im/group/modifyUserRemark", wire)
}

type ShortcutCommand struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}
type ShortcutCommandGroup struct {
	Type     int               `json:"type"`
	Commands []ShortcutCommand `json:"commands"`
}
type FollowUser struct {
	UserID     string `json:"userId"`
	IsFollow   bool   `json:"isFollow"`
	FollowTime string `json:"followTime"`
}

func (s *RobotService) call(ctx context.Context, route string, body any) (RawResult, error) {
	return (&GroupService{transport: s.transport, tokens: s.tokens}).call(ctx, route, body)
}
func (s *RobotService) callShortcutCommands(ctx context.Context, route string, body any) (RawResult, error) {
	return (&GroupService{transport: s.transport, tokens: s.tokens}).callWithResponseValidator(ctx, route, body, shortcutCommandSuccess)
}
func (s *RobotService) GetInfo(ctx context.Context) (RawResult, error) {
	return s.call(ctx, "/imRobot/detail", map[string]any{})
}
func validCommands(c []ShortcutCommandGroup) error {
	for _, g := range c {
		if g.Type < 1 || g.Type > 4 {
			return sdkerrors.NewConfig("commands", "groups must have a supported type")
		}
		for _, v := range g.Commands {
			if strings.TrimSpace(v.Name) == "" || strings.TrimSpace(v.Description) == "" || len([]rune(v.Name)) > 100 || len([]rune(v.Description)) > 100 {
				return sdkerrors.NewConfig("commands", "name and description must be 1..100 characters")
			}
		}
	}
	return nil
}
func (s *RobotService) GetShortcutCommands(ctx context.Context) (RawResult, error) {
	return s.callShortcutCommands(ctx, "/robot/commands/get", map[string]any{})
}
func (s *RobotService) SetShortcutCommands(ctx context.Context, c []ShortcutCommandGroup) (RawResult, error) {
	if e := validCommands(c); e != nil {
		return RawResult{}, e
	}
	return s.callShortcutCommands(ctx, "/robot/commands/set", map[string]any{"all_commands": c})
}
func (s *RobotService) AppendShortcutCommands(ctx context.Context, c []ShortcutCommandGroup) (RawResult, error) {
	if e := validCommands(c); e != nil {
		return RawResult{}, e
	}
	return s.callShortcutCommands(ctx, "/robot/commands/append", map[string]any{"all_commands": c})
}
func (s *RobotService) GetUserFollowStatus(ctx context.Context, ids []string) ([]FollowUser, error) {
	if ctx == nil || len(ids) == 0 || len(ids) > 100 {
		return nil, sdkerrors.NewConfig("userIDs", "must contain 1 to 100 users")
	}
	for _, id := range ids {
		if strings.TrimSpace(id) == "" {
			return nil, sdkerrors.NewConfig("userIDs", "must not contain blank user")
		}
	}
	v, e := s.call(ctx, "/app/agent/isFollow", map[string]any{"userids": ids})
	if e != nil {
		return nil, e
	}
	var w struct {
		UserList []struct {
			UserID     string `json:"userid"`
			IsFollow   bool   `json:"isFollow"`
			FollowTime string `json:"followTime"`
		} `json:"userlist"`
		Data struct {
			UserList []struct {
				UserID     string `json:"userid"`
				IsFollow   bool   `json:"isFollow"`
				FollowTime string `json:"followTime"`
			} `json:"userlist"`
		} `json:"data"`
	}
	if e = json.Unmarshal(v.raw, &w); e != nil {
		return nil, sdkerrors.NewMalformed("follow response invalid", v.raw, e)
	}
	x := w.UserList
	if len(x) == 0 {
		x = w.Data.UserList
	}
	out := make([]FollowUser, len(x))
	for i, u := range x {
		out[i] = FollowUser{u.UserID, u.IsFollow, u.FollowTime}
	}
	return out, nil
}
func (s *RobotService) IsUserFollowing(ctx context.Context, id string) (bool, error) {
	x, e := s.GetUserFollowStatus(ctx, []string{id})
	if e != nil {
		return false, e
	}
	if len(x) != 1 {
		return false, sdkerrors.NewMalformed("follow response incomplete", nil, nil)
	}
	return x[0].IsFollow, nil
}

var _ = http.MethodPost
