package infoflow

import (
	"net/http"
	"time"

	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/events"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/internal/auth"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/internal/transport"
	infows "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/websocket"
)

// Client is the InfoFlow SDK facade. IM contains messaging capabilities.
type Client struct {
	IM        IMService
	Robot     RobotService
	Personal  PersonalService
	Events    *events.Dispatcher
	Webhook   WebhookService
	WebSocket WebSocketService
	config    runtimeConfig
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
	robot2cProfile := newPersonalProfile(personalBase(normalized.personal.Robot2CBaseURL, DefaultRobot2CBaseURL), normalized, tokens, normalized.personal, personalLogIDs)
	calendarProfile := newPersonalProfile(personalBase(normalized.personal.CalendarBaseURL, DefaultPersonalCalendarBaseURL), normalized, tokens, normalized.personal, personalLogIDs)
	meetingProfile := newPersonalProfile(personalBase(normalized.personal.MeetingBaseURL, DefaultPersonalMeetingBaseURL), normalized, tokens, normalized.personal, personalLogIDs)
	return &Client{
		IM:       IMService{Message: message, Group: group},
		Robot:    robot,
		Personal: PersonalService{Auth: PersonalAuthService{profile: robot2cProfile}, IM: PersonalIMService{Message: PersonalMessageService{profile: robot2cProfile}}, Calendar: PersonalCalendarService{profile: calendarProfile, hubProfile: meetingProfile}, Meeting: PersonalMeetingService{profile: meetingProfile}},
		Events:   dispatcher,
		Webhook: WebhookService{
			dispatcher: dispatcher,
			transport:  transportClient,
			tokens:     tokens,
			logIDs:     logIDs,
			realtime:   normalized.realtime,
		},
		WebSocket: WebSocketService{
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
		},
		config: normalized,
	}, nil
}
