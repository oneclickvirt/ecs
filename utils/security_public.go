//go:build ecs_public

package utils

import "context"

// SecurityForAddresses leaves the existing empty-section text to the renderer
// when the public source is built without private quality providers.
func SecurityForAddresses(_ context.Context, _ NetCheckResult, _, _, _ string) string {
	return ""
}
