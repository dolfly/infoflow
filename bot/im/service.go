package im

import (
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/dynamiccard"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/robot"
)

// Service groups the Bot instant-messaging capabilities.
type Service struct {
	Message     MessageService
	Group       GroupService
	File        FileService
	Menu        robot.MenuService
	DynamicCard dynamiccard.Service
}
