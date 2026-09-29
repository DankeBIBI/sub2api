package dola

import "strings"

// dolaPassportAuthStatusKey 是 06-successful-call.md §4.2 里判定风控态的 cookie 键。
const dolaPassportAuthStatusKey = "passport_auth_status_ss"

// DolaCookieRiskState 描述 cookie 的「应用层风控态」。
//
// 为什么必须单独判这一关:风控态的 cookie **登录态探测会通过**
// (`x-tt-agw-login=1`),但 completion 会在 0 秒被上游拒(710022002)。
// 也就是说探测「通过」并不代表能出片 —— 只有 passport_auth_status_ss
// 这一个字段能提前把它认出来,否则表现为"账号 active、每次生成都失败",
// 极难排查(见 06 §1.1 三态对照表)。
type DolaCookieRiskState string

const (
	// DolaRiskClean 二级身份完整(`%2C<hash>` 后段非空),可正常出片。
	DolaRiskClean DolaCookieRiskState = "clean"
	// DolaRiskControlled 风控态:后段为空 → 探测通过但生成必被拒,应换 cookie。
	DolaRiskControlled DolaCookieRiskState = "risk_controlled"
	// DolaRiskUnknown 没有该键或形态不认识 —— 不做判定,避免把好 cookie 误杀。
	DolaRiskUnknown DolaCookieRiskState = "unknown"
)

// DolaCookieRisk 按 06 §4.2 判定 cookie 的风控态,同时返回原始字段值供后台展示。
//
// 实测三种形态:
//
//	`f588…%2C,a732…`   → clean
//	`f588…%2C,`        → risk_controlled(后段空)
//	`f588…%2C%2C`      → risk_controlled(双重空)
//
// 注意 `%2C` 是**编码后的**逗号,真实存在的分隔符是后面那个裸逗号;所以要先
// 把 `%2C` 解成逗号再切分,否则 `%2C%2C` 这种形态根本切不出来。
func DolaCookieRisk(cookie string) (DolaCookieRiskState, string) {
	raw := cookieField(cookie, dolaPassportAuthStatusKey)
	if raw == "" {
		return DolaRiskUnknown, ""
	}
	decoded := strings.NewReplacer("%2C", ",", "%2c", ",").Replace(raw)
	parts := strings.Split(decoded, ",")
	if len(parts) < 2 {
		// 完全没有逗号 → 形态与文档描述不符,不做判定。
		return DolaRiskUnknown, raw
	}
	if strings.TrimSpace(parts[len(parts)-1]) == "" {
		return DolaRiskControlled, raw
	}
	return DolaRiskClean, raw
}

// DolaRiskNote 返回给后台/接口展示的一句人话,unknown 时返回空串。
func DolaRiskNote(state DolaCookieRiskState) string {
	switch state {
	case DolaRiskControlled:
		return "cookie 处于风控态(passport_auth_status_ss 第二段为空):登录态探测会通过,但生成会被上游直接拒(710022002)。请在浏览器重新登录 dola.com 后整行复制 cookie 再导一次。"
	case DolaRiskClean:
		return "cookie 二级身份完整"
	default:
		return ""
	}
}

// cookieField 从 "k=v; k2=v2" 形态的 cookie 里取某个键的值(键名不区分大小写)。
func cookieField(cookie, key string) string {
	for _, part := range strings.Split(cookie, ";") {
		name, value, found := strings.Cut(strings.TrimSpace(part), "=")
		if !found {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(name), key) {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
