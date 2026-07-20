package auth

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/internal/envelope"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/internal/sdkerrors"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/internal/transport"
)

type TokenManager struct {
	transport   *transport.Client
	appKey      string
	appSecret   string
	refreshSkew time.Duration
	now         func() time.Time

	mu        sync.Mutex
	token     string
	expiresAt time.Time
}

func NewTokenManager(
	transportClient *transport.Client,
	appKey string,
	appSecret string,
	refreshSkew time.Duration,
	now func() time.Time,
) *TokenManager {
	return &TokenManager{
		transport:   transportClient,
		appKey:      appKey,
		appSecret:   appSecret,
		refreshSkew: refreshSkew,
		now:         now,
	}
}

func (m *TokenManager) Token(ctx context.Context) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := m.now()
	if m.token != "" && now.Add(m.refreshSkew).Before(m.expiresAt) {
		return m.token, nil
	}
	token, expiresAt, err := m.fetch(ctx, now)
	if err != nil {
		return "", err
	}
	m.token = token
	m.expiresAt = expiresAt
	return token, nil
}

type tokenRequest struct {
	AppKey    string `json:"app_key"`
	AppSecret string `json:"app_secret"`
}

type tokenData struct {
	AppAccessToken string `json:"app_access_token"`
	Expire         int64  `json:"expire"`
}

func (m *TokenManager) fetch(ctx context.Context, now time.Time) (string, time.Time, error) {
	digest := md5.Sum([]byte(m.appSecret))
	raw, err := m.transport.PostJSON(ctx, "/auth/app_access_token", tokenRequest{
		AppKey:    m.appKey,
		AppSecret: strings.ToLower(hex.EncodeToString(digest[:])),
	}, "")
	if err != nil {
		return "", time.Time{}, err
	}
	env, err := envelope.Decode(raw)
	if err != nil {
		return "", time.Time{}, err
	}
	if env.Code != "ok" {
		return "", time.Time{}, sdkerrors.NewAuth(env.Code, env.Message, raw)
	}
	var data tokenData
	if err := json.Unmarshal(env.Data, &data); err != nil {
		return "", time.Time{}, sdkerrors.NewMalformed("authentication data is invalid", raw, err)
	}
	if strings.TrimSpace(data.AppAccessToken) == "" || data.Expire <= 0 {
		return "", time.Time{}, sdkerrors.NewMalformed("authentication data is incomplete", raw, nil)
	}
	return data.AppAccessToken, now.Add(time.Duration(data.Expire) * time.Second), nil
}
