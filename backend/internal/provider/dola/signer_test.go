package dola

import (
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// 这一组锁 06-successful-call.md §4.4 的签名规则。
//
// 纯离线运行（goja 跑内嵌的 bdms SDK，不出网），所以 CI 可跑。
// 签名写错的表现是上游一律拒，且没有可读的错误信息 ——
// 06 §7 只能让你回 03 排障，所以这里把形态与规则都钉死。

// testDevice 是 06 §4.3 的真实形态设备指纹。
var testDevice = Device{
	DeviceID: "7683341376805570101",
	WebID:    "7683341618221925895",
	TeaUUID:  "7683341618221925895",
	WebTabID: "8affc2c9-9c60-439f-a044-6496726e9baf",
	Region:   "HK",
}

func TestSignerProducesBogus(t *testing.T) {
	signer := NewSigner()
	raw := webOrigin + "/chat/completion" + rcQuery(testDevice)
	body := `{"hello":"world"}`

	signed, err := signer.Sign(raw, body, "POST")
	require.NoError(t, err)

	// 签名只能是在原 URL 后追加，不能改写已有 query ——
	// 改写会让 SDK 算出的签名与实际请求不匹配。
	require.True(t, strings.HasPrefix(signed, raw+"&a_bogus="), signed)

	bogus := signed[len(raw)+len("&a_bogus="):]
	require.Greater(t, len(bogus), 60, "a_bogus 过短: %s", clip(bogus, 80))
	// 只允许 URL 编码后的可打印字符。
	for _, r := range bogus {
		require.True(t, r > ' ' && r <= '~', "a_bogus 含非法字符 %q", r)
	}
}

// TestSignerNeverAddsMsTokenOrXHeader 锁 06 §4.4 的两条禁令。
//
// 文档 §2.3 明确：msToken 与 X-Bogus 在基线方案下**都不加**。
//   - 加 msToken → 双重 msToken，更易触发应用层风控（ack:1 后拒）
//   - 加 X-Bogus  → 重复签名，同样触发风控
//
// 一旦有人为了"更稳"把它们加回来，这里会立刻挡住。
func TestSignerNeverAddsMsTokenOrXHeader(t *testing.T) {
	signer := NewSigner()
	raw := webOrigin + "/chat/completion" + rcQuery(testDevice)

	signed, err := signer.Sign(raw, `{"hello":"world"}`, "POST")
	require.NoError(t, err)

	require.NotContains(t, strings.ToLower(signed), "mstoken", "06 §2.3：不能加 msToken，会双重 msToken 触发风控")
	require.NotContains(t, signed, "X-Bogus", "06 §2.3：不能加 X-Bogus，重复签名触发风控")
	// 只允许 a_bogus 这一个新增参数。
	added := signed[len(raw):]
	require.True(t, strings.HasPrefix(added, "&a_bogus="), added)
	require.NotContains(t, added[1:], "&", "除 a_bogus 外不应有其它新增参数: %s", clip(added, 120))
}

func TestSignerIsNonDeterministic(t *testing.T) {
	// 每次签名都要带新的随机量：复用同一个 a_bogus 会被上游识别为重放。
	signer := NewSigner()
	raw := webOrigin + "/chat/completion" + rcQuery(testDevice)
	body := `{"hello":"world"}`

	first, err := signer.Sign(raw, body, "POST")
	require.NoError(t, err)
	second, err := signer.Sign(raw, body, "POST")
	require.NoError(t, err)

	require.NotEqual(t, first, second, "同参数两次签名必须不同，否则会被当重放")
}

func TestSignerCoversBody(t *testing.T) {
	// body 参与签名：不同 body 必须产出不同签名。
	// 不覆盖的话可以拿合法签名改内容提交，上游会放行。
	signer := NewSigner()
	raw := webOrigin + "/chat/completion" + rcQuery(testDevice)

	first, err := signer.Sign(raw, `{"hello":"world"}`, "POST")
	require.NoError(t, err)
	second, err := signer.Sign(raw, `{"hello":"dola"}`, "POST")
	require.NoError(t, err)

	require.NotEqual(t, first, second, "body 不同但签名一致，签名未覆盖 body")
}

func TestSignerConcurrent(t *testing.T) {
	// 池化运行时在并发下必须互不干扰。
	// 视频 QPS 很低，但导入/批量预热时会并发签名。
	signer := NewSigner()
	raw := webOrigin + "/chat/completion?aid=495671&device_platform=web"

	const n = 8

	var wg sync.WaitGroup

	results := make([]string, n)
	errs := make([]error, n)

	for i := 0; i < n; i++ {
		wg.Add(1)

		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = signer.Sign(raw, `{"n":`+string(rune('0'+idx))+`}`, "POST")
		}(i)
	}

	wg.Wait()

	seen := map[string]bool{}
	for i := 0; i < n; i++ {
		require.NoError(t, errs[i], "并发第 %d 个签名失败", i)
		require.Contains(t, results[i], "a_bogus=", "并发第 %d 个结果缺少 a_bogus", i)
		require.False(t, seen[results[i]], "并发结果重复: %s", clip(results[i], 120))
		seen[results[i]] = true
	}
}

// TestSignerRejectsUnsignedPath 验证签名器确实按白名单生效，
// 而不是无条件往 URL 上加参数。
func TestSignerRejectsUnsignedPath(t *testing.T) {
	signer := NewSigner()

	// 06 §4.4 的白名单：/alice /samantha /passport /chat/completion …
	// 白名单外的路径必须签不出来。
	_, err := signer.Sign(webOrigin+"/unknown/endpoint?x=1", "{}", "POST")
	require.Error(t, err, "白名单外的路径不应被签名")
}

func TestSignerInitConfigCoversCompletionPath(t *testing.T) {
	// 白名单必须包含 /chat/completion —— 视频生成走的就是它。
	// 这个配置写坏了表现为「签名一直失败」，排查成本很高。
	require.Contains(t, signerInitConfig, "/chat/completion")
	require.Contains(t, signerInitConfig, "/chat/async/chunk_stream")
	require.Contains(t, signerInitConfig, "pageId: 26930")
}
