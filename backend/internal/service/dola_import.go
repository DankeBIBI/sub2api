package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/provider/dola"
)

// dolaPendingCheckTimeout 是导入后异步探测的上限。
// 探测只调 /im/chain/recent_conv（轻量接口），90s 足够；
// 超时按「可用」处理而不是判死。
const dolaPendingCheckTimeout = 90 * time.Second

// ErrDolaCheckNotFound 表示指定 id 的 dola 账号不存在。
var ErrDolaCheckNotFound = errors.New("dola: 账号不存在")

// DolaImportInput 是一次 cookie 导入的入参。
type DolaImportInput struct {
	// AccountID 非空表示更新已有账号（覆盖 cookie，沿用原设备身份）。
	// 换账号时传空。
	AccountID int64
	// Cookie 是浏览器登录态 cookie 串。
	Cookie string
	// Region 沿用原账号的区域；空则用默认 HK。
	Region string
	// ProxyURL 账号级代理；空则用平台级。
	ProxyURL string
}

// DolaCheckResult 是一次账号检测的结果。
type DolaCheckResult struct {
	// LoggedIn 是登录态探测结果。
	LoggedIn bool
	// RemainingQuota 是上游返回的今日剩余额度，-1 表示未解析到。
	RemainingQuota int
	// RiskState 是风控态判定结果。
	RiskState dola.DolaCookieRiskState
	// RiskNote 是给管理员看的一句人话（无风险时为空）。
	RiskNote string
	// Note 是本次检测的补充说明（如探测失败原因）。
	Note string
}

// DolaImportResult 是一次 cookie 导入后应写入账号的凭据与标记。
type DolaImportResult struct {
	// Cookie 是清洗后的登录态 cookie 串。
	Cookie string
	// Device 是服务端生成的设备身份（更新时沿用原账号的）。
	Device dola.Device
	// RiskState 是风控态判定。
	RiskState dola.DolaCookieRiskState
	// RiskNote 是给管理员看的一句人话（干净 cookie 时为空）。
	RiskNote string
	// ProxyURL 是账号级代理（可空）。
	ProxyURL string
	// AccountID 是更新的账号 id；新导入时为 0。
	AccountID int64
}

// Usable 判断该账号是否可以用于生成。
func (r DolaCheckResult) Usable() bool {
	return r.LoggedIn && r.RiskState != dola.DolaRiskControlled
}

// DolaImportCookie 导入/更新一个 dola 账号（服务端生成设备指纹）。
//
// 与「管理员手填设备指纹」的区别：image2api 的形态是管理员只贴 cookie，
// 设备身份由服务端生成。这里保持一致 —— 让管理员去浏览器抓四个 19 位数字
// 既不现实也易错。
//
// 关键点：**更新同一账号时必须沿用原设备身份**。换一套 device 相当于
// 「同一账号换了一台新浏览器」，反而更容易触发风控。
func (s *DolaVideoService) ImportCookie(
	ctx context.Context,
	in DolaImportInput,
) (*DolaImportResult, error) {
	cookie := cleanDolaCookie(in.Cookie)
	if cookie == "" {
		return nil, errors.New("dola: cookie 不能为空")
	}

	if !dola.IsDolaCookie(cookie) {
		return nil, errors.New("dola: 不是有效的 dola cookie（需含 sessionid 与 sid_guard）")
	}

	device, err := s.resolveImportDevice(ctx, in)
	if err != nil {
		return nil, err
	}

	// §4.2：导入时先判风控态。这个状态探测不出来（探测会通过），
	// 但生成必被拒，是最耗时的一类失败。落库时标出来，后台一眼能看到。
	risk, _ := dola.DolaCookieRisk(cookie)

	return &DolaImportResult{
		Cookie:    cookie,
		Device:    device,
		RiskState: risk,
		RiskNote:  dola.DolaRiskNote(risk),
		ProxyURL:  strings.TrimSpace(in.ProxyURL),
		AccountID: in.AccountID,
	}, nil
}

// resolveImportDevice 解析导入时使用的设备身份。
//
// 已有账号 → 沿用原设备（除非显式给了新值）。
// 新账号   → 生成一套新的。
func (s *DolaVideoService) resolveImportDevice(
	ctx context.Context,
	in DolaImportInput,
) (dola.Device, error) {
	region := strings.TrimSpace(in.Region)

	if in.AccountID > 0 {
		acc, err := s.GetAccountByID(ctx, in.AccountID)
		if err != nil {
			return dola.Device{}, fmt.Errorf("%w: account=%d", ErrDolaCheckNotFound, in.AccountID)
		}

		existing, ok := acc.DolaDevice()
		if ok && existing.Region != "" && region == "" {
			region = existing.Region
		}
	}

	// 空 region 会被 NewDevice 兜底成 HK。
	return dola.NewDevice(region), nil
}

// CheckAccount 对一个 dola 账号做登录态探测。
//
// 语义（与 image2api 一致）：
//   - 探测失败（网络/网关抖动）→ 按「可用」处理，不误杀账号
//   - 探测明确回游客态       → 判不可用（cookie 确实失效）
//   - 探测通过但处于风控态   → 判不可用（06 §4.2，生成必被拒）
func (s *DolaVideoService) CheckAccount(ctx context.Context, accountID int64) (DolaCheckResult, error) {
	acc, err := s.GetAccountByID(ctx, accountID)
	if err != nil {
		return DolaCheckResult{}, fmt.Errorf("%w: account=%d", ErrDolaCheckNotFound, accountID)
	}

	cookie := acc.GetDolaCookie()
	if cookie == "" {
		return DolaCheckResult{}, errors.New("dola: 账号没有 cookie")
	}

	device, ok := acc.DolaDevice()
	if !ok {
		return DolaCheckResult{}, errors.New("dola: 账号设备指纹不完整")
	}

	risk, _ := dola.DolaCookieRisk(cookie)
	result := DolaCheckResult{
		LoggedIn:       true,
		RemainingQuota: -1,
		RiskState:      risk,
		RiskNote:       dola.DolaRiskNote(risk),
	}

	callCtx, cancel := context.WithTimeout(ctx, dolaPendingCheckTimeout)
	defer cancel()

	loggedIn, remaining, err := s.clientForAccount(ctx, acc).ProbeSession(callCtx, cookie, device)
	if err != nil {
		// 网络/风控页类错误不该误杀账号：保持 LoggedIn=true 并附上说明。
		result.Note = "探测失败（按可用处理）：" + err.Error()

		return result, nil
	}

	result.LoggedIn = loggedIn
	if remaining >= 0 {
		result.RemainingQuota = remaining
	}

	if !loggedIn {
		result.Note = "cookie 处于游客态（未登录或已过期）"
	}

	return result, nil
}

// StartPendingCheck 异步探测一个账号，把结果落到 extra 供后台展示。
//
// 为什么要后台异步：探测要 1-3 秒且会走代理，放在导入请求里会拖慢响应；
// 放在同步路径里又会让「网络抖动」直接变成创建失败。
func (s *DolaVideoService) StartPendingCheck(accountID int64) {
	base := context.WithoutCancel(context.Background())

	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("dola: 账号探测 panic", "account_id", accountID, "panic", r)
			}
		}()

		ctx, cancel := context.WithTimeout(base, dolaPendingCheckTimeout)
		defer cancel()

		result, err := s.CheckAccount(ctx, accountID)
		if err != nil {
			slog.Warn("dola: 账号探测失败", "account_id", accountID, "err", err)
			return
		}

		if err := s.persistCheckResult(ctx, accountID, result); err != nil {
			slog.Warn("dola: 写回探测结果失败", "account_id", accountID, "err", err)
		}
	}()
}

// dolaExtraKeyProbeAt 是探测时刻在 extra 里的键。
const dolaExtraKeyProbeAt = "dola_probed_at"

// dolaExtraKeyLoggedIn 是登录态结果在 extra 里的键。
const dolaExtraKeyLoggedIn = "dola_logged_in"

// dolaExtraKeyRiskState 是风控态在 extra 里的键。
const dolaExtraKeyRiskState = "dola_risk_state"

// dolaExtraKeyRiskNote 是风控提示在 extra 里的键。
const dolaExtraKeyRiskNote = "dola_risk_note"

// dolaExtraKeyCheckNote 是探测补充说明在 extra 里的键。
const dolaExtraKeyCheckNote = "dola_check_note"

// dolaExtraKeyQuota 是缓存的今日剩余额度在 extra 里的键。
const dolaExtraKeyQuota = "dola_cached_quota"

// dolaAccountExtraWriter 写回账号探测结果的最小依赖面。
type dolaAccountExtraWriter interface {
	UpdateDolaCheckResult(ctx context.Context, accountID int64, extra map[string]any) error
}

// persistCheckResult 把探测结果写回账号 extra，供后台展示。
//
// 刻意不根据结果改账号状态：探测失败已经按「可用」处理，
// 而「游客态」也不能直接 disable —— cookie 可能在几分钟后恢复。
// 只记录事实，让管理员自己判断。
func (s *DolaVideoService) persistCheckResult(ctx context.Context, accountID int64, result DolaCheckResult) error {
	writer, ok := s.store.(dolaAccountExtraWriter)
	if !ok {
		return errors.New("dola: 存储未实现探测结果写回")
	}

	extra := map[string]any{
		dolaExtraKeyProbeAt:   time.Now().Unix(),
		dolaExtraKeyLoggedIn:  result.LoggedIn,
		dolaExtraKeyRiskState: string(result.RiskState),
	}
	if result.RiskNote != "" {
		extra[dolaExtraKeyRiskNote] = result.RiskNote
	}
	if result.Note != "" {
		extra[dolaExtraKeyCheckNote] = result.Note
	}
	if result.RemainingQuota >= 0 {
		extra[dolaExtraKeyQuota] = result.RemainingQuota
	}

	return writer.UpdateDolaCheckResult(ctx, accountID, extra)
}

// DolaCredentialsFromImport 把导入结果转成可入库的 credentials。
//
// 设备指纹由服务端生成（管理员只贴 cookie），这是与 image2api 一致的形态。
func DolaCredentialsFromImport(result *DolaImportResult) map[string]any {
	if result == nil {
		return map[string]any{}
	}

	credentials := map[string]any{
		dolaCredentialCookie:   result.Cookie,
		dolaCredentialDeviceID: result.Device.DeviceID,
		dolaCredentialWebID:    result.Device.WebID,
		dolaCredentialTeaUUID:  result.Device.TeaUUID,
		dolaCredentialWebTabID: result.Device.WebTabID,
		dolaCredentialRegion:   result.Device.Region,
	}
	if result.ProxyURL != "" {
		credentials[dolaCredentialProxyURL] = result.ProxyURL
	}

	// 风控态落进凭据，账号创建时就能在后台看到提示。
	if result.RiskState != "" {
		credentials[dolaCredentialRiskState] = string(result.RiskState)
	}
	if result.RiskNote != "" {
		credentials[dolaCredentialRiskNote] = result.RiskNote
	}

	return credentials
}

// cleanDolaCookie 清洗粘贴的 cookie。
//
// 管理员常常直接复制整条请求头（带 "Cookie: " 前缀）或从 JSON 里取值，
// 这些杂质会让 IsDolaCookie 判定失败。
func cleanDolaCookie(raw string) string {
	value := strings.TrimSpace(raw)
	if value == "" {
		return ""
	}

	// 去掉 "Cookie:" / "cookie:" 前缀
	if idx := strings.Index(value, ":"); idx > 0 && idx < 12 {
		prefix := strings.ToLower(strings.TrimSpace(value[:idx]))
		if prefix == "cookie" {
			value = value[idx+1:]
		}
	}

	value = strings.TrimSpace(value)
	// 去掉首尾引号（从 JSON 里复制常见）
	value = strings.Trim(value, `"'`)

	// 折叠换行：多行粘贴时 \r\n 会插在字段之间
	value = strings.ReplaceAll(value, "\r\n", "; ")
	value = strings.ReplaceAll(value, "\n", "; ")
	value = strings.ReplaceAll(value, "\r", "; ")

	return strings.TrimSpace(value)
}
