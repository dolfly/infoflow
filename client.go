package infoflow

import (
	"net/http"
	"time"

	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/events"
	infows "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/websocket"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/internal/auth"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/internal/transport"
)

// Client is the InfoFlow SDK facade. IM contains messaging capabilities.
type Client struct {
	Bot               BotScope
	User              UserScope
	UserAuthorization UserAuthService
	config            runtimeConfig
}

// BotScope groups capabilities invoked with the Bot/App identity.
type BotScope struct {
	IM        IMService
	Robot     RobotService
	Events    *events.Dispatcher
	Webhook   WebhookService
	WebSocket WebSocketService
}

// UserScope groups capabilities invoked with a User/Robot2C/UGate identity.
type UserScope struct {
	IM       UserIMService
	Calendar UserCalendarService
	Meeting  UserMeetingService
}

// IMService groups instant-messaging domains.
type IMService struct {
	Message MessageService
	Group   GroupService
}

type clientOptions struct {
	now func() time.Time
}

// NewClient validates and copies configuration, then assembles the SDK
// runtime. It performs no network request.
func NewClient(cfg Config) (*Client, error) {
	return newClientWithOptions(cfg, clientOptions{now: time.Now})
}

func newClientWithOptions(cfg Config, options clientOptions) (*Client, error) {
	normalized, err := normalizeConfig(cfg)
	if err != nil {
		return nil, err
	}
	now := options.now
	if now == nil {
		now = time.Now
	}
	transportClient := transport.New(
		normalized.baseURL,
		normalized.connectTimeout,
		normalized.requestTimeout,
		normalized.httpClient,
	)
	tokens := auth.NewTokenManager(
		transportClient,
		normalized.appKey,
		normalized.appSecret,
		normalized.tokenRefreshSkew,
		now,
	)
	message := MessageService{
		transport:  transportClient,
		tokens:     tokens,
		messageIDs: &clientMessageIDGenerator{now: now},
	}
	group := GroupService{transport: transportClient, tokens: tokens}
	robot := RobotService{transport: transportClient, tokens: tokens, logIDs: &clientMessageIDGenerator{now: now}}
	dispatcher := events.NewDispatcher(events.Options{
		Observer: normalized.realtime.resolvedObserver(),
		OnError:  normalized.realtime.OnError,
		Now:      now,
	})
	logIDs := &clientMessageIDGenerator{now: now}
	personalLogIDs := &clientMessageIDGenerator{now: now}
	robot2cProfile := newUserProfile(personalBase(normalized.personal.Robot2CBaseURL, DefaultRobot2CBaseURL), normalized, tokens, normalized.personal, personalLogIDs)
	calendarProfile := newUserProfile(personalBase(normalized.personal.CalendarBaseURL, DefaultUserCalendarBaseURL), normalized, tokens, normalized.personal, personalLogIDs)
	meetingProfile := newUserProfile(personalBase(normalized.personal.MeetingBaseURL, DefaultUserMeetingBaseURL), normalized, tokens, normalized.personal, personalLogIDs)
	webhookService := WebhookService{
		dispatcher: dispatcher,
		transport:  transportClient,
		tokens:     tokens,
		logIDs:     logIDs,
		realtime:   normalized.realtime,
	}
	websocketService := WebSocketService{
		dispatcher: dispatcher,
		transport:  transportClient,
		tokens:     tokens,
		logIDs:     logIDs,
		realtime:   normalized.realtime,
		appKey:     normalized.appKey,
		appSecret:  normalized.appSecret,
		httpClient: normalized.httpClient,
		dialerFactory: func(httpClient *http.Client) infows.Dialer {
			return infows.NewCoderDialer(httpClient)
		},
	}
	return &Client{
		Bot: BotScope{
			IM: IMService{Message: message, Group: group}, Robot: robot,
			Events: dispatcher, Webhook: webhookService, WebSocket: websocketService,
		},
		User: UserScope{
			IM:       UserIMService{Message: UserMessageService{profile: robot2cProfile}},
			Calendar: UserCalendarService{profile: calendarProfile, hubProfile: meetingProfile},
			Meeting:  UserMeetingService{profile: meetingProfile},
		},
		UserAuthorization: UserAuthService{profile: robot2cProfile},
		config:            normalized,
	}, nil
}
