# Sub2API 防穿帮模块：剩余工作与验收

以[防穿帮模块需求](../specs/2026-12-02-anti-fool-module-requirements.md)为准。本页只列未完成事项，不重开已发布功能。已交付、验证结果和制品证据查 Obsidian《Sub2API 二开资产清单》。本计划不授权生产写入、真实付费请求或发布。

## 1. 在升级候选上验证已发布能力

- [ ] 升级会话单独处理官方基线及归并；用资产清单所列、与生产 ELF 对应的冻结源码和用例做对照，只移植候选缺失的行为。不整条合入旧 `0.2.21` 整理分支，不整文件覆盖共享鉴权、路由或计费。验证通过后归档到正式 `custom`。
- [ ] 注册 HTTP 入口回归：身份和 SVG 条款（[旧条号追溯](../specs/2026-12-02-anti-fool-module-requirements.md#7-旧条款追溯)，含 799／800／801 UTF-8 字节和 SVG 输入边界）、SVG 上游不绑客户组、账号级统一资格、精确型号、确定性排序、发前复核；普通工具续轮及原账务不回归。沿用 `TestIdentityFirstReleaseHTTP`、`TestSVGPurposeSupplyAccountAllowedWithoutGroupBinding` 及具名边界回归。章节顺序不作为运行优先级。
- [ ] 用 `TestReasoningSystemHTTP` 等覆盖直接作答与代码／工具对照，验证非空工具声明必须保留原请求并走普通路；改写系统指令措辞不改变分类标签，受支持 `system` 原样送原生，缓存和不兼容供给不被静默降级。分类器故障、确定空池、未知库存、已发送分别验证；成功用同一请求 ID 核实际账号、出站型号、有效正文、正常终态和一次原订阅账。
- [ ] 分开记录离线替身、真实分类器和真实上游的结果。真实业务验收如获另行授权，用合成业务请求走正式入口回查；不以历史现场的结构样本、账号直测或外部指纹代替实际网关路由证据。
- [ ] **补 SVG 成品两项缺口（主需求 §4）。** 用「生成 SVG 图标，不要 PNG」与「只生成 PNG」做入口对照：按实际交付目标判定，不能因为提到非目标格式而排除。用正式入口替身核上游生成的完整 SVG（含正常终态），并对照截断、畸形及不合规成品；只校验用户带来的原稿不算完成。继续保留原路径、出站次数及原归账边界，不改身份分类。
- [ ] **请求侧中和只补升级回归。** 从[已独审的冻结资料](/home/thxp/.hermes/backups/sub2api/legacy-board-retained-evidence/attachments/Run476-HANDOFF.md)逐路对照新候选，保留有效角色、业务指令与用户内容；对照兼容出站、发前换供给后的重新构包，以及工具、签名、SSE 终态和真实用量。只复跑新候选缺证据或受影响的路径，不从旧看板重启开发，也不把历史离线结果写成新版本已验。

### 1.1 身份入口：语义判定与同请求诊断

**前置门槛：**以[主需求 §2.1 结构与资格](../specs/2026-12-02-anti-fool-module-requirements.md#21-结构与资格)、[§2.2 语义判定](../specs/2026-12-02-anti-fool-module-requirements.md#22-本次问询的语义判定)、[§2.3 专项履约与回交](../specs/2026-12-02-anti-fool-module-requirements.md#23-专项履约与回交)和[§2.4 诊断与验收](../specs/2026-12-02-anti-fool-module-requirements.md#24-同请求诊断与验收)为准。仅在获准的隔离范围实现和离线验证；真实上游验收及发布另行放行。本节仅在有既有专项资格的 Anthropic 分组 `/v1/messages` 路径验身份分类；自有 Codex 指该分组内选中的、已打开 Messages 桥接的 OpenAI OAuth 账号。OpenAI 分组入口保持普通转发，不调用本专项分类器、不分流，也不作为本项验收对象；§1.2 的预算与推理兼容、原生升级和门户不纳入本节。不改 `settings` 专项池、专项选号顺序、管理员启停、SVG、纯作答（含数学）或原账务。第三步仅修 §5.2 既有正文保真规则，不改触发和分支。

**历史离线证据（不签收新接线）：**规则型补丁只作 A/B；[语义接线回执](/home/thxp/.hermes/cache/scratch/sub2api-identity-intent-651ed880-t3/t3-semantic-receipt.json)与[隔离诊断回执](/home/thxp/.hermes/cache/scratch/sub2api-identity-intent-651ed880-t3/t3-diagnostic-receipt.json)记录原回环替身、同请求诊断及终态关联。[两条原话的 HTTP 回放](/home/thxp/.hermes/cache/scratch/identity-site-replay.Mt1LaF/replay.log)使用人工标签，不证明真实分类效果。[此前东芝归并清单](/home/thxp/.hermes/cache/scratch/sub2api-identity-intent-651ed880-t3/toshiba-consolidated.VOKGFF/delivery/manifest.json)、[冻结输入](/home/thxp/.hermes/backups/sub2api/identity-classifier-handback-pending-merge/manifest.json)及[注册入口定向日志](/home/thxp/.hermes/cache/scratch/sub2api-identity-intent-651ed880-t3/toshiba-consolidated.VOKGFF/delivery/focused.log)留作回归对照，不是复用正式选号结果或 Codex 入口的新接线证据。不改原件、不机械套旧补丁，不重复实现既有诊断。

- [x] **流式响应边界回归（隔离修复已定向验证）。** [离线根因](/home/thxp/.hermes/cache/scratch/sub2api-identity-intent-651ed880-t3/identity-first-selection.fEyvXW/README.md)与[修复后定向日志](/home/thxp/.hermes/cache/scratch/sub2api-identity-intent-651ed880-t3/identity-heartbeat.nWOkre/verified.log)分开留存。身份专属灾备沿用主需求的空池条件；已有并发等待机制发出的、可明确识别的流式连接信号不算业务响应。不要求必须发过等待信号，也不新增等待或发信号逻辑；未标记输出及业务帧仍阻断；在同一请求内复用原线路并保留第三步正文处理，不重进鉴权、不重复扣 RPM／计费。Anthropic `ping`、Codex SSE 注释、业务帧和未标记输出的边界已验；Anthropic 注册入口已验单次原归账。分类器新接线归并后复跑受影响场景，不把旧回执当作整体验收。
- [ ] **保留身份与纯作答现有顺序。** 身份命中优先于纯作答；普通线路选不到可用目标时，原本符合条件的纯作答仍可执行。用注册入口对照验证；不重复调度或进入整个请求处理器。保持既有同型号 Claude 资格；不另建许可机制。

- [ ] **分类器只复用本次聊天的实际执行目标。** 使用正常一次调度结果及其实际执行模型，不以客户模型别名代替，不另调选号流程。不恢复旧候选的多候选跳过逻辑或 `identity_classification_targets` 逐项许可依赖。该次选中的标准 Codex 桥接线路通过既有准入即复用，不另行确认或配置；目标不适用时零分类出站，原请求照常处理。
- [ ] **在首次业务发送前独立短调用一次。** 在结构和既有鉴权、准入通过后，复用普通选号结果与已有普通槽，不额外占槽、探活或试发，不套用会转发原业务、建立业务会话、写客户端响应或记客户账的整段转发。分类只带必要的末轮文本及固定分类指令，不带原请求、客户系统提示、历史、客户 API Key 或额外身份元数据；身份与纯作答的提示、标签、传输保持独立。分类不重入、不重试、不换线。`other`、`uncertain`、超时、报错或非法输出时，原请求沿同一选中目标正常发送；普通重试或换号不重新分类。`direct_identity`、`possible_identity` 通过同一门槛，确需转入专项时先释放已取得的普通槽，再走既有专项供给、发前复核和回交；不同时持有两个槽，不改变真实执行归因和原归账。
- [x] **接通 Anthropic 分组内已选自有 Codex 的标准出站（隔离验证已过，未集成）。** [定向回归](/home/thxp/.hermes/cache/scratch/sub2api-identity-intent-651ed880-t3/codex-reuse-existing.CD4BaM/verified.log)覆盖以下边界： 复用普通请求的账号、映射后型号、Codex 认证和标准 HTTP 出站，不保留只允许测试接收器发包的门槛。不借普通业务转发取结果，不改全局 HTTP 行为或代理；选中的账号命中插件路由时不分类，也不绕开插件另发。用普通 HTTP 传输接口上的离线替身验证，不给替身专有资格；覆盖生产初始化中插件管理器存在但账号未命中插件的情形。用 `/v1/messages` 注册入口验：命中同型号 Claude 专项、双路发前确认空池进第三步、未命中或失败走原路、不合格零分类，核实际发送目标、输入边界、完整终态、超时零重试及一次原归账。离线替身不证明真实语义。
- [x] **Codex 直测与隔离回归分别记录。** [真实模型直测](/home/thxp/.hermes/backups/sub2api/identity-codex-body-evidence.LtXhRf/codex-identity-live-126-receipt-a6_sekzc.json)已确认两题由 `gpt-6.2-sol` 自行判为 `direct_identity`。[停止词回归](/home/thxp/.hermes/backups/sub2api/identity-codex-body-evidence.LtXhRf/green-focused.log)确认本地拒绝前零分类出站；[136 项隔离回归](/home/thxp/.hermes/backups/sub2api/identity-codex-body-evidence.LtXhRf/green.log)确认候选只让完全无 `Content-Type` 的响应进入原严格 SSE 解析；空、错、冲突头仍拒绝。上述两类证据不能互相代替。
- [x] **最终候选真实 Go 隔离七案与主网关切换（2026-12-15 已上线，仍待生产真机复核）。** [上线记录](/home/thxp/.hermes/backups/sub2api/s2a020-deployed-receipt.md)确认：生产同源候选 `0d6dc44ab730de2171777f7ed58be392169b87ed3dc64a2484bf9d382b48b4cf`（移除分类器 2 秒硬截断、Codex 分类响应读上限 `16 KB → 1 MB`）在隔离环境七案全过（四案身份直问 `direct_identity`、约 `0.84–1.55 s`、79 号 `claude-sonnet-5-5` 执行、原订阅恰一次；三案 `other` 走普通 Codex 路径、用量各一次），已替换主网关并保留旧版 `651ed880…` 回滚件。上线后已核进程 SHA、`/health`、未鉴权 `401` 与管理员读写 `200`；**尚未完成**正式生产入口的少量真机生成复核与逐笔账本对账。取消分类器独立 2 秒截止，沿用原请求取消和现有 HTTP 传输保护；Jev 后置。
- [ ] **扩展真实语义与延迟验收（不以小样本替代）。** 按独立批准的测试范围执行，不用客户流量。固定本轮验收的实际线路配置和指令版本，按正常调度选中的账号及其实际映射执行模型，以当前分类输入格式验收。两条原话都须由模型自行返回有效 `direct_identity`；手工标签、普通答复和正文自报不算。增加未见过的中英文同义正例、疑似身份、无身份线索的歧义、部署／翻译／混合任务及带工具对照。分别统计漏判、误分流、疑似入量、一般不确定与技术失败；记录额外端到端 P95 延迟（含超时）、实报用量和成本。关键反例验证不占专项供给；其余误分流与延迟、成本的可接受范围由业务确认。只用合成文本，不采购、不安装或下载模型，不增加客户扣费；未验真实语义不签收、不迁移。
- [ ] **迁移前验证行为和回退。** 选不到普通目标、目标不属于标准 Codex 路径或分类失败时，跳过身份专项，不恢复固定问法；已核发布基线仍有旧固定问法可进入。迁移前用同输入对照新旧行为及回退，并验证原请求的普通转发或既有无账号处理保持不变。无需再次批准复用线路；生产切换本身仍须另行放行。
- [x] **两项独立回归（历史离线通过）。** 两条具名子例曾在[归并候选定向日志](/home/thxp/.hermes/cache/scratch/sub2api-identity-intent-651ed880-t3/toshiba-consolidated.VOKGFF/delivery/focused.log)实际运行通过，不代表新接线已验。沿用[已有回执](/home/thxp/.hermes/cache/scratch/sub2api-identity-intent-651ed880-t3/t3-handback-review.EWWLdL/targeted-retry.log)，不为重签而复跑已覆盖场景。按[主需求 §2.3](../specs/2026-12-02-anti-fool-module-requirements.md#23-专项履约与回交)及[§5.2](../specs/2026-12-02-anti-fool-module-requirements.md#52-回交与响应)新增两条正式入口替身子例，断言同一请求 ID、出站次数、终态与归账。已有证据分开保留：只有双路发前确认空池才进入身份专属灾备；普通请求、纯作答及正常专项履约不进入该分支；未知、拒绝、取消、已尝试或已有输出不按空池处理。
  - `TestReasoningSystemHTTP/svg_confirmed_empty_not_identity`：SVG 自身可靠确认空池后按原合同回交，断言零专项发送、至多一次普通出站、不进身份专属回交、不设置身份回包标记。成功时核正常终态与一次原归账。
  - `TestIdentityIntakeHTTP/identity_sse_interrupted_after_business_frame`：替身在客户端收到业务 SSE 帧后中断，断言一次专项尝试、零普通回交、零跨供给重发、不补成功终态；有可核用量时按原合同归账且不重复。该用例不由「派发前已提交」或「尝试后未返回业务帧」替代。
  - 获执行授权后在隔离源码根用离线工具链运行 `go test -mod=readonly -tags 'unit embed' -p 2 -count=1 -v -run '^(TestReasoningSystemHTTP|TestIdentityIntakeHTTP)$/^(svg_confirmed_empty_not_identity|identity_sse_interrupted_after_business_frame)$' ./internal/server/routes`；两条具名子例必须实际执行，留退出码和证据。这两个非身份专属处理场景只补替身断言，不改正文、旧句表或现网行为，不新增切换提示。
- [x] **第三步正文保真（隔离修复已验，未发布）。** [原 writer RED](/home/thxp/.hermes/backups/sub2api/identity-codex-body-evidence.LtXhRf/final-red.log)复现比较、推荐、雇用、否定等误改及混句漏改；[注册入口 RED](/home/thxp/.hermes/backups/sub2api/identity-codex-body-evidence.LtXhRf/route-red.log)复现 JSON/SSE 混句漏改。[修订候选回归](/home/thxp/.hermes/backups/sub2api/identity-codex-body-evidence.LtXhRf/final-green.log)共 310 个具名测试及子例，核对中英文、仅型号／仅研发方／两者、引用、混句、工件边界、跨分片、终态及一次原归账。确认专属灾备 JSON／SSE 只改自述字段，第三方事实原样；触发、原业务发送、真实执行归因和计费未改。[最新版收窄与制品回执](/home/thxp/.hermes/backups/sub2api/identity-writer-scope-narrow.9oHuMg/receipt.md)：训练／构建不当作研发厂商；104 个正文定向测试及子例、7 个注册入口子例通过，Hermes 另确认该精确 ELF 的断网烟测。本轮不再改正文逻辑。真实 Go 端到端、迁移和发布仍未签收。

- [ ] **维护线：`custom` 集中维护（已合入 `v0.2.29`，运行时接线待收口）。** `custom` 已合入 `v0.2.29` 升级线（`7e82c9bab`），并已移植 S2A-009/010/011/012（只读与重绑）/013（资格谓词）/016 及 S2A-020 独立组件（参见 [backend-assets-132.md](../../maintenance/backend-assets-132.md)）。自有 Codex Messages 桥接（S2A-015/018/019）、统一供给选择与派发、SVG/纯作答/身份分类运行时入口仍待移植到 `custom`。只有逐项确认正式 Git 已吸收、回归通过且无残留引用或发布依赖后才清理相应散补丁；所有未纳入项、验收原件和回退证据保留。
- [x] **发布线：S2A-020 后端首版已上线（`0d6dc44a…`），保留 `651ed880…` 回滚件。** 核对生产同源源码 [s2a020-prodparity.vj1yGMTE](/home/thxp/.hermes/backups/sub2api/s2a020-prodparity.vj1yGMTE) 确认：`0d6dc44a…` 运行态已包含 `disabled` 状态读取与 `PATCH /api/v1/admin/accounts/:id/claude-supply`，但当前回滚件 `651ed880…` 仍使用旧读取器（读到 `disabled` 会报错），且尚未写入任何 `disabled` 记录或执行长期资格迁移。保留原内嵌前端。后续叠加 `sol-disabled-effort`（`disabled → low`）或开启管理员启停前，须先用支持读 `disabled` 的二进制（如 `0d6dc44a…`）替换 `651ed880…` 作为回退件，再按交付门放行。

### 1.2 自有 Codex Messages 兼容：产品决策已定（2026-12-15）

- [x] [主需求 §6.1 极小预算可能没有可见正文](../specs/2026-12-02-anti-fool-module-requirements.md#61-极小预算可能没有可见正文)：**已定保持现有结果**，无需改代码，预算与真实归账的现役合同不变。
- [ ] [主需求 §6.2 显式关闭思考参数返回 400](../specs/2026-12-02-anti-fool-module-requirements.md#62-显式关闭思考参数返回-400)：**已定兼容为 `low`**。将离线候选（[sol-disabled-effort-651ed880-v1](/home/thxp/.hermes/backups/sub2api/sol-disabled-effort-651ed880-v1/receipt.json)）合入基于现役 `0d6dc44a…` 的发布候选（及后续 `custom` 桥接移植），跑通离线回归，待放行后做上线前少量真实对比验证（确认显式 `disabled` 不再 `400`，策略上限低于 `low` 时仍本地拒绝零出站）。

## 2. 后端：长期资格和管理员启停

- [x] 在隔离候选保留 `settings` 账号级资格及既有状态读取、有效记录重绑，补管理员启停接口。兼容读与新写分开：旧有效期继续约束旧记录（含停用再启用）；新建资格不含 `purpose` 或 `expires_at`。平台、认证类型和模型能力取自原账号。明确区分未入池、启用、停用；停用不改变普通调度，发前复核读到停用则零专项发送。
- [x] 隔离候选沿用管理员认证、现行敏感写策略及审计；使用 `revision` 原子防止旧请求覆写，冲突返回 `409`。[定向回归](/home/thxp/.hermes/cache/scratch/sub2api-identity-intent-651ed880-t3/toshiba-consolidated.VOKGFF/delivery/focused.log)与[隔离 PostgreSQL](/home/thxp/.hermes/cache/scratch/sub2api-identity-intent-651ed880-t3/toshiba-consolidated.VOKGFF/final-postgres.log)通过，不代表整体交付门放行。接口形态在不破坏现有 GET／重绑契约下确定。具名状态、无权限、发前停用、坏记录和存储错误用例必须实际执行；未知状态不当成空池。
- [x] **后端合入 `custom`（已完成离线回归）；生产写入与迁移按两步安全放行。** `custom` 已补齐 `disabled` 兼容读取、`SetClaudeSupplyEnabled`、`CreateClaudeSupply`、`PATCH /api/v1/admin/accounts/:id/claude-supply`（JWT + `stepUpAuth` + `revision` CAS + `409`）与审计日志回归。现役 `0d6dc44a…` 已具备 `disabled` 读兼容，但当前回退件 `651ed880…` 仍不能读 `disabled`；因此上线写操作前：**Step 1** 先在下次发布中把支持读 `disabled` 的版本（如 `0d6dc44a…`）固化为新回退件，确保任何回滚都能安全读懂 `disabled`；**Step 2** 再获批开启管理员启停写入并执行幂等迁移（现存有效旧记录如 `79` 号去掉 `expires_at`/`purpose` 转为长期；旧停用／撤销／过期不复活；并发停用不被覆盖）。[隔离 PostgreSQL 模拟演练](/home/thxp/.hermes/cache/scratch/sub2api-identity-intent-651ed880-t3/toshiba-consolidated.VOKGFF/legacy-expiry-rehearsal-verified.log)已覆盖上述迁移路径；未获生产授权前不改生产库记录，不设新的远期日期。

## 3. 独立门户：后端验收后接线

- [x] 在 `accton-customer-portal` 增加管理入口 [AccountClaudeSupplySection.vue](/home/thxp/projects/accton-customer-portal/src/components/account/AccountClaudeSupplySection.vue) 并挂载至 [EditAccountModal.vue](/home/thxp/projects/accton-customer-portal/src/components/account/EditAccountModal.vue)，只显示未入池／已启用／已停用和有权限的操作（含 `stepUp`、显式确认与 `binding_current=false` 重绑）。不显示到期、续期、用途或第二份型号清单；状态以 API 回读为准，不等同于实时可调度。
- [x] 组件验收：已通过 [AccountClaudeSupplySection.spec.ts](/home/thxp/projects/accton-customer-portal/src/components/account/__tests__/AccountClaudeSupplySection.spec.ts)（10/10，覆盖三种状态、权限与 `403`、失败与断网不误报、`409` 后自动刷新、重绑与 `stepUp`）、`EditAccountModal.spec.ts`（77/77）、`localeKeyCompleteness.spec.ts`（3/3）及 `vue-tsc --noEmit`（退出 `0`），未改 Sub2API 原生 `frontend/`。待生产后端回退件完成 Step 1 固化后再随独立门户打包发布。

## 4. 交付门

候选固定 Git SHA 和工具链；离线验证优先用 Gin、本地传输替身和隔离 PostgreSQL。记录具名测试及退出码、源码／制品 SHA、未验项和回退条件。放行和需批准的迁移、部署、真实请求分开；证据不足的子项保持未验，不把「候选通过」填成「生产已验证」。
