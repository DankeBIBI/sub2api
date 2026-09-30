package service

// SanitizeStoredCredentials strips secrets that must never be persisted on the
// account credentials map after conversion to OAuth tokens (Grok Web SSO / password).
// Call from admin create/update/import/apply-oauth paths.
//
// Cookie is always stripped: bulk paths may pass an empty platform label, and
// session-jar residue must never sit next to OAuth tokens on any platform.
// The platform argument is retained for call-site clarity / future scrubbing.
//
// 例外：dola 平台的 cookie 是**唯一凭据**，不是 OAuth 转换后的残留。
// 它删掉后账号会被判成「凭据不完整」而永远不可调度，所以必须放行。
func SanitizeStoredCredentials(platform string, creds map[string]any) map[string]any {
	if creds == nil {
		return nil
	}

	// dola 靠浏览器登录态 cookie 鉴权，剥掉等于删号。
	if platform == PlatformDola {
		return creds
	}

	for _, key := range []string{
		"password", "sso_token", "sso", "sso-rw", "clearTextPassword", "cookie",
	} {
		delete(creds, key)
	}

	return creds
}
