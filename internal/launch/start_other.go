//go:build !windows

package launch

import "context"

// Start сохраняет прежний Unix bootstrap: Server отсутствует, forwarded=false.
// ctx/profile/request не используются; Windows handoff не меняет Unix session policy.
func Start(ctx context.Context, profile string, request Request) (*Server, bool, error) {
	return nil, false, nil
}
