//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSanitizeStoredCredentialsKeepsDolaCookie(t *testing.T) {
	// 回归：dola 的 cookie 是唯一凭据。之前 sanitize 无条件删 "cookie" 键，
	// 导致导入成功的账号在库里没有 cookie，提交时一律被判
	// 「凭据不完整」而永远不可调度。
	creds := map[string]any{
		"cookie":    "sessionid=a; sid_guard=b",
		"device_id": "123",
		"region":    "HK",
	}

	got := SanitizeStoredCredentials(PlatformDola, creds)

	require.Equal(t, "sessionid=a; sid_guard=b", got["cookie"])
	require.Equal(t, "123", got["device_id"])
}

func TestSanitizeStoredCredentialsStripsCookieForOtherPlatforms(t *testing.T) {
	// 其它平台仍要剥 cookie：那是 OAuth 转换后的 session 残留。
	creds := map[string]any{
		"cookie":   "sessionid=a",
		"password": "p",
		"api_key":  "k",
	}

	got := SanitizeStoredCredentials(PlatformAnthropic, creds)

	require.NotContains(t, got, "cookie")
	require.NotContains(t, got, "password")
	require.Equal(t, "k", got["api_key"])
}

func TestSanitizeStoredCredentialsHandlesNil(t *testing.T) {
	require.Nil(t, SanitizeStoredCredentials(PlatformDola, nil))
	require.Nil(t, SanitizeStoredCredentials(PlatformAnthropic, nil))
}
