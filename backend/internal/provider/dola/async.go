package dola

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// SubmitVideo 提交生成请求并返回上游会话 id（conversation_id）与剩余额度。
//
// 与 GenerateVideo 的区别：这里**不轮询**。sub2api 的 /v1/videos 是异步语义
// （queued → in_progress → completed），状态必须由本地任务表承载，
// 因此把「建会话」和「出片」拆成两个可独立调用的步骤。
//
// remaining 是上游回复文本里的「今日剩余额度」，-1 表示未解析到。
func (c *Client) SubmitVideo(ctx context.Context, req VideoRequest) (conversationID string, remaining int, err error) {
	if strings.TrimSpace(req.Cookie) == "" {
		return "", -1, ErrAuth
	}

	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = ModelSeedance
	}

	duration := req.DurationSeconds
	if duration <= 0 {
		duration = 5
	}

	body, err := buildCompletionBody(req.Prompt, model, duration, req.Ratio)
	if err != nil {
		return "", -1, err
	}

	text, err := c.executeCompletion(ctx, req.Cookie, completionPath(req.Device), body)
	if err != nil {
		return "", -1, err
	}

	convID, remaining, err := parseCompletionStream(text)
	if err != nil {
		return "", -1, err
	}

	// SSE 正常结束但没给出会话确认：上游把它当普通对话处理了，
	// 此时不会有任何产物，必须显式失败而不是建一个永远 pending 的任务。
	if convID == "" {
		return "", -1, fmt.Errorf("%w: 生成请求未被接受(无会话确认)", ErrTemporaryUpstream)
	}

	return convID, remaining, nil
}

// PollVideoOnce 对已建好的会话做**单次**轮询。
//
// 语义约定（调用方必须照此处理）：
//   - (nil, nil)     还在出片中，调用方应稍后重试
//   - (result, nil)  已出片
//   - (nil, err)     本次调用出错；是否终结任务用 IsTerminalPollError 判定
//
// 之所以把「终态」判定交给调用方而不是在这里判死：网络抖动、网关 5xx
// 都很常见，一次失败就终结任务会让客户端频繁看到假失败。
func (c *Client) PollVideoOnce(ctx context.Context, cookie string, device Device, convID string) (*VideoResult, error) {
	if strings.TrimSpace(cookie) == "" {
		return nil, ErrAuth
	}

	if strings.TrimSpace(convID) == "" {
		return nil, fmt.Errorf("%w: 缺少 conversation_id", ErrTemporaryUpstream)
	}

	return c.pullChain(ctx, cookie, device, convID)
}

// IsTerminalPollError 判断单次轮询的错误是否为终态（继续等也不会有产物）。
func IsTerminalPollError(err error) bool {
	return errors.Is(err, ErrAuth) ||
		errors.Is(err, ErrQuotaExhausted) ||
		errors.Is(err, ErrContentRejected)
}
