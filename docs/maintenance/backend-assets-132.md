# 后端资产维护归并（132）

本分支自 `custom` 的 `80d96e1eef671ed3ad65c9a8b201bab1a3c26b89` 起步，**仅用于本地集中维护，不作本轮生产构建输入**。按资产台账及已验冻结源码分批并记具名离线回归，业务或依赖不明确时保留原件，不跨范围迁移。生产候选、回退、独立门户、升级树和正式 `custom` 不在本分支操作范围。

- S2A-001/004/006：只查现有 Git，不重放旧实现。S2A-002：配置规范，不导入配置。S2A-003/008 及 S2A-007 的门户/界面部分：不移植。未验实验、待决兼容、生产数据修改与迁移均排除。
- 顺序：S2A-009、010、016 各自确认和提交；再复核桥接、015/018/019，按明示有效范围查 011/012，然后 013/014/017。测试用已记录的一组正反对照；不能把仅通过组件回归写作真实链路签收。
- S2A-020：独立组件已在本地 `custom`，未安装运行时路由；Hermes 已独立复跑 176 项退出 0。发布继续用现役 `651ed880…` 冻结源码加原模块增量，未放行；真实七案、完整分类终态是否在 2 秒内及兼容回退仍为独立门禁。正式资产清单由既有登记流程生成，本文件不替代。

## S2A-009：Antigravity 有界自愈

按 `7deeffb74` 原审核补丁移植 10 个文件；保留现有同账号预算，一次重试，不重放已提交内容、不扩展冷却或计费行为。冻结现役文件与原补丁四处有后续差异，本批不整文件覆盖。原基线搭载已审核断言的 `009-red.log` 退出 1：六个 Responses/Chat 未提交 malformed 控制收到提前 502，四个正常对照通过。`009-green.log` 退出 0，88 个具名测试及子例；覆盖两个兼容入口、提交后不重放和部分用量。实际选择器在同名 `.selector`。

## S2A-010：原生子卡只读入口

两个原生入口、用户范围和投影 SQL 已存在。仅移植 `651ed880…` 的 handler 响应接线，返回现有 `accounts` 和 `subscription_summaries` 投影；保留 custom 的查询、卡期、5h/7d 及金额逻辑，不移植另有语义的履约/上游快照字段和退役 Node。`010-red.log` 两个实际注册成功入口缺摘要字段，退出 1，未授权/坏参数对照通过。`010-green.log` 28 个具名测试及子例通过，退出 0。

## S2A-016：本地余额错误 Ops 分类

从冻结现役移植普通按量余额拒绝处的单行本地 `billing_error` 标记及 Ops 测试。余额阈值、客户端 403、Google、订阅、Key 429、真实上游同码错误和历史库记录不变。`016-red.log` 退出 1，两个本地余额对照被归为 `api_error`，上游控制通过；`016-green.log` 退出 0，19 个具名测试及子例。

## S2A-011：已发布 Chat 请求侧中和

只移植冻结现役的标准 `/v1/chat/completions` 原生 API Key Chat、API Key → Responses、OAuth → Codex 转换路径已验钩子及规则。只处理匹配的 system/developer 开头，保留业务内容、角色、消息和工具；不复用旧 Antigravity 响应改写或扩展到其他平台。`011-red.log` 传输保真对照通过、四条指令策略对照失败（退出 1）；`011-green.log` 179 个具名测试及子例通过（退出 0）。原生 API Key HTTP `/v1/responses` 已单独移植：`011-responses-red.log` 两个明确 SDK/CLI 开头失败、其余对照不变；补齐原 JSON 依赖后 `011-responses-final.log` 退出 0，41 个具名测试及子例。compact、替代路径、无 HTTP 标志和非精确注册路径仍不改；SVG 接点留给专项路由批。

## S2A-012：已发布的管理员只读状态子集

从冻结现役只移植 `GET /api/v1/admin/accounts/:id/claude-supply`、原账号快照回读及设置格式。沿用当前合规与管理员守卫，额外保持 JWT 会话要求；不返回绑定或凭据。不新增重绑、启停/`disabled` 或迁移、无任何写入。`012-read-red.log` 缺路由返回 404；`012-read-green.log` 用未确认合规的合成夹具得到 423，未改生产守卫；补齐合法的合成确认后 `012-read-final.log` 50 个具名用例通过，退出 0。

已发布 POST 重绑另批移植：`012-rebind-red.log` 缺路由返回 404；`012-rebind-final.log` 57 个用例退出 0，含管理员 JWT + step-up、旧 revision 拒绝、仅现有记录改绑、无 toggle、原审计动作/省略请求体、SQL 账号锁和设置值 CAS 的正反对照。SQL 采用合成驱动测试，非真实 PostgreSQL 或生产写入。未新增资格、启停、`disabled` 或迁移；供给选择/dispatch 不在该批。

## S2A-013：资格谓词回读，选择器不接线

`012` 的旧重绑已使用现役同一资格谓词。补回两条冻结无网断言，验证旧 `purpose` 兼容、无到期可用以及到期不复活。`013-admission-readback.log` 退出 0；没有改变谓词。确定性排序、逐供给独立读与派发未宣称覆盖。

## 遗留与冻结发布线

- 桥接依赖及 015/018/019：`custom` 无 `WithOpenAIAnthropicMessagesScheduling`、`OpenAIAnthropicMessagesGroupID`、已复核的 `OpenAIAnthropicMessagesTarget`，也无 `NewAnthropicLocalText` 和原生预算门槛。已有 `ForwardAsAnthropic` 不等于该宿主。不能把本地裁剪、原生预算或过载恢复套到现有普通路径代替；保留原补丁、选择器和出站测试，下批应在限定桥接准入、映射和同协议换号边界后逐项移植。020 已有停止词参数校验不等于 019 可见正文截断。
- 013/014/017：`custom` 缺供给客户权限重读 `GetByIDForAuth`、`HostingUsageObservation` 及专项发送和原账务接点。只验证已移植资格谓词；跨平台顺序、SVG 和纯作答注册入口、回交、计费均保留为遗留。不补未验意图或系统兼容规则。011 的 SVG 请求中和接点随其宿主保留。
- 001/004/006 已做 Git 符号和提交读回，未重放。010 的用途是原生只读子卡接口，不用生产后续的托管/卡期/计费模型覆盖当前维护语义。未纳入项、回退、验收和引用均不得清理。
- 020：本地 `custom` 已快进至第 131 轮组件提交；登记输入记录为 `020-maintenance-event.json`，生成清单未手改。现役冻结源码加模块增量的 HOLD 制品和证据校验不变；本轮没找到附批准隔离实例与分类调用级 HTTP/首字节观测的记录，七案未运行，2 秒未调；原回退 `disabled` 不兼容的离线证据仍有效，不以新维护线重绑代替兼容回退。未发真实请求、不合、不推、不部署。

累积代码树受影响回归：`maintenance-combined.log` 七包、567 个具名测试及子例，内层退出 0。原始选择器、逐批源码摘要与原日志存于私有证据目录 `custom-asset-consolidation/t3-132.MXDf6D`；未跑全仓/真实上游。

## 2026-12-15 收口更新（`custom` 已全部吸收剩余独立补丁）

上述遗留项已在 `custom` 分支无损补齐（保留 `custom` 原有五小时限额及 `internal/fulfillment`、`internal/hosting` 域模型，未整树覆盖）：
- `dd6980cfe`：管理员 `PATCH /api/v1/admin/accounts/:id/claude-supply` 启停、`CreateClaudeSupply` 及 `disabled` 状态兼容读。
- `35f55c7a2`：OpenAI-in-Anthropic Messages 桥接宿主、S2A-015 过载换号、S2A-018 原生预算、S2A-019 停止词截断及 `sol-disabled-effort`（`thinking.type=disabled → low`），移除被完整版取代的 `anthropic_local_stop_validation.go`。
- `4ece30041`：Antigravity 流式签名预算、净化器与 generic 429 作用域收口。
- `b37b189f2`：S2A-013/014/017/020 统一 Claude 供给选择/派发、SVG、纯作答与身份语义分流运行时接线、`GetByIDForAuth` 与 `CanonicalMessages`，移除被完整版取代的 `gateway_identity_intake.go` 与 `gateway_identity_classification_response.go`。
- 离线回归：`apicompat`、`antigravity`、`repository`、`handler`、`service`、`routes`、`middleware` 受影响套件全绿，且 `CGO_ENABLED=0 go build -tags embed ./cmd/server` 发行构建退出 `0`。
