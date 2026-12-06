package service

import "strings"

// dolaVideoBillingDurationRule 是 dola（dola.com，字节海外豆包）视频模型的
// **计费时长**规则，与上游实际售卖档位对齐。
//
// 为什么必须按模型区分：xAI/Grok 的 duration 允许 1-15 秒，未指定时上游默认 8 秒；
// dola 卖的是另一套档位（见 model_tiers.go 的 builtinModelTiers）：
//   - dola-seedance-2.0：chat_ability 只透传 duration=5，只有 5s 一档；
//   - dola-seedance-2.5：5/10/15/30 四档，最长 30 秒。
//
// 如果沿用 xAI 的 15 秒上限，30 秒的 2.5 请求只会按 15 秒计费，直接少收 50%。
// 反过来，如果沿用 8 秒默认值，dola 未指定时长的请求会按 8 秒收钱，而上游
// 实际只生成 5 秒（image2api 侧也固定发 duration=5），属于凭空多收。
//
// 同步约束：maxBillingSeconds 必须与 BuiltinModelTiers() 中同名的 Durations 最大值
// 一致，defaultBillingSeconds 必须与 Durations 最小值一致。
// 两者由 TestDolaVideoBillingDurationRulesMatchBuiltinModelTiers 强制，修改本表
// 时不要只改一边。
type dolaVideoBillingDurationRule struct {
	// maxBillingSeconds 是该模型计费时长的收敛上限。
	maxBillingSeconds int
	// defaultBillingSeconds 是 duration <= 0（客户端未指定）时按上游默认生成的秒数。
	defaultBillingSeconds int
}

// dolaVideoBillingDurationRuleEntry 把前缀和规则绑在一起，方便表驱动遍历。
type dolaVideoBillingDurationRuleEntry struct {
	modelPrefix string
	rule        dolaVideoBillingDurationRule
}

// dolaVideoBillingDurationRules 是 dola 视频模型的时长规则表。
//
// 匹配方式：模型名归一化（去空白 + 转小写）后按前缀匹配，因此
// "dola-seedance-2.5-preview" 这类变体也会命中。
//
// 条目顺序：长前缀在前。若将来同时出现 "dola-seedance-2" 和
// "dola-seedance-2.5"，靠前的更具体的条目必须先匹配，否则 2.5 会被 2 抢走。
var dolaVideoBillingDurationRules = []dolaVideoBillingDurationRuleEntry{
	{modelPrefix: "dola-seedance-2.5", rule: dolaVideoBillingDurationRule{maxBillingSeconds: 30, defaultBillingSeconds: 5}},
	{modelPrefix: "dola-seedance-2.0", rule: dolaVideoBillingDurationRule{maxBillingSeconds: 5, defaultBillingSeconds: 5}},
}

// lookupDolaVideoBillingDurationRule 返回模型命中的 dola 时长规则；未命中返回 false，
// 调用方据此回退到 xAI/Grok 的既有常量（保持 grok 行为逐字节不变）。
func lookupDolaVideoBillingDurationRule(model string) (dolaVideoBillingDurationRule, bool) {
	normalized := strings.ToLower(strings.TrimSpace(model))
	if normalized == "" {
		return dolaVideoBillingDurationRule{}, false
	}
	for _, entry := range dolaVideoBillingDurationRules {
		if strings.HasPrefix(normalized, entry.modelPrefix) {
			return entry.rule, true
		}
	}
	return dolaVideoBillingDurationRule{}, false
}
