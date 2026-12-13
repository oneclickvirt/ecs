//go:build ecs_public

package utils

import "context"

// SecurityForAddresses keeps public source builds independent of private providers.
func SecurityForAddresses(_ context.Context, _ NetCheckResult, _, _, language string) string {
	if language == "zh" {
		return "当前构建未包含 IP 质量检测组件。\n"
	}
	return "IP quality checks are unavailable in this build.\n"
}
