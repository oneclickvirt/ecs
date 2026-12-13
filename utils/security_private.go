//go:build !ecs_public

package utils

import (
	"context"

	"github.com/oneclickvirt/security/network"
)

// SecurityForAddresses keeps the report format shared with the standalone
// checker and fills only the missing egress addresses for this run.
func SecurityForAddresses(ctx context.Context, preCheck NetCheckResult, ipv4, ipv6, language string) string {
	ipv4, ipv6 = FillPublicIPs(ctx, preCheck, ipv4, ipv6)
	return network.SecurityForAddresses(ipv4, ipv6, language)
}
