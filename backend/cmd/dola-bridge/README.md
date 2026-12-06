# dola-bridge

Dola(dola.com)渠道的**浏览器签名 / 执行桥**(可选应急组件)。

> **默认不需要它。** Dola 渠道已经把页面安全 SDK 内嵌进后端用 goja 运行
> (`internal/provider/dola/signer.go` + `assets/bdms-sdk.js`),在进程内直接算 `a_bogus`,
> 全程无浏览器,`dola.bridge_url` 留空即为默认。只有在内嵌 SDK 因上游发版而失效、需要
> 临时顶上的时候,才启动本桥并在后台把 `dola.bridge_url` 填成桥地址(填了就走桥)。

## 为什么需要它

dola 的生成接口(`/chat/completion`)被字节风控保护:URL 上必须带 `msToken` + `a_bogus`
两个签名参数,由页面里的安全 SDK(`bdms`)在 `fetch` 调用时自动追加。纯 HTTP 复刻签名
既不稳定、也会随前端发版失效,所以这里让真实浏览器来完成签名 —— 作为内置签名失效时的兜底。

桥的职责:

1. 持有 Chrome(默认无头);
2. 每个账号一个**独立临时 profile**(cookie 天然隔离),注入后端传来的 cookie 后打开
   `https://www.dola.com/chat/`;
3. 收到 `/execute` 时,在页面上下文里执行 `fetch`(页面 SDK 自动补签名),把响应文本回传。

后端拿到 SSE 会话 ID 后,自行轮询取片、下载视频 —— 这些接口不需要签名。

## 运行

```bash
# 构建
go build -o dola-bridge ./cmd/dola-bridge

# 启动(必须给海外出口代理:生成接口对地区有限制)
./dola-bridge -addr 127.0.0.1:9922 -proxy http://127.0.0.1:7890
```

参数:

| 参数 | 默认 | 说明 |
| --- | --- | --- |
| `-addr` | `127.0.0.1:9922` | 监听地址 |
| `-chrome` | 自动探测 | Chrome 可执行文件路径(也可用环境变量 `DOLA_CHROME_PATH`) |
| `-proxy` | 环境变量 `DOLA_PROXY` | Chrome 出站代理,生成接口只对海外 IP 开放 |
| `-headless` | `true` | `false` = 有头模式(需要桌面环境) |
| `-user-data-dir` | 每会话临时目录 | 指定固定 profile(调试用;日常不要共用) |
| `-idle-timeout` | `30m` | 账号会话空闲多久后关掉对应 Chrome |

## 接口

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| `GET` | `/health` | `{"ok":true,"chrome":true,"sessions":N,"headless":bool}` —— **后端探活走这条** |
| `GET` | `/healthz` | 兼容别名,等价于 `/health` |
| `POST` | `/execute` | `{cookie, path, body, method?}` → `{status, text, msToken, agwLogin, error}` |
| `POST` | `/release` | `{cookie}` → 关掉该账号的浏览器会话(**仅运维手动用**,后端不调用) |

`/execute` 里的 `path` 允许相对路径(`/chat/completion?...`),桥会补上 `https://www.dola.com`。

响应里 `text` 与 `error` 是后端唯一读取的两个字段;`status` / `msToken` / `agwLogin`
按契约一并返回,便于排障时人肉查看。`/execute` 的请求体**没有** `headers` 字段 ——
后端 `bridgeRequest` 未定义它,桥固定使用与后端直连路径相同的两个头
(`content-type: application/json`、`agw-js-conv: str, str`)。

## 后端接入

1. 后台「Dola 签名桥」卡片填入桥地址(`dola.bridge_url`,如 `http://127.0.0.1:9922`),
   保存后立即生效;「测试」按钮只会打 `GET /health`,不消耗额度;
2. 平台代理(`dola.platform_proxy` / 后端 `proxy.url`)要覆盖桥所在机器的出站,
   因为流量实际是从桥的 Chrome 发出去的;
3. 后台账号管理导入 dola cookie(需含 `sessionid` 与 `sid_guard`,且必须为登录态)。

桥地址留空时后端走内置 goja 签名,不产生任何桥请求。

## 已知边界

- 每个活跃账号 ≈ 一个 Chrome 进程(内存数百 MB),`-idle-timeout` 到期自动回收;
- 桥进程崩溃/Chrome 退出时,会话会在下次请求时自动重建;
- 同一账号的请求串行执行(与后端「每账号 1 并发」策略一致);
- 高频请求会触发上游风控(错误码 `710022002`),后端已映射为「临时错误」并触发换号;
- 桥**不做**额度与计费判断,只负责签名与转发;计费完全在后端。
