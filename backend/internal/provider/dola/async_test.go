package dola

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// 这一组覆盖 SSE 解析与异步状态判定。
//
// 这里是 06 文档 §1.1 三态对照表的落地处：
//   - 干净 cookie   → 正常拿到 conversation_id
//   - 风控态 cookie → 探测过但 completion 被拒（710022002）
//   - 游客态 cookie → 拿到一段话但永远没有 creation 块
// 三种在 HTTP 层面都返回 200，**只能靠解析文本区分**。
// 判错的表现都是同一个：任务永远 in_progress，用户看不出原因。

/** 构造一段带 user_type 标记的 SSE 文本 */
func sse(userText, assistantText string) string {
	return "data: " + `{"message":{"user_type":1,"content":"` + userText + `"}}` +
		"\n\ndata: " + `{"message":{"user_type":2,"content":"` + assistantText + `"}}` + "\n\n"
}

func TestParseCompletionStreamAccepted(t *testing.T) {
	// 06 §1.1 干净态：必须拿到 conversation_id 且不报错。
	text := `data: {"conversation_id":"38417935708881681"}` + "\n\n" +
		`data: {"error_code":0,"error_msg":""}` + "\n\n"

	convID, remaining, err := parseCompletionStream(text)

	require.NoError(t, err)
	require.Equal(t, "38417935708881681", convID)
	// 没解析到额度时必须是 -1 而不是 0 —— 0 会被当成"额度用尽"。
	require.Equal(t, -1, remaining)
}

func TestParseCompletionStreamSuccessCodeNotError(t *testing.T) {
	// 回归：error_code=0 表示无错误。之前若不跳过 0，
	// 正常流会被判成临时错误，账号还会被无谓地换掉。
	text := `data: {"conversation_id":"123","error_code":0,"error_msg":""}` + "\n\n"

	convID, _, err := parseCompletionStream(text)

	require.NoError(t, err)
	require.Equal(t, "123", convID)
}

func TestParseCompletionStreamErrorCodeAfterSuccessCode(t *testing.T) {
	// 先出现 0 再出现真错误：必须取后面那个非 0 的码，
	// 不能被前面的 0 掩盖。
	text := `data: {"error_code":0}` + "\n\n" +
		`data: {"error_code":710022002,"error_msg":"当前服务访问频繁,请稍后重试"}` + "\n\n"

	_, _, err := parseCompletionStream(text)

	require.Error(t, err)
	// 710022002 是风控限流，按临时错误处理以便换号重试。
	require.True(t, errors.Is(err, ErrTemporaryUpstream), "got %v", err)
}

func TestParseCompletionStreamGuestMode(t *testing.T) {
	// 游客态：上游回一段话但没有会话确认。
	// 判成 ErrAuth 才能提示"重新登录"，否则任务永远 pending。
	_, _, err := parseCompletionStream(sse("生成视频:x", "游客模式暂不支持生成图片和视频,请登录后再试"))

	require.Error(t, err)
	require.True(t, errors.Is(err, ErrAuth), "got %v", err)
}

func TestParseCompletionStreamRefusal(t *testing.T) {
	// 内容拒答：用 refusalMarkers 里的实测原句。
	_, _, err := parseCompletionStream(
		sse("生成视频:违规内容", "我暂时无法生成你要求的内容。请尝试输入其他要求,我会尽力为你提供帮助。"))

	require.Error(t, err)
	require.True(t, errors.Is(err, ErrContentRejected), "got %v", err)
}

func TestParseCompletionStreamWeakWordingIsNotRefusal(t *testing.T) {
	// 回归：弱措辞「暂时无法生成」不收进拒答词表 ——
	// 那更可能是上游繁忙的临时失败，应走可换号重试，
	// 判成内容拒答会让好账号被白白弃用。
	_, _, err := parseCompletionStream(
		sse("生成视频:x", "抱歉,暂时无法为你生成,请稍后再试"))

	require.NoError(t, err, "弱措辞不该被判成内容拒答: %v", err)
}

func TestParseCompletionStreamQuotaSentence(t *testing.T) {
	// 额度用尽：用 quotaMarkers 里的实测原句。
	// 06 §3.2 记录 30s 成品跑完后剩余额度为 1，跑满后上游直接回额度文案。
	_, _, err := parseCompletionStream(
		sse("生成视频:x", "今天的生成次数已经达到上限,明天再来免费生成吧"))

	require.Error(t, err)
	require.True(t, errors.Is(err, ErrQuotaExhausted), "got %v", err)
}

// TestParseCompletionStreamIgnoresUserPrompt 是最容易写错的一条。
//
// 上游文案判定只看**助手消息**段。用户消息段里是提示词原文 ——
// 如果提示词本身就含"游客模式"之类措辞（比如用户要求生成一张
// "游客模式"的插画），就会被误判成游客态。
func TestParseCompletionStreamIgnoresUserPrompt(t *testing.T) {
	text := sse(`生成视频:画一个"游客模式"主题的海报`, "已为你生成好啦")

	convID, _, err := parseCompletionStream(text)

	// 助手段没有游客/拒答/额度措辞，user_type=2 也不构成拒答信号。
	require.NoError(t, err)
	require.Equal(t, "", convID)
}

func TestParseCompletionStreamQuotaFromText(t *testing.T) {
	// 额度数字按 reQuota 的真实格式：「剩余 N 个视频生成额度」。
	text := sse("生成视频:x", "生成成功啦,今日剩余 3 个视频生成额度")

	_, remaining, err := parseCompletionStream(text)

	require.NoError(t, err)
	require.Equal(t, 3, remaining)
}

func TestParseCompletionStreamQuotaWithSpaces(t *testing.T) {
	// 上游文案里数字前后可能有空格，正则要容得下。
	text := sse("生成视频:x", "今日剩余  1  个视频生成额度")

	_, remaining, err := parseCompletionStream(text)

	require.NoError(t, err)
	require.Equal(t, 1, remaining)
}

// TestIsTerminalPollError 锁异步状态机的终态判定。
//
// 判错的代价不对称：
//   - 把临时错误当终态 → 任务提前 failed，用户白等
//   - 把终态当临时错误 → 无限轮询，账号额度被白白占住
func TestIsTerminalPollError(t *testing.T) {
	// 终态：继续等也不会有产物。
	require.True(t, IsTerminalPollError(ErrAuth))
	require.True(t, IsTerminalPollError(ErrQuotaExhausted))
	require.True(t, IsTerminalPollError(ErrContentRejected))
	// 包过一层也要能判定。
	require.True(t, IsTerminalPollError(fmt.Errorf("dola: %w", ErrQuotaExhausted)))

	// 非终态：网络抖动 / 网关 5xx，重试有意义。
	require.False(t, IsTerminalPollError(ErrTemporaryUpstream))
	require.False(t, IsTerminalPollError(fmt.Errorf("%w: 当前服务访问频繁", ErrTemporaryUpstream)))
	require.False(t, IsTerminalPollError(errors.New("connection reset")))
	// nil 必须安全返回 false，否则调用方的 err != nil 判断会写错。
	require.False(t, IsTerminalPollError(nil))
}

func TestPollVideoOnceRejectsEmptyInputs(t *testing.T) {
	client := NewClient("", "")

	// 缺 cookie / 缺 convID 都要立刻失败，
	// 不能拿着空值去打上游换到一个无意义的错误。
	_, err := client.PollVideoOnce(nil, "   ", NewDevice("HK"), "123")
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrAuth), "got %v", err)

	_, err = client.PollVideoOnce(nil, "sessionid=a; sid_guard=b", NewDevice("HK"), "")
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrTemporaryUpstream), "got %v", err)
}

func TestSubmitVideoRejectsEmptyCookie(t *testing.T) {
	client := NewClient("", "")

	// 空 cookie 必须被本地拦下并判 ErrAuth，
	// 否则会用空身份打上游，浪费一次重试。
	_, _, err := client.SubmitVideo(nil, VideoRequest{
		Cookie: "   ",
		Prompt: "x",
	})
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrAuth), "got %v", err)
}

func TestIsTerminalPollErrorCoversAuthBeforeRetry(t *testing.T) {
	// 组合断言：ErrAuth 必须在重试判定里排最前，
	// 否则风控 cookie 会一直重试到超时。
	err := fmt.Errorf("%w: 游客模式", ErrAuth)
	require.True(t, IsTerminalPollError(err))
	require.True(t, strings.Contains(err.Error(), "游客模式"))
}
