# Dola 签名 SDK 来源说明(bdms-sdk.js)

`bdms-sdk.js` 是 **dola.com 页面自带的前端安全 SDK**(字节 bdms / 风控签名 SDK),
本项目**原样内嵌、不做任何修改**,唯一用途是在服务端进程内(Dop251/goja)生成
`/chat/completion` 所需的 `a_bogus` 签名参数 —— 这样 Dola 渠道不需要浏览器。

| 项 | 值 |
| --- | --- |
| 来源 | `https://sf-flow-web-cdn.ciciai.com/obj/ocean-flow-web-sg/dola_web/static/js/async/bdms-sdk.<hash>.js` |
| 抓取方式 | webpack 异步 chunk(页面 `chat` 路由加载),也可直接从 dola 网页 DevTools 的 Network 里另存 |
| 仓库内本次版本 | `bdms-sdk.js`(抓取于 2026-09) |
| SHA256 | `ceac08af90a0ad7690473b42c421433756f112bfb8a28f611718e0c32446387c` |
| 版权 | 归字节跳动 / dola.com 所有,仅作协议对接用途;如涉版权争议,删掉该文件并改用 `cmd/dola-bridge`(浏览器签名)即可 |
| 许可证提示 | 文件头注释引用了同目录的 `*.LICENSE.txt`,上游未随 chunk 提供,故本仓库不含 |

## 它在进程里怎么跑

1. `assets/bdms-shim.js` 先补出浏览器环境(`window`/`document`/`navigator`/`crypto`/...),
   并模拟 webpack loadable 运行时(`__LOADABLE_LOADED_CHUNKS__.push` + `__webpack_require__`);
2. 载入本文件后 `__webpack_require__(633286)` 执行它的入口模块 → `window.bdms` 就绪,
   同时它会把 `window.fetch` 换成签名包装器;
3. `window.bdms.init({pageId, paths:{include:[...]}})` 打开签名开关(白名单路径才会补签名);
4. 调 `window.fetch(url, {method, body})` 时包装器给 URL 追加 `a_bogus`,垫片里的 fetch 桩
   只把结果记下来(**不出网**),由 `signer.go` 取走。

## 上游 SDK 更新了怎么办

1. 重新下载新的 `bdms-sdk.<hash>.js`,覆盖 `assets/bdms-sdk.js`;
2. 在浏览器控制台执行 `window.bdms.init.toString()` 或看入口模块号,确认 `signer.go` 里的
   `sdkEntryModule` 常量是否仍是 `633286`(模块号变化时需要同步改);
3. 若 `paths.include` 白名单或 `pageId` 有变,同步更新 `signer.go` 的 `signerInitConfig`;
4. 跑 `go test ./internal/provider/dola/... -count=1`(内置自检会验证能否产出 `a_bogus`);
5. 更新上表的 SHA256 与抓取时间。

> 应急:若上游大改导致内置签名长期失效,启动 `cmd/dola-bridge` 并在站点配置里填
> `dola.bridge_url`,生成请求会改由 Chrome 桥代发(留空则用内置签名)。
