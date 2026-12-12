# Lex Twitter/X 访问能力：实测与改进方案

> 状态：研究发现，待修复
> 关联提案：[`proposal-x-twitter-hook.md`](proposal-x-twitter-hook.md)
> 实测日期：2026-10-10
> 环境：Go `1.25.5 windows/amd64`

## 一、实测结论（端到端）

用 lex 自身的 `web_fetch` 与直连 `api.fxtwitter.com` 交叉验证。

- 单推文 + 评论区：可用。`https://x.com/elonmusk/status/2096844931520225342` 返回推文正文与约 35 条高赞回复，含 `likes/reposts/replies/views/时间` 元数据。
- 用户时间线：可用。`GET /2/profile/elonmusk/statuses` 实测 HTTP `200`，返回 20 条结果。
- 单推文裸端点：可用。`GET /2/status/...`、`GET /2/thread/...` 均实测 `200`。
- 关键词搜索：不可用。`GET /2/search?q=golang` 恒返回 HTTP `404` 与 `{"code":404,"results":[],"cursor":{"top":null,"bottom":null}}`。FxEmbed 已知问题见 <https://github.com/FxEmbed/FxEmbed/issues/2303> ；第三方参考记载 X 搜索后端经常拒绝公共实例访客会话，此时返回 `code:404` 且 `results:[]`，应视作 search unavailable 而非 no matches。
- 直接 fetch 兜底：低保真。直连 `x.com/<user>/status/<id>` HTML（约 206KB）仅能提取首屏可见文本，评论被 Show more 截断，正文依赖 JS 渲染；但页内 `og:description` 恰含推文正文、`og:title` 为作者。
- 单元测试：`go test ./pkg/hook/ -run TestX` 全部 PASS（7 项），但均基于 `httptest` 桩，未覆盖真实 `/2/search` 恒 404。

## 二、实现定位

- Hook 接口与注册：[`Hook`](../pkg/hook/registry.go:10)、[`Register()`](../pkg/hook/registry.go:36)、[`Match()`](../pkg/hook/registry.go:41)。
- X hook 主体：[`XHook`](../pkg/hook/x.go:47)、[`Match()`](../pkg/hook/x.go:56)、[`Fetch()`](../pkg/hook/x.go:62)。
- URL 分类与正则：[`classifyXURL()`](../pkg/hook/x.go:75)、[`xStatusRe`](../pkg/hook/x.go:40)/[`xSearchRe`](../pkg/hook/x.go:41)/[`xProfileRe`](../pkg/hook/x.go:42)/[`handleRe`](../pkg/hook/x.go:43)。
- FxTwitter 调用与端点映射：[`xFetchFxtwitter()`](../pkg/hook/x.go:163)、[`switch info.kind`](../pkg/hook/x.go:164)。
- 404 双义处理：[`xFetchFxtwitter()`](../pkg/hook/x.go:198)。
- 输出组装：[`formatConversation()`](../pkg/hook/x.go:229)、[`formatSearchResults()`](../pkg/hook/x.go:248)、[`formatStatus()`](../pkg/hook/x.go:259)。
- 抓取链与并发：[`fetchWithChain()`](../pkg/clawer.go:188)、[`FetchSingle()`](../pkg/clawer.go:165)、[`FetchAll()`](../pkg/clawer.go:135)、[`AcquireHost()`](../pkg/clawer.go:75)。
- 远端注入：[`ExaFetcher`](../pkg/hook/registry.go:24)，由 [`search.init()`](../pkg/search/exa.go:253) 注入。
- 设计文档：[`proposal-x-twitter-hook.md`](proposal-x-twitter-hook.md)（状态标注待评审，但实现已落地）。

## 三、缺陷清单

- B1 搜索链路静默失效。`/2/search` 恒 404，而 [`x.go:199`](../pkg/hook/x.go:199) 把 search 的 404 当作空结果返回 `""`，[`Fetch()`](../pkg/hook/x.go:67) 见 `err==nil` 便不再降级，最终返回空串且 `IsError=false`。违反提案验收 §7.2。
- B2 保留路径误匹配为 profile。[`xProfileRe`](../pkg/hook/x.go:42) 把 `x.com/home`、`x.com/explore`、`x.com/notifications`、`x.com/messages`、`x.com/settings`、`x.com/i/lists/123` 全部解析成 handle，随后请求 `/2/profile/<保留字>/statuses` 得 404 当空结果。
- B3 丢弃 `thread` 字段。[`xConversation`](../pkg/hook/x.go:147) 无 `thread` 字段；实测 conversation 响应含 `thread`（长线程即作者自回复链），作者线程链被完全丢弃。
- B4 端点选择不当。status 场景用 `/2/conversation/{id}` 而非 `/2/status/{id}`/`/2/thread/{id}`（[`x.go:166`](../pkg/hook/x.go:166)）。
- B5 无查询参数。未传 `count`/`cursor`/`ranking_mode`/`lang`/`feed`，固定上游默认页且不翻页。
- B6 未复用远端 Exa。[`PreferRemote()`](../pkg/hook/x.go:53) 恒 `false`。
- B7 限流键不匹配。[`FetchAll()`](../pkg/clawer.go:152) 用 `HostOf(target)`=`x.com` 取槽位，但请求实际发往 `api.fxtwitter.com`，[`XHook.Fetch()`](../pkg/hook/x.go:62) 内部未再限流。
- B8 兜底质量差。[`xDirectFetcher`](../pkg/hook/x.go:18) 复用 [`HTMLHook.Fetch()`](../pkg/hook/html.go:35)，未利用 `og:title`/`og:description`。
- B9 partial 仅标注不续取。[`formatConversation()`](../pkg/hook/x.go:242) 见 `cursor.bottom` 只追加文字提示。

## 四、改进方案

### P0 立即修复

1. 搜索降级链。将 search 端点从恒失效的 [`/2/search`](../pkg/hook/x.go:170) 改为仍可用的 `/2/typeahead`/`/2/trends`，或对 search URL 降级到 [`DDGSearcher`](../pkg/search/ddg.go:23) 以 `site:x.com <q>` 检索；并把 search 的 404 从空结果改为可用性失败标记。
2. 收紧 [`classifyXURL()`](../pkg/hook/x.go:75) 与 [`xProfileRe`](../pkg/hook/x.go:42)：加保留路径白名单（`home`/`explore`/`notifications`/`messages`/`settings`/`i`/`search`/`compose`）直接判不匹配，交回 [`HTMLHook`](../pkg/hook/html.go:35)；并特判 `x.com/i/status/<id>` 合法形态。
3. 修复限流键：在 [`XHook.Fetch()`](../pkg/hook/x.go:62) 内对 `api.fxtwitter.com` 显式 [`AcquireHost("api.fxtwitter.com")`](../pkg/clawer.go:75)。

### P1 补全能力

1. 端点映射重构（改 [`switch info.kind`](../pkg/hook/x.go:164)）：status 首选 `/2/status/{id}` 或 `/2/thread/{id}`；profile 补 `/2/profile/{handle}` 元数据。
2. 结构体补 `Thread` 字段（改 [`xConversation`](../pkg/hook/x.go:147)），[`formatConversation()`](../pkg/hook/x.go:229) 先输出作者线程链再输出 `replies`。
3. 参数化与翻页：为 [`xFetchFxtwitter()`](../pkg/hook/x.go:163) 增加 `count`/`cursor`/`ranking_mode`/`feed`/`lang`；`char` 预算充足时按 `cursor.bottom` 续取。
4. 兜底增强：直接 fetch 分支优先解析 `og:title`（作者）+ `og:description`（正文）构造最小结果，再回落整页提取。

### P2 语义与鲁棒性

1. 结果状态语义化：区分 `unavailable`/`partial`/`empty`。
2. 评估 Exa 补充：可选让 [`PreferRemote`](../pkg/hook/registry.go:17) 对 X 为真，或本地优先、远端补充去重合并。
3. 若 FxTwitter 对超大 viral 线程静默截断，再评估提案附录 A 的 gobird（注意 ToS 与封号风险）。

## 五、风险与依赖

- 无新增依赖，全部走标准库 `net/http`+`encoding/json`。
- FxTwitter 要求非空 `User-Agent`，lex 用 [`UA`](../pkg/clawer.go:18)；本机实测连通正常。当前 [`UA`](../pkg/clawer.go:18) 含占位符 `[IP]`，属可疑常量，建议核对。
- 上游为第三方公共索引（非官方），`/2/search` 已实证不可用，任何完整 X 覆盖的验收假设均不成立。

## 六、验收对照

- §7.1 status 返回推文+作者+元数据：已满足。
- §7.2 线程/评论区返回 replies：部分满足，评论可返回但作者 `thread` 被丢弃，search 形态完全不满足。
- §7.3 FxTwitter 失败降级直接 fetch：链路存在但保真度低。
- §7.4 `char` 预算截断 + `query` 语义重排：满足。
- §7.5 无新增工具/依赖、向后兼容：满足。

## 七、核心结论

lex 的 X/Twitter 在单推文+评论与用户时间线两条路径上工作正常，但关键词搜索完全失效且被静默吞掉，作者线程被丢弃，保留路径被误判为用户名。前三处为可低成本的 P0 修复，随后以 P1 补全端点与查询参数即可显著提升覆盖度。
