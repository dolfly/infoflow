// Package bot owns capabilities invoked with the Bot/App identity.
package bot

import (
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/calendar"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/events"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/im"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/meeting"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/robot"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/webhook"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/websocket"
)

type Scope struct {
	Calendar       calendar.Service
	IM             im.Service
	Meeting        meeting.Service
	MessageSummary im.MessageSummaryService
	Robot          robot.Service
	Events         *events.Dispatcher
	Webhook        webhook.Service
	WebSocket      websocket.Service
}
