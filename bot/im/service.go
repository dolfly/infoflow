package im

// Service groups the Bot instant-messaging capabilities.
type Service struct {
	Message MessageService
	Group   GroupService
}
