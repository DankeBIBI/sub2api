package dola

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// 这一组直接对应 06-successful-call.md §4.2 的形态表。
//
// 为什么值得单独锁：风控态 cookie 的**探测**会通过
// （x-tt-agw-login=1），但 completion 会在 0 秒被上游拒（710022002）。
// 判错的后果两边都很难排查：
//   - 把风控当 clean → 账号显示 active，用户每次生成都失败
//   - 把 clean 当风控 → 好 cookie 被误杀，额度白白浪费
func TestDolaCookieRiskMatchesDoc(t *testing.T) {
	cases := []struct {
		name  string
		value string
		want  DolaCookieRiskState
	}{
		{
			// 06 §4.2 第一行：完整二级身份。
			name:  "完整二级身份",
			value: "f588f838687578ec933236d6a53af94c%2Ca732e70fdb0c41443b22d0519e7406d1",
			want:  DolaRiskClean,
		},
		{
			// 06 §4.2 第二行：逗号后为空 → 风控态。
			name:  "逗号后为空",
			value: "f588f838687578ec933236d6a53af94c%2C,",
			want:  DolaRiskControlled,
		},
		{
			// 06 §4.2 第三行：双重 %2C，同样判风控。
			// 这个形态最容易写错 —— %2C 必须先解码成逗号才切得出来。
			name:  "双重编码逗号",
			value: "f588f838687578ec933236d6a53af94c%2C%2C",
			want:  DolaRiskControlled,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cookie := "sessionid=abc; passport_auth_status_ss=" + tc.value + "; ttwid=xyz"
			state, raw := DolaCookieRisk(cookie)
			require.Equal(t, tc.want, state, tc.name)
			// 原始字段值要原样带回，供后台展示当前值。
			require.Equal(t, tc.value, raw, tc.name)
		})
	}
}

func TestDolaCookieRiskOnFullCookie(t *testing.T) {
	// 06 §4.1 的必带键齐全 + §4.2 完整二级身份 = 可正常出片。
	const full = "sessionid=a1b2c3d4e5f6; sid_guard=11223344; " +
		"sessionid_ss=a1b2c3d4e5f6; passport_auth_status_ss=f588%2Ca732e70f; " +
		"uid_tt_ss=0011223344556677; odin_tt=ffeeddccbbaa9988; ttwid=7d7f47bb; msToken=x"

	state, _ := DolaCookieRisk(full)
	require.Equal(t, DolaRiskClean, state)
}

func TestDolaCookieRiskUnknownWhenKeyAbsent(t *testing.T) {
	// 缺该键时必须判 unknown 而不是 controlled：
	// 误判成风控会把好 cookie 静默丢弃，账号永远不出片。
	state, raw := DolaCookieRisk("sessionid=abc; sid_guard=def")
	require.Equal(t, DolaRiskUnknown, state)
	require.Equal(t, "", raw)
}

func TestDolaCookieRiskUnknownOnUnrecognizedShape(t *testing.T) {
	// 完全没有逗号的形态与文档描述不符，不做判定。
	// 宁可放过让上游拒，也不能凭猜判死一个好 cookie。
	state, raw := DolaCookieRisk("passport_auth_status_ss=f588f838687578ec933236d6a53af94c")
	require.Equal(t, DolaRiskUnknown, state)
	require.Equal(t, "f588f838687578ec933236d6a53af94c", raw)
}

func TestDolaCookieRiskHandlesLowercaseEncoding(t *testing.T) {
	// 浏览器复制出来的 %2c 可能是小写，必须同样解码。
	state, _ := DolaCookieRisk("passport_auth_status_ss=f588%2c,")
	require.Equal(t, DolaRiskControlled, state)

	state, _ = DolaCookieRisk("passport_auth_status_ss=f588%2ca732")
	require.Equal(t, DolaRiskClean, state)
}

func TestDolaCookieRiskIsCaseInsensitiveOnKeyName(t *testing.T) {
	// cookie 键名不区分大小写，SSID_sS 也要能认出来。
	state, _ := DolaCookieRisk("Passport_Auth_Status_SS=f588%2Ca732")
	require.Equal(t, DolaRiskClean, state)
}

func TestDolaCookieRiskIgnoresSubstringKeys(t *testing.T) {
	// 回归：之前用 strings.Contains(cookie, key) 取值，
	// 遇到 `x_passport_auth_status_ss_backup=` 这类同后缀键会取错值。
	const cookie = "x_passport_auth_status_ss_backup=f588%2C,"

	state, _ := DolaCookieRisk(cookie)
	require.Equal(t, DolaRiskUnknown, state, "同后缀的其它键不该被误认成目标键")
}

func TestDolaRiskNote(t *testing.T) {
	// 风控态必须给出可操作指引：只说"不行"用户没法自助。
	require.Contains(t, DolaRiskNote(DolaRiskControlled), "重新登录")
	require.Contains(t, DolaRiskNote(DolaRiskControlled), "710022002")
	require.NotEmpty(t, DolaRiskNote(DolaRiskClean))
	// unknown 不该编造原因，空串即可。
	require.Equal(t, "", DolaRiskNote(DolaRiskUnknown))
}

func TestCookieField(t *testing.T) {
	cookie := "a=1; sessionid=abc;  spaced = value  ; malformed; b=2"

	require.Equal(t, "abc", cookieField(cookie, "sessionid"))
	// 键名大小写不敏感。
	require.Equal(t, "abc", cookieField(cookie, "SESSIONID"))
	// 值两侧空白要去掉。
	require.Equal(t, "value", cookieField(cookie, "spaced"))
	// 缺键返回空串而不是 panic。
	require.Equal(t, "", cookieField(cookie, "missing"))
	// 缺等号的畸形片段要跳过，不能让整条 cookie 取不到值。
	require.Equal(t, "abc", cookieField(cookie, "sessionid"))
}
