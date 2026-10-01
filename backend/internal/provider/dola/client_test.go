package dola

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// 这一组锁 06-successful-call.md §2.2 / §4.3 的请求体与 URL 契约。
//
// 这些约束**无法从界面或编译期看出来**，写错的表现是
// 上游回 710022002（参数结构不对）或 710012001（身份对不上），
// 而 06 文档 §7 明确说这两种都要回 03 排障 —— 排查成本极高。
// 所以把每条硬约束都固化成断言。

// abilityParamOf 解出嵌套的 ability_param。
//
// 它在请求体里是 chat_ability.ability_param —— 一个**被转义的 JSON 字符串**
// （不是对象），所以要解两层。
// 直接按对象取会静默拿到 nil 并让断言走错分支，这个坑踩过一次。
func abilityParamOf(t *testing.T, body string) map[string]any {
	t.Helper()

	var payload map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &payload))

	chatAbility, ok := payload["chat_ability"].(map[string]any)
	require.True(t, ok, "缺少 chat_ability")
	require.Equal(t, float64(abilityVideo), chatAbility["ability_type"])

	raw, ok := chatAbility["ability_param"].(string)
	require.True(t, ok, "ability_param 应该是嵌套 JSON 字符串，实际类型 %T", chatAbility["ability_param"])

	var ability map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw), &ability))

	return ability
}

// TestBuildCompletionBodyNeverSendsResolution 是本文件最重要的一条。
//
// 06 §2.2 记录：ability_param 只要带上 resolution 字段（任何取值，
// 含 "720p" / "1080p"），上游一律回 710022002，省略才出片。
// 清晰度只留在服务层作计费口径，绝不发给上游。
func TestBuildCompletionBodyNeverSendsResolution(t *testing.T) {
	for _, model := range []string{ModelSeedance, ModelSeedance25} {
		for _, ratio := range []string{"16:9", "9:16", "1:1", "21:9"} {
			body, err := buildCompletionBody("一只可爱的狗狗在吃汉堡包", model, 5, ratio)
			require.NoError(t, err, model)

			// 整体扫一遍最严格：不管嵌在哪一层都不许出现 resolution。
			require.NotContains(t, body, "resolution", "%s/%s 不该带 resolution", model, ratio)

			ability := abilityParamOf(t, body)
			require.NotContains(t, ability, "resolution", model)
			box, ok := ability["input_box_content"].(map[string]any)
			require.True(t, ok, model)
			require.NotContains(t, box, "resolution", model)
		}
	}
}

func TestBuildCompletionBodyFields(t *testing.T) {
	// 06 §2.1 的必带参数：model / duration / ratio 透传，prompt 进 input_box_content。
	body, err := buildCompletionBody("一只可爱的狗狗在吃汉堡包", ModelSeedance25, 30, "16:9")
	require.NoError(t, err)

	ability := abilityParamOf(t, body)
	require.Equal(t, ModelSeedance25, ability["model"])
	// duration 是**整数**秒，传 30 不能变成 30.0 或 "30"。
	require.Equal(t, float64(30), ability["duration"])
	require.Equal(t, "16:9", ability["ratio"])

	box, ok := ability["input_box_content"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "一只可爱的狗狗在吃汉堡包", box["user_input_content"])
	// reply_message_format 是上游识别「这是视频生成指令」的标记，
	// 缺了会被当普通对话，表现为永远等不到 creation 块。
	require.Equal(t, "生成视频:一只可爱的狗狗在吃汉堡包", box["reply_message_format"])

	// client_meta 必带字段：缺 bot_id 会被上游当非法来源。
	var payload map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &payload))
	meta, ok := payload["client_meta"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, botID, meta["bot_id"])
	require.Contains(t, meta, "local_conversation_id")
	require.Contains(t, meta, "local_permissions")

	// 06 §4.4：建会话必须置这两个开关，否则上游只回复文本不出片。
	option, ok := payload["option"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, true, option["need_create_conversation"])
}

func TestBuildCompletionBodyOmitsEmptyRatio(t *testing.T) {
	// 空 ratio 不下发这个键，而不是下发 "ratio": ""。
	// 上游见到空串可能回落到自己的默认值，用户以为是自己选的。
	body, err := buildCompletionBody("x", ModelSeedance, 5, "   ")
	require.NoError(t, err)

	ability := abilityParamOf(t, body)
	require.NotContains(t, ability, "ratio")
}

// TestCompletionPathCarriesDeviceIdentity 锁 06 §4.3 的 URL 参数。
func TestCompletionPathCarriesDeviceIdentity(t *testing.T) {
	device := Device{
		DeviceID: "7683341376805570101",
		WebID:    "7683341618221925895",
		TeaUUID:  "7683341618221925895",
		WebTabID: "8affc2c9-9c60-439f-a044-6496726e9baf",
		Region:   "HK",
	}

	path := completionPath(device)

	require.True(t, strings.HasPrefix(path, "/chat/completion"), path)
	// 06 §4.3 的字段表逐条对照。
	for _, want := range []string{
		"version_code=20800",
		"language=zh",
		"device_platform=web",
		"doubao_device_platform=web",
		"aid=495671",
		"real_aid=495671",
		"pkg_type=release_version",
		"device_id=7683341376805570101",
		"web_id=7683341618221925895",
		"tea_uuid=7683341618221925895",
		// 版本号断言常量而非字面量：06 §4.3 记的是 3.38.0，
		// 但那是文档撰写当天的页面版本，代码里两边一致停在 3.36.0。
		// 写死字面量会在正常升版时误报，掩盖真正的参数缺失。
		"pc_version=" + pcVersion,
		"doubao_pc_version=" + pcVersion,
		"web_tab_id=8affc2c9-9c60-439f-a044-6496726e9baf",
		"region=HK",
		"sys_region=HK",
		"samantha_web=1",
		"web_platform=browser",
		"use-olympus-account=1",
	} {
		require.Contains(t, path, want)
	}
}

func TestNewDeviceShape(t *testing.T) {
	// 06 §4.3：device_id / web_id / tea_uuid 是 19 位数字，
	// web_tab_id 是 UUID。形态不对会被上游当伪造身份。
	device := NewDevice("")

	require.Len(t, device.DeviceID, 19)
	require.Len(t, device.WebID, 19)
	require.Len(t, device.TeaUUID, 19)
	require.Regexp(t, `^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`, device.WebTabID)
	// 缺省地区回落到 06 §4.3 实测的 HK。
	require.Equal(t, "HK", device.Region)
	// 四项必须都非空，否则 DeviceComplete 判不合格。
	require.True(t, DeviceComplete(device))
}

func TestNewDeviceGeneratesDistinctIdentities(t *testing.T) {
	// 06 §4.3 提醒：多账号要各自独立，否则会被风控关联到同一设备。
	first := NewDevice("HK")
	second := NewDevice("HK")

	require.NotEqual(t, first.DeviceID, second.DeviceID)
	require.NotEqual(t, first.WebID, second.WebID)
	require.NotEqual(t, first.TeaUUID, second.TeaUUID)
	require.NotEqual(t, first.WebTabID, second.WebTabID)
}

func TestNewDeviceKeepsExplicitRegion(t *testing.T) {
	require.Equal(t, "SG", NewDevice("SG").Region)
}

// TestIsDolaCookie 锁 06 §4.1：必须同时有 sessionid 与 sid_guard。
func TestIsDolaCookie(t *testing.T) {
	require.True(t, IsDolaCookie("sessionid=abc; sid_guard=def"))
	// 键名大小写不敏感（浏览器导出可能有差异）。
	require.True(t, IsDolaCookie("SESSIONID=abc; SID_GUARD=def"))
	// 游客态缺 sid_guard，必须判否，否则游客 cookie 会被当成可用账号，
	// 表现为「账号 active 但永远等不到出片」。
	require.False(t, IsDolaCookie("sessionid=abc"))
	require.False(t, IsDolaCookie("sid_guard=def"))
	require.False(t, IsDolaCookie(""))
	// 只要子串包含就算，不要求它是第一个键。
	require.True(t, IsDolaCookie("ttwid=x; sessionid=abc; sid_guard=def; msToken=y"))
}

func TestDeviceComplete(t *testing.T) {
	full := Device{
		DeviceID: "1", WebID: "2", TeaUUID: "3",
		WebTabID: "4", Region: "HK",
	}
	require.True(t, DeviceComplete(full))

	// 缺任何一项都判不合格 —— 06 §4.3 说这些是硬编码在 URL 里的身份，
	// 缺字段会让上游按新设备处理，同一 cookie 反复换设备直接触发风控。
	for _, missing := range []func(Device) Device{
		func(d Device) Device { d.DeviceID = ""; return d },
		func(d Device) Device { d.WebID = ""; return d },
		func(d Device) Device { d.TeaUUID = ""; return d },
		func(d Device) Device { d.WebTabID = ""; return d },
	} {
		require.False(t, DeviceComplete(missing(full)))
	}
}

func TestExtractConvIDFromRaw(t *testing.T) {
	// 建会话成功后必须能从 SSE 原文里抠出 conversation_id，
	// 抠不到则任务永远停在 queued。
	raw := []byte(`data: {"conversation_id":"38417935708881681","x":1}` + "\n\n")

	require.Equal(t, "38417935708881681", extractConvIDFromRaw(raw))
	// 抠不到时返回空串而不是 panic。
	require.Equal(t, "", extractConvIDFromRaw([]byte("data: {}")))
	require.Equal(t, "", extractConvIDFromRaw(nil))
}
