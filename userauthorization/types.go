// Package userauthorization contains the public contracts for managing the
// cross-identity authorization relationship used by User scope calls.
package userauthorization

type ListRequest struct {
	InstanceID, Status, PageToken string
	ST, PageSize                  int
}

type GrantRequest struct {
	InstanceID  string   `json:"instanceId"`
	User        string   `json:"user"`
	Permissions []string `json:"permissions"`
	ExpiredDays int      `json:"expiredDays"`
}

type RevokeRequest struct {
	InstanceID string `json:"instanceId"`
	User       string `json:"user"`
}
