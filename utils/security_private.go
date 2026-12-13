//go:build !ecs_public

package utils

import "github.com/oneclickvirt/security/network"

// SecurityForAddresses uses this run's egress identity after the hardware tests.
// A missing location or a later outage must not discard an existing address.
func SecurityForAddresses(ipv4, ipv6, language string) string {
	if ipv4 == "" && ipv6 == "" {
		return SecurityInfoCheck(language)
	}
	return network.SecurityForAddresses(ipv4, ipv6, language)
}
