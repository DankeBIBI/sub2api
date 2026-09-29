// Package dola implements the Dola(dola.com,字节海外版豆包)provider client.
//
// dola 的生成接口(/chat/completion)被字节风控保护:URL 上必须带 a_bogus 签名
// 参数,由页面里的安全 SDK(bdms)在 fetch 时自动追加。这个客户端把 SDK 嵌进进程
// 内用 goja 运行(见 signer.go),在本地算出 a_bogus,再用 tls-client(Chrome JA3)
// 直接请求 —— 全程没有浏览器。
//
// 其余接口(/im/chain/* 轮询取片、视频 mp4 下载)本身不需要签名。
//
// 兼容:如果配置了 dola.bridge_url,则改由 cmd/dola-bridge(本地 Chrome)代发
// 生成请求,用于 SDK 大版本更新导致内置签名失效时的应急切换。
package dola

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	http "github.com/bogdanfinn/fhttp"
	tlsclient "github.com/bogdanfinn/tls-client"
	"github.com/bogdanfinn/tls-client/profiles"
)

const (
	// Dola 网页端固定参数(与浏览器请求一致)。
	webOrigin   = "https://www.dola.com"
	dolaAID     = "495671"
	botID       = "7339470689562525703"
	pcVersion   = "3.36.0"
	versionCode = "20800"
	userAgent   = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/148.0.0.0 Safari/537.36"

	// 视频生成上游模型键(chat_ability 里透传)
	ModelSeedance = "seedance_v2.0"
	// Seedance 2.5 的上游模型键(2026-09-12 由 dola 网页端抓包确认)。
	ModelSeedance25 = "seedance_v2.5"

	// 生成接口的消息块类型
	blockTypeText     = 10000
	blockTypeCreation = 2074
	abilityVideo      = 17

	// assistantUserType 消息链里助手消息的 user_type(1=用户,2=助手)
	assistantUserType = 2

	// 轮询节奏:视频通常 1-3 分钟出片
	pollInterval = 6 * time.Second
	pollTimeout  = 12 * time.Minute

	// 生成请求(SSE)可能持续到出片确认,给足超时;其它接口用短超时
	completionTimeoutSeconds = 900
	defaultTimeoutSeconds    = 120

	// 视频直链下载/转发:上游是 CDN 大文件,给比普通接口更长的超时
	streamTimeoutSeconds = 300
)

var (
	ErrAuth              = errors.New("dola auth failed")
	ErrQuotaExhausted    = errors.New("dola quota exhausted")
	ErrTemporaryUpstream = errors.New("dola upstream temporary error")
	// ErrContentRejected 上游内容审核拒答:会话能建,但永远不会有产物。
	// 错误文本里带上游原句,可直接展示给用户。
	ErrContentRejected = errors.New("dola content rejected")
)

// Client 本地签名直发请求,并用 tls-client 轮询/下载。
// 配置(桥地址/代理)可在运行时被后台改写,读写都要走锁。
type Client struct {
	cfgMu     sync.RWMutex
	bridgeURL string
	proxy     string

	mu     sync.Mutex
	signer *Signer
}

func NewClient(bridgeURL, proxy string) *Client {
	return &Client{bridgeURL: strings.TrimSpace(bridgeURL), proxy: strings.TrimSpace(proxy)}
}

func (c *Client) SetBridgeURL(u string) {
	c.cfgMu.Lock()
	defer c.cfgMu.Unlock()
	c.bridgeURL = strings.TrimSpace(u)
}

func (c *Client) SetProxy(p string) {
	c.cfgMu.Lock()
	defer c.cfgMu.Unlock()
	c.proxy = strings.TrimSpace(p)
}

// config 取当前配置快照(桥地址、代理)。
func (c *Client) config() (bridge, proxy string) {
	c.cfgMu.RLock()
	defer c.cfgMu.RUnlock()
	return c.bridgeURL, c.proxy
}

// signerInstance 懒加载内置签名器(进程内跑 bdms SDK)。
func (c *Client) signerInstance() *Signer {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.signer == nil {
		c.signer = NewSigner()
	}
	return c.signer
}

// IsDolaCookie 判断粘贴的凭据是 dola cookie:必须带游客态没有的 sessionid + sid_guard。
func IsDolaCookie(value string) bool {
	v := strings.ToLower(value)
	return strings.Contains(v, "sessionid=") && strings.Contains(v, "sid_guard=")
}

// Device 是一个账号的浏览器身份参数。多账号分发时每个账号应各自独立,避免被风控
// 关联到同一设备。缺省时由 NewDevice 生成,调用方应持久化(token meta)。
type Device struct {
	DeviceID string `json:"device_id"`
	WebID    string `json:"web_id"`
	TeaUUID  string `json:"tea_uuid"`
	WebTabID string `json:"web_tab_id"`
	Region   string `json:"region"`
}

// NewDevice 生成一套新的设备身份(19 位数字 ID,与浏览器端形态一致)。
func NewDevice(region string) Device {
	if strings.TrimSpace(region) == "" {
		region = "HK"
	}
	return Device{
		DeviceID: randomDigits(19),
		WebID:    randomDigits(19),
		TeaUUID:  randomDigits(19),
		WebTabID: randomUUID(),
		Region:   region,
	}
}

// VideoRequest 一次视频生成请求。
type VideoRequest struct {
	// Cookie 账号 cookie 串
	Cookie string
	// Device 该账号的设备身份
	Device Device
	// Prompt 提示词
	Prompt string
	// DurationSeconds 时长(秒),上游按整数秒计
	DurationSeconds int
	// Model 上游模型键,默认 seedance_v2.0
	Model string
	// Ratio 画幅(可选,如 16:9);为空则用上游默认
	Ratio string
}

// VideoResult 视频生成结果。
type VideoResult struct {
	ConversationID string
	// VideoURL 上游可下载地址(带签名,有效期内可直接 GET)
	VideoURL string
	// VID 上游视频 ID
	VID string
	// Duration 出片时长(秒)
	Duration float64
	// Width/Height 出片尺寸
	Width, Height int
	// ImageTokens 生成结束后回复文本里提示的「今日剩余额度」,-1 表示未解析到
	ImageTokens int
}

// GenerateVideo 走完整链路:签名发起 → SSE 确认会话 → 轮询取片。
func (c *Client) GenerateVideo(ctx context.Context, req VideoRequest) (*VideoResult, error) {
	if strings.TrimSpace(req.Cookie) == "" {
		return nil, ErrAuth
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
		return nil, err
	}
	path := completionPath(req.Device)

	text, err := c.executeCompletion(ctx, req.Cookie, path, body)
	if err != nil {
		return nil, err
	}
	convID, remaining, err := parseCompletionStream(text)
	if err != nil {
		return nil, err
	}
	if convID == "" {
		return nil, fmt.Errorf("%w: 生成请求未被接受(无会话确认)", ErrTemporaryUpstream)
	}

	res, err := c.pollVideo(ctx, req.Cookie, req.Device, convID)
	if err != nil {
		return nil, err
	}
	res.ImageTokens = remaining
	return res, nil
}

// ProbeSession 检查账号可用性(不产生生成):轻量接口的网关头里带登录态,
// 游客/失效会话明确回 0。返回 (是否登录, 剩余额度或 -1, error)。
// 必须带上该账号自己的 Device —— 生成链路用的就是这套身份,探测若发空 device_id
// 反而像异常客户端,容易被风控误判。
// 头缺失(网关抖动/风控页)不做判死 —— 那是误杀;留给生成时的错误兜底。
func (c *Client) ProbeSession(ctx context.Context, cookie string, device Device) (bool, int, error) {
	body := `{"cmd":3200,"uplink_body":{"pull_recent_conv_chain_uplink_body":{"limit":1,"message_count_per_conv":0,"api_version":1,"conv_version":0,"direction":3,"option":{"not_need_message":true,"need_complete_conversation":true,"need_coco_bot":true,"need_pc_pin_chain":true,"pc_pin_query_type":0,"exclude_archive":true,"only_archive":false}}},"sequence_id":"` + randomUUID() + `","channel":2,"version":"1"}`
	status, hdr, _, err := c.doJSON(ctx, cookie, http.MethodPost, "/im/chain/recent_conv"+rcQuery(device), body)
	if err != nil {
		return false, -1, err
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return false, -1, nil
	}
	switch strings.TrimSpace(hdr.Get("x-tt-agw-login")) {
	case "1":
		return true, -1, nil
	case "0":
		return false, -1, nil
	default:
		// 没有该头说明这次请求没走到业务网关(风控页/网关异常),按可用处理。
		return true, -1, nil
	}
}

// DownloadVideo 按上游地址下载 mp4(地址自带签名,不需要 cookie)。
func (c *Client) DownloadVideo(ctx context.Context, videoURL string) ([]byte, error) {
	body, _, err := c.OpenVideoStream(ctx, videoURL)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	data, err := io.ReadAll(body)
	if err != nil {
		return nil, fmt.Errorf("%w: download read: %v", ErrTemporaryUpstream, err)
	}
	return data, nil
}

// OpenVideoStream 打开上游 mp4 的响应流(直链自带签名,不需要 cookie),返回
// (流, Content-Type, error)。下载与 /v1/videos/{id}/content 的转发共用它 ——
// 两条路径都必须走同一个出口(proxy.url + Chrome 指纹),不能绕过代理直连;
// 也因此共用 streamTimeoutSeconds(CDN 大文件,比普通接口宽)。
func (c *Client) OpenVideoStream(ctx context.Context, videoURL string) (io.ReadCloser, string, error) {
	client, err := c.newTLSClient(streamTimeoutSeconds)
	if err != nil {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, videoURL, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("user-agent", userAgent)
	req.Header.Set("accept", "*/*")
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("%w: download: %v", ErrTemporaryUpstream, err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, "", fmt.Errorf("%w: download http %d", ErrTemporaryUpstream, resp.StatusCode)
	}
	contentType := strings.TrimSpace(resp.Header.Get("Content-Type"))
	if contentType == "" {
		contentType = "video/mp4"
	}
	return resp.Body, contentType, nil
}

// ---- 内部实现 ----

// executeCompletion 发起生成请求并返回完整 SSE 文本。
// 默认用内置 SDK 本地签名(无浏览器);配置了 dola.bridge_url 时改走 Chrome 桥应急。
func (c *Client) executeCompletion(ctx context.Context, cookie, path, body string) (string, error) {
	if bridge, _ := c.config(); bridge != "" {
		return c.bridgeExecute(ctx, cookie, path, body)
	}
	return c.nativeExecute(ctx, cookie, path, body)
}

// nativeExecute 本地签名 + tls-client 直发,全程无浏览器。
// 签名属于本服务能力,签不出来是配置/环境问题 —— 返回普通错误(不换号、不重试)。
func (c *Client) nativeExecute(ctx context.Context, cookie, path, body string) (string, error) {
	signed, err := c.signerInstance().Sign(webOrigin+path, body, http.MethodPost)
	if err != nil {
		return "", err
	}
	client, err := c.newTLSClient(completionTimeoutSeconds)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, signed, bytes.NewReader([]byte(body)))
	if err != nil {
		return "", err
	}
	req.Header.Set("accept", "text/event-stream")
	req.Header.Set("accept-language", "zh-CN")
	req.Header.Set("agw-js-conv", "str, str")
	req.Header.Set("content-type", "application/json")
	req.Header.Set("origin", webOrigin)
	req.Header.Set("referer", webOrigin+"/chat/")
	req.Header.Set("user-agent", userAgent)
	req.Header.Set("cookie", cookie)
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: completion: %v", ErrTemporaryUpstream, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		// 带上响应片段:区分"cookie 真失效"(空/JSON 业务码)和"网关风控页"(HTML),
		// 便于排障时判断该不该判死账号。
		head, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", fmt.Errorf("%w: completion http %d %s", ErrAuth, resp.StatusCode, clip(strings.TrimSpace(string(head)), 200))
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("%w: completion read: %v", ErrTemporaryUpstream, err)
	}
	return string(raw), nil
}

type bridgeRequest struct {
	Cookie string `json:"cookie"`
	Path   string `json:"path"`
	Body   string `json:"body"`
	Method string `json:"method,omitempty"`
}

type bridgeResponse struct {
	Status   int    `json:"status"`
	Text     string `json:"text"`
	MSToken  string `json:"msToken"`
	AgwLogin string `json:"agwLogin"`
	Error    string `json:"error"`
}

// bridgeExecute 让桥在已登录页面里发起请求(SDK 自动补 msToken + a_bogus)。
func (c *Client) bridgeExecute(ctx context.Context, cookie, path, body string) (string, error) {
	bridge, _ := c.config()
	if bridge == "" {
		return "", errors.New("dola.bridge_url 为空")
	}
	payload, err := json.Marshal(bridgeRequest{Cookie: cookie, Path: path, Body: body, Method: http.MethodPost})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(bridge, "/")+"/execute", bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("content-type", "application/json")
	client := &http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: bridge: %v", ErrTemporaryUpstream, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var br bridgeResponse
	if err := json.Unmarshal(raw, &br); err != nil {
		return "", fmt.Errorf("%w: bridge 响应异常: %s", ErrTemporaryUpstream, clip(string(raw), 200))
	}
	if resp.StatusCode != 200 || br.Error != "" {
		msg := br.Error
		if msg == "" {
			msg = clip(string(raw), 200)
		}
		return "", fmt.Errorf("%w: bridge: %s", ErrTemporaryUpstream, msg)
	}
	return br.Text, nil
}

var (
	// 会话确认里的 conversation_id
	reConvID = regexp.MustCompile(`"conversation_id":"(\d+)"`)
	// 剩余额度提示:今日剩余 3 个视频生成额度
	reQuota = regexp.MustCompile(`剩余\s*(\d+)\s*个视频生成额度`)
	// 风控/业务错误
	reErrCode = regexp.MustCompile(`"error_code":(\d+)`)
	reErrMsg  = regexp.MustCompile(`"error_msg":"([^"]*)"`)
)

// isQuotaText 识别"额度不足"类文案(措辞可能变化,按关键词组合判断)。
func isQuotaText(text string) bool {
	if !strings.Contains(text, "额度") && !strings.Contains(text, "次数") {
		return false
	}
	for _, kw := range []string{"用完", "已用完", "上限", "已达", "不足", "没有了", "明天"} {
		if strings.Contains(text, kw) {
			return true
		}
	}
	return false
}

// refusalMarkers 内容拒答的**强**特征词 —— 只收"明确要求用户改输入"的措辞。
// 实测原句(2026-09):
//
//	我暂时无法生成你要求的内容。请尝试输入其他要求,我会尽力为你提供帮助。
//
// 故意不收 "暂时无法生成" / "无法为你生成" 这类弱措辞:那些更可能是"上游繁忙"
// 的临时失败,应走临时错误(可换号重试)而不是直接判定提示词有问题。
var refusalMarkers = []string{
	"无法生成你要求",
	"无法满足你的要求",
	"请尝试输入其他要求",
}

// quotaMarkers 额度/次数用尽文案的特征词(从具体到宽泛,抽取时首个命中即用)。实测原句(2026-09):
//
//	今天的生成次数已经达到上限,明天再来免费生成吧
var quotaMarkers = []string{
	"达到上限",
	"额度不足",
	"额度已用完",
	"额度已用尽",
	"次数已用完",
	"次数已用尽",
	"明天再来",
	"明天再试",
	"用完",
	"上限",
}

// UpstreamNoticeError 上游给出的**可直接展示**的文案(内容拒答 / 额度用尽……)。
// Kind 用于 errors.Is 判定类别,Sentence 是清理过的上游原句。
type UpstreamNoticeError struct {
	Kind     error
	Sentence string
}

func (e *UpstreamNoticeError) Error() string {
	return e.Kind.Error() + ": " + e.Sentence
}

// Unwrap 让 errors.Is(err, ErrContentRejected / ErrQuotaExhausted) 依然成立。
func (e *UpstreamNoticeError) Unwrap() error { return e.Kind }

// newContentRejected 组装内容拒答错误(句子为空时给一句兜底文案)。
func newContentRejected(sentence string) error {
	sentence = strings.TrimSpace(sentence)
	if sentence == "" {
		sentence = "上游拒绝了该提示词,请换一种描述后重试"
	}
	return &UpstreamNoticeError{Kind: ErrContentRejected, Sentence: sentence}
}

// newQuotaExhausted 组装额度用尽错误(带上游原句)。
func newQuotaExhausted(sentence string) error {
	sentence = strings.TrimSpace(sentence)
	if sentence == "" {
		sentence = "该账号今日生成额度已用尽"
	}
	return &UpstreamNoticeError{Kind: ErrQuotaExhausted, Sentence: sentence}
}

// refusalSentence 在文本里找拒答句(未命中返回空串)。
func refusalSentence(raw string) string {
	return sentenceAround(raw, refusalMarkers)
}

// quotaSentence 在文本里找额度/次数用尽的那句话(未命中返回空串)。
func quotaSentence(raw string) string {
	return sentenceAround(raw, quotaMarkers)
}

// sentenceAround 在文本里找特征词所在的那一整句:向前后扩到句子边界,还原 JSON 转义,
// 超长则截断。只用于"已经判定过类别"的文本,不做判定本身。
func sentenceAround(raw string, markers []string) string {
	runes := []rune(raw)
	for _, marker := range markers {
		idx := indexRunes(runes, []rune(marker))
		if idx < 0 {
			continue
		}
		start := idx
		for start > 0 && !isSentenceBoundary(runes[start-1]) {
			start--
		}
		end := idx + len([]rune(marker))
		for end < len(runes) && !isSentenceBoundary(runes[end]) {
			end++
		}
		if end < len(runes) {
			end++ // 带上句末标点
		}
		out := strings.TrimSpace(string(runes[start:end]))
		// 报文里的 JSON 转义还原成可读文本;末尾可能沾到 JSON 的引号,一并去掉
		out = strings.ReplaceAll(out, `\"`, `"`)
		out = strings.ReplaceAll(out, `\n`, " ")
		out = strings.Trim(out, "\" \t")
		if len([]rune(out)) > 160 {
			out = string([]rune(out)[:160]) + "…"
		}
		return out
	}
	return ""
}

// assistantText 取助手消息的可读文本(content 原文 + content_block 里的 text_block)。
// user_type=2 才调用,避免把用户提示词里的同款措辞误判成拒答。
func assistantText(content string, blocks []messageBlock) string {
	var sb strings.Builder
	sb.WriteString(content)
	for _, b := range blocks {
		if b.Content.Text != nil && b.Content.Text.Text != "" {
			sb.WriteString("\n")
			sb.WriteString(b.Content.Text.Text)
		}
	}
	return sb.String()
}

// tailAfterAssistantMessage 截取 SSE 里**助手消息**那段(`FULL_MSG_NOTIFY` 的
// user_type=2,其 content 紧跟其后)。上游文案判定只看这段,避免把回显的用户提示词
// 当成上游拒绝;找不到锚点返回空串 —— 宁可不在 SSE 阶段提前判定(交给轮询按
// user_type 判),也不要拿提示词误判。
func tailAfterAssistantMessage(text string) string {
	for _, anchor := range []string{`"user_type":2`, `"user_type": 2`} {
		if idx := strings.LastIndex(text, anchor); idx >= 0 {
			return text[idx:]
		}
	}
	return ""
}

// indexRunes 在 haystack 里找 needle 的首个索引(以 rune 计)。
func indexRunes(haystack, needle []rune) int {
	if len(needle) == 0 || len(haystack) < len(needle) {
		return -1
	}
	for i := 0; i+len(needle) <= len(haystack); i++ {
		matched := true
		for j := range needle {
			if haystack[i+j] != needle[j] {
				matched = false
				break
			}
		}
		if matched {
			return i
		}
	}
	return -1
}

// isSentenceBoundary 判断是不是句子/字段边界(用于把拒答句截干净)。
func isSentenceBoundary(r rune) bool {
	switch r {
	case '。', '!', '?', '！', '？', '\n', '\r', '"', '】', ']', '}':
		return true
	}
	return false
}

// parseCompletionStream 解析生成接口的 SSE 文本:拿会话 ID、剩余额度,并把
// 上游拒绝翻译成本包错误(游客/额度/风控)。
func parseCompletionStream(text string) (string, int, error) {
	convID := ""
	remaining := -1
	if m := reQuota.FindStringSubmatch(text); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil {
			remaining = n
		}
	}
	// 上游文案判定(游客 / 拒答 / 额度)只看**助手消息**那段 —— 用户消息段里是提示词
	// 原文,若一起参与匹配,提示词里的同款措辞会被误判成上游拒绝。
	// 找不到助手锚点(结构不认识)时跳过这几项,交给轮询阶段按 user_type 判定。
	if tail := tailAfterAssistantMessage(text); tail != "" {
		if strings.Contains(tail, "游客模式") {
			// 游客模式暂不支持生成图片和视频,请登录后再试 —— cookie 没登录(或已过期)
			return "", remaining, fmt.Errorf("%w: 游客模式(请重新登录后复制 cookie)", ErrAuth)
		}
		// 内容拒答兜底:命中可以省掉整轮轮询(尤其当上游没回 conversation_id 时,
		// 否则会被当成临时错误去换号,还丢掉上游原句)。
		if sentence := refusalSentence(tail); sentence != "" {
			return "", remaining, newContentRejected(sentence)
		}
		if isQuotaText(tail) {
			return "", remaining, newQuotaExhausted(quotaSentence(tail))
		}
	}
	if code, msg := firstUpstreamError(text); code != "" {
		switch code {
		case "710022002": // 当前服务访问频繁,请稍后重试(风控限流)
			return "", remaining, fmt.Errorf("%w: %s", ErrTemporaryUpstream, msg)
		case "710020202": // common invalid param —— 请求体不合规
			return "", remaining, fmt.Errorf("dola invalid param: %s", msg)
		default:
			if strings.Contains(msg, "额度") || strings.Contains(msg, "次数") {
				return "", remaining, fmt.Errorf("%w: %s", ErrQuotaExhausted, msg)
			}
			return "", remaining, fmt.Errorf("%w: %s(%s)", ErrTemporaryUpstream, msg, code)
		}
	}
	if m := reConvID.FindStringSubmatch(text); len(m) == 2 {
		convID = m[1]
	}
	return convID, remaining, nil
}

// firstUpstreamError 取报文里第一个**非 0** 的 error_code 及紧随其后的 error_msg。
//
// error_code 为 0 表示「无错误」(非 0 才是上游报错),所以必须跳过 0 —— 否则正常流
// 会被判成临时错误,账号还会被无谓地换掉。取第一个非 0 码而不是第一个匹配,是为了
// 不让前面出现的 0 掩盖后面真正的错误码。
func firstUpstreamError(text string) (code, msg string) {
	for _, loc := range reErrCode.FindAllStringSubmatchIndex(text, -1) {
		c := text[loc[2]:loc[3]]
		if c == "0" {
			continue
		}
		// 优先取错误码**之后**的 error_msg(同一条错误块);上游若把顺序调换过来,
		// 回退全文查找 —— 漏掉文案会让额度类错误退化成临时错误,那会更糟。
		if mm := reErrMsg.FindStringSubmatch(text[loc[1]:]); len(mm) == 2 {
			return c, mm[1]
		}
		if mm := reErrMsg.FindStringSubmatch(text); len(mm) == 2 {
			return c, mm[1]
		}
		return c, ""
	}
	return "", ""
}

// pollVideo 轮询 im/chain/single 直到出现视频产出;期间同步识别游客/额度提示。
func (c *Client) pollVideo(ctx context.Context, cookie string, device Device, convID string) (*VideoResult, error) {
	deadline := time.Now().Add(pollTimeout)
	for {
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%w: 等待视频超时", ErrTemporaryUpstream)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(pollInterval):
		}
		res, err := c.pullChain(ctx, cookie, device, convID)
		if err != nil {
			// 致命/终态错误直接返回:认证、额度、内容拒答 —— 继续轮询也等不到产物
			if errors.Is(err, ErrAuth) || errors.Is(err, ErrQuotaExhausted) || errors.Is(err, ErrContentRejected) {
				return nil, err
			}
			continue // 轮询偶发错误不致命
		}
		if res != nil {
			return res, nil
		}
	}
}

func (c *Client) pullChain(ctx context.Context, cookie string, device Device, convID string) (*VideoResult, error) {
	body := fmt.Sprintf(`{"cmd":3100,"uplink_body":{"pull_singe_chain_uplink_body":{"conversation_id":"%s","anchor_index":9999,"conversation_type":3,"direction":1,"limit":20,"ext":{},"filter":{"index_list":[]},"evaluate_ab_params":"","evaluate_common_params":""}},"sequence_id":"%s","channel":2,"version":"1"}`, convID, randomUUID())
	status, _, raw, err := c.doJSON(ctx, cookie, http.MethodPost, "/im/chain/single"+rcQuery(device), body)
	if err != nil {
		return nil, err
	}
	// 401/403 说明会话已经不可用 —— 直接判认证失败,别在死号上白等到超时。
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return nil, fmt.Errorf("%w: chain http %d", ErrAuth, status)
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("%w: chain http %d", ErrTemporaryUpstream, status)
	}
	return parseChainForVideo(raw)
}

// messageBlock 消息链里的内容块(只声明用到的字段)
type messageBlock struct {
	BlockType int `json:"block_type"`
	Content   struct {
		Text *struct {
			Text string `json:"text"`
		} `json:"text_block"`
		Creation *struct {
			Creations []struct {
				Video *struct {
					VID         string  `json:"vid"`
					Status      int     `json:"status"`
					DownloadURL string  `json:"download_url"`
					Duration    float64 `json:"duration"`
					Width       string  `json:"width"`
					Height      string  `json:"height"`
				} `json:"video"`
			} `json:"creations"`
		} `json:"creation_block"`
	} `json:"content"`
}

// parseChainForVideo 从消息链响应里找 creation_block 里的视频;找不到产物时再判定终态原因
// (内容拒答 / 游客 / 额度)。先扫产物再判原因,避免同一条链里既有产物又有文案时判错。
func parseChainForVideo(raw []byte) (*VideoResult, error) {
	var j struct {
		DownlinkBody struct {
			Pull struct {
				Messages []struct {
					UserType    int            `json:"user_type"`
					ContentType int            `json:"content_type"`
					Content     string         `json:"content"`
					Blocks      []messageBlock `json:"content_block"`
				} `json:"messages"`
			} `json:"pull_singe_chain_downlink_body"`
		} `json:"downlink_body"`
	}
	if err := json.Unmarshal(raw, &j); err != nil {
		return nil, nil // 结构不认识就继续轮询
	}
	messages := j.DownlinkBody.Pull.Messages

	// 第一遍:找产物
	for _, m := range messages {
		for _, b := range m.Blocks {
			if b.BlockType != blockTypeCreation || b.Content.Creation == nil {
				continue
			}
			for _, cr := range b.Content.Creation.Creations {
				if cr.Video == nil || strings.TrimSpace(cr.Video.DownloadURL) == "" {
					continue
				}
				w, _ := strconv.Atoi(cr.Video.Width)
				h, _ := strconv.Atoi(cr.Video.Height)
				return &VideoResult{
					ConversationID: extractConvIDFromRaw(raw),
					VideoURL:       cr.Video.DownloadURL,
					VID:            cr.Video.VID,
					Duration:       cr.Video.Duration,
					Width:          w,
					Height:         h,
					ImageTokens:    -1,
				}, nil
			}
		}
	}

	// 第二遍:没有产物 → 看上游到底说了什么。**只看助手消息**(user_type=2):
	// 用户消息里就是提示词原文,若也参与匹配,"额度已用完""游客模式"这类词会被
	// 当成上游拒绝,轻则误报额度、重则误判认证失败把账号打死。
	for _, m := range messages {
		if m.UserType != assistantUserType {
			continue
		}
		text := assistantText(m.Content, m.Blocks)
		if sentence := refusalSentence(text); sentence != "" {
			return nil, newContentRejected(sentence)
		}
		if strings.Contains(text, "游客模式") {
			return nil, fmt.Errorf("%w: 游客模式(请重新登录后复制 cookie)", ErrAuth)
		}
		if isQuotaText(text) {
			return nil, newQuotaExhausted(quotaSentence(text))
		}
	}
	return nil, nil
}

func extractConvIDFromRaw(raw []byte) string {
	if m := reConvID.FindSubmatch(raw); len(m) == 2 {
		return string(m[1])
	}
	return ""
}

// doJSON 用 tls-client(Chrome JA3,可走代理)向 dola 发普通接口请求。
func (c *Client) doJSON(ctx context.Context, cookie, method, path, body string) (int, http.Header, []byte, error) {
	client, err := c.newTLSClient(defaultTimeoutSeconds)
	if err != nil {
		return 0, nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, webOrigin+path, bytes.NewReader([]byte(body)))
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("accept", "application/json, text/plain, */*")
	req.Header.Set("accept-language", "zh-CN")
	req.Header.Set("agw-js-conv", "str")
	req.Header.Set("content-type", "application/json; encoding=utf-8")
	req.Header.Set("origin", webOrigin)
	req.Header.Set("referer", webOrigin+"/chat/")
	req.Header.Set("user-agent", userAgent)
	req.Header.Set("cookie", cookie)
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("%w: %v", ErrTemporaryUpstream, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, raw, nil
}

func (c *Client) newTLSClient(timeoutSeconds int) (tlsclient.HttpClient, error) {
	if timeoutSeconds <= 0 {
		timeoutSeconds = defaultTimeoutSeconds
	}
	opts := []tlsclient.HttpClientOption{
		tlsclient.WithTimeoutSeconds(timeoutSeconds),
		tlsclient.WithClientProfile(profiles.Chrome_120),
		tlsclient.WithRandomTLSExtensionOrder(),
	}
	if _, proxy := c.config(); proxy != "" {
		opts = append(opts, tlsclient.WithProxyUrl(proxy))
	}
	return tlsclient.NewHttpClient(tlsclient.NewNoopLogger(), opts...)
}

// rcQuery 普通接口的公共 query(与网页端一致)。
func rcQuery(d Device) string {
	if strings.TrimSpace(d.Region) == "" {
		d.Region = "HK"
	}
	vals := [][2]string{
		{"version_code", versionCode}, {"language", "zh"}, {"device_platform", "web"},
		{"doubao_device_platform", "web"}, {"aid", dolaAID}, {"real_aid", dolaAID},
		{"pkg_type", "release_version"}, {"device_id", d.DeviceID}, {"pc_version", pcVersion},
		{"doubao_pc_version", pcVersion}, {"web_id", d.WebID}, {"tea_uuid", d.TeaUUID},
		{"region", d.Region}, {"sys_region", d.Region}, {"samantha_web", "1"},
		{"web_platform", "browser"}, {"use-olympus-account", "1"}, {"web_tab_id", d.WebTabID},
	}
	var b strings.Builder
	b.WriteString("?")
	for i, kv := range vals {
		if i > 0 {
			b.WriteString("&")
		}
		b.WriteString(kv[0])
		b.WriteString("=")
		b.WriteString(kv[1])
	}
	return b.String()
}

func completionPath(d Device) string {
	return "/chat/completion" + rcQuery(d)
}

// buildCompletionBody 组装视频生成请求体(结构照抄网页端)。
//
// ratio 透传到 ability_param —— 它是上游的必填项。
//
// 这里**不写 resolution**:实测 ability_param 只要带上该字段(任何取值,含
// "720p" / "1080p"),上游一律回 710022002,省略才出片。清晰度档位只留在
// 服务层用于计费口径换算,绝不发给上游。
func buildCompletionBody(prompt, model string, duration int, ratio string) (string, error) {
	abilityParam := map[string]any{
		"model":    model,
		"duration": duration,
		"input_box_content": map[string]any{
			"user_input_content":   prompt,
			"reply_message_format": fmt.Sprintf("生成视频:%s", prompt),
		},
	}
	if r := strings.TrimSpace(ratio); r != "" {
		abilityParam["ratio"] = r
	}
	ap, err := json.Marshal(abilityParam)
	if err != nil {
		return "", err
	}
	payload := map[string]any{
		"client_meta": map[string]any{
			"local_conversation_id": "local_" + strconv.FormatInt(time.Now().UnixMilli(), 10),
			"conversation_id":       "",
			"bot_id":                botID,
			"last_section_id":       "",
			"last_message_index":    nil,
			"local_permissions": []map[string]any{
				{"permission_name": "ACCESS_COARSE_LOCATION", "status": 2},
				{"permission_name": "ACCESS_FINE_LOCATION", "status": 2},
				{"permission_name": "ACCESS_BACKGROUND_LOCATION", "status": 2},
			},
		},
		"messages": []map[string]any{{
			"local_message_id": randomUUID(),
			"content_block": []map[string]any{{
				"block_type": blockTypeText,
				"content": map[string]any{
					"text_block": map[string]any{
						"text":          fmt.Sprintf("生成视频:%s", prompt),
						"icon_url":      "",
						"icon_url_dark": "",
						"summary":       "",
					},
					"pc_event_block": "",
				},
				"block_id":      randomUUID(),
				"parent_id":     "",
				"meta_info":     []any{},
				"append_fields": []any{},
			}},
			"message_status": 0,
		}},
		"option": map[string]any{
			"send_message_scene":       "",
			"create_time_ms":           time.Now().UnixMilli(),
			"unique_key":               randomUUID(),
			"need_create_conversation": true,
			"conversation_init_option": map[string]any{"need_ack_conversation": true},
			"sse_recv_event_options":   map[string]any{"support_chunk_delta": true},
			"recovery_option": map[string]any{
				"is_recovery": false, "req_create_time_sec": time.Now().Unix(), "append_sse_event_scene": 0,
			},
			"model_config": map[string]any{"model_item_key": "", "model_extra_params": map[string]any{}},
			"aggregate_params": map[string]any{
				"conversation_mode": "", "mode_id": "", "model_item_key": "",
				"agent_mode": "", "reasoning_effort": "", "provider_id": "",
			},
			"regen_query_id":              []any{},
			"edit_query_id":               []any{},
			"related_deleted_message_ids": map[string]any{},
			"connector_info_list":         []any{},
		},
		"chat_ability": map[string]any{
			"ability_type":  abilityVideo,
			"ability_param": string(ap),
		},
		"user_context": []any{},
		"ext": map[string]any{
			"answer_with_suggest":           "0",
			"sub_conv_firstmet_type":        "1",
			"collection_id":                 "",
			"is_finish":                     "1",
			"conversation_init_option":      `{"need_ack_conversation":true}`,
			"commerce_credit_config_enable": "0",
		},
	}
	out, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// ---- 小工具 ----

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
