//go:build unit

package admin

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// dolaTestRecordWithPrompt 造一条最小任务快照，只带提示词相关的字段。
//
// 其它字段留零值：这些用例只关心「提示词怎么被截断、格式怎么输出」，
// 填一堆无关值只会让失败时看不懂在断言什么。
func dolaTestRecordWithPrompt(prompt string) service.DolaVideoTaskRecord {
	created := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)

	return service.DolaVideoTaskRecord{
		TaskID:    "dola_test",
		UserID:    3,
		Model:     "dola-seedance-2.5",
		Status:    service.DolaVideoStatusCompleted,
		Prompt:    prompt,
		CreatedAt: created,
	}
}

func TestDolaBoolQueryUnsetReturnsNil(t *testing.T) {
	// 不传 = 不筛选。返回 nil 而非 false：两者语义完全相反，
	// 混用会让「不筛选」悄悄变成「筛未计费」。
	value, invalid := dolaBoolQuery("")
	require.False(t, invalid)
	require.Nil(t, value)

	value, invalid = dolaBoolQuery("   ")
	require.False(t, invalid)
	require.Nil(t, value)
}

func TestDolaBoolQueryParsesTrueAndFalse(t *testing.T) {
	value, invalid := dolaBoolQuery("true")
	require.False(t, invalid)
	require.NotNil(t, value)
	require.True(t, *value)

	value, invalid = dolaBoolQuery("false")
	require.False(t, invalid)
	require.NotNil(t, value)
	require.False(t, *value)
}

func TestDolaBoolQueryAcceptsAlternateTruthySpellings(t *testing.T) {
	// strconv.ParseBool 的宽松形式：1/0/TRUE/t/F 都应该被接受，
	// 前端下拉框与手工改 URL 两种入口都会用到。
	for _, raw := range []string{"1", "t", "T", "TRUE", "True"} {
		value, invalid := dolaBoolQuery(raw)
		require.False(t, invalid, raw)
		require.NotNil(t, value, raw)
		require.True(t, *value, raw)
	}
}

func TestDolaBoolQueryInvalidIsReportedNotSilentlyFalse(t *testing.T) {
	// 非法值必须报错：当 false 处理会让管理员以为在筛「未计费」，
	// 实际筛的是「已计费」，结论完全相反且看不出来。
	for _, raw := range []string{"yes", "no", "maybe", "2"} {
		value, invalid := dolaBoolQuery(raw)
		require.True(t, invalid, raw)
		require.Nil(t, value, raw)
	}
}

func TestDolaIntQueryUnsetReturnsZeroWithoutError(t *testing.T) {
	// 不传 = 不过滤，**不是**错误：这是列表页最常见的调用形态。
	for _, raw := range []string{"", "   "} {
		value, invalid := dolaIntQuery(raw)
		require.False(t, invalid, raw)
		require.EqualValues(t, 0, value, raw)
	}
}

func TestDolaIntQueryInvalidIsReportedNotSilentlyZero(t *testing.T) {
	// 非法值必须报错而不是静默归 0：
	// 管理员筛「账号 15」时把 id 写错，会看到**全量**数据，
	// 并据此得出「这个账号今天没有失败任务」的错误结论。
	for _, raw := range []string{"abc", "NaN", "1.5", "-5", "99999999999999999999999"} {
		value, invalid := dolaIntQuery(raw)
		require.True(t, invalid, raw)
		require.EqualValues(t, 0, value, raw)
	}
}

func TestDolaIntQueryAcceptsZero(t *testing.T) {
	// 0 不报错：把 0 当成「无 id 的记录」是合法查询，
	// 报错会让 account_id=0 这种无害输入直接 400。
	value, invalid := dolaIntQuery("0")
	require.False(t, invalid)
	require.EqualValues(t, 0, value)
}

func TestDolaIntQueryParsesPositiveIDs(t *testing.T) {
	value, invalid := dolaIntQuery("15")
	require.False(t, invalid)
	require.EqualValues(t, 15, value)

	value, invalid = dolaIntQuery("  15  ")
	require.False(t, invalid)
	require.EqualValues(t, 15, value)

	// 雪花 ID 是 19 位，必须按 int64 解析而不是 int32。
	value, invalid = dolaIntQuery("9223372036854775807")
	require.False(t, invalid)
	require.EqualValues(t, int64(9223372036854775807), value)
}

func TestDolaAdminTaskPromptPreviewTruncatesLongPrompts(t *testing.T) {
	// 超长提示词必须截断：列表列宽固定，全文会把表格撑到横向滚不动。
	long := make([]rune, 500)
	for i := range long {
		long[i] = '字'
	}

	out := dolaAdminTaskFromService(dolaTestRecordWithPrompt(string(long)))

	require.Len(t, []rune(out.PromptPreview), dolaPromptPreviewLimit+1)
	require.Equal(t, 500, out.PromptLength)
	require.Contains(t, out.PromptPreview, "…")
}

func TestDolaAdminTaskPromptPreviewKeepsShortPrompts(t *testing.T) {
	out := dolaAdminTaskFromService(dolaTestRecordWithPrompt("一只猫在跑"))

	require.Equal(t, "一只猫在跑", out.PromptPreview)
	require.Equal(t, 5, out.PromptLength)
	require.NotContains(t, out.PromptPreview, "…")
}

func TestDolaAdminTaskPromptPreviewCountsRunesNotBytes(t *testing.T) {
	// 中文是 3 字节 UTF-8，按 len(string) 截会切出半个字（乱码）。
	// 这条锁住必须用 rune 计数。
	const seven = "一二三四五六七"
	out := dolaAdminTaskFromService(dolaTestRecordWithPrompt(seven))

	require.Equal(t, 7, out.PromptLength)
	require.Equal(t, seven, out.PromptPreview)
}

func TestDolaAdminTaskOmitsUpstreamVideoURL(t *testing.T) {
	// VideoURL 是上游带签名的 CDN 直链（一次性凭证），
	// 绝不能随列表响应下发到浏览器。
	//
	// 断言走 JSON 而不是结构体字段：结构体里本来就没有承载 URL 的字段，
	// 直接查字段只能证明「当前没加」，而序列化后的实际下发内容才是
	// 浏览器看到的东西 —— 将来有人加字段再 omit 也骗不过这条。
	record := dolaTestRecordWithPrompt("x")
	record.VideoURL = "https://cdn.example.com/v.mp4?sign=SECRET"

	out := dolaAdminTaskFromService(record)

	encoded, err := json.Marshal(out)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "SECRET")
	require.NotContains(t, string(encoded), "video_url")
	require.NotContains(t, string(encoded), "conversation_id")
}

func TestDolaAdminTaskCompletedAtEmptyWhenNotFinished(t *testing.T) {
	// 未完成时必须是空串，而不是 "0001-01-01T00:00:00Z"，
	// 否则前端会显示一个看起来像真实时间的假值。
	record := dolaTestRecordWithPrompt("x")
	record.Status = service.DolaVideoStatusInProgress

	out := dolaAdminTaskFromService(record)

	require.Empty(t, out.CompletedAt)
}

func TestDolaAdminTaskCompletedAtFilledWhenFinished(t *testing.T) {
	record := dolaTestRecordWithPrompt("x")
	done := time.Date(2026, 10, 3, 12, 5, 0, 0, time.UTC)
	record.CompletedAt = &done

	out := dolaAdminTaskFromService(record)

	require.Equal(t, "2026-10-03T12:05:00Z", out.CompletedAt)
}

func TestDolaAdminTaskCreatedAtCarriesTimezone(t *testing.T) {
	out := dolaAdminTaskFromService(dolaTestRecordWithPrompt("x"))

	// 必须带时区后缀：裸串会让前端按本地时区二次偏移。
	require.Contains(t, out.CreatedAt, "Z")
}

func TestDolaAdminTaskKeepsNullableBillingFields(t *testing.T) {
	// api_key_id / group_id 可能为 nil（提交时未记录），
	// 映射后必须仍是 nil 而不是被 0 顶替 —— 0 是一个合法的真实 id。
	out := dolaAdminTaskFromService(dolaTestRecordWithPrompt("x"))

	require.Nil(t, out.APIKeyID)
	require.Nil(t, out.GroupID)
}
