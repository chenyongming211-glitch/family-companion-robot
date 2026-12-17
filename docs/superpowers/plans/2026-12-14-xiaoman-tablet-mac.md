# 小满华为平板与 Mac 家庭试用版 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal** — 2026 年 12 月 30 日前交付能在指定平板独立使用、在 Mac 复核的连续交流、单题拍照辅导、近期续聊和一次性到点提醒。12 月 31 日仅留应急回归与结项。

**Architecture** — 两端复用云端 Go 实时会话和家庭授权，图片走独立受限请求，分析结果交回同一声音。先把交付风险最高的外放插话、拍清字迹和真实识题做实测。系统和微信使用条件决定平板端唯一实现。

**Tech Stack** — Go 1.25.0 及仓库现有依赖、Linux 云端、原生语音 C 路、Swift Mac 客户端。用户确认华为平板可独立使用微信，本月先验证微信原生小程序。只在实际验证表明不可行时评估独立 App。沿用现有管理端，不开第三条前端线。

## Global Constraints

[开发方案](../specs/2026-12-14-xiaoman-tablet-mac-design.md) · [执行记录](../../verification/2026-12-14-xiaoman-tablet-mac.md) · [单题 R01–R10](../specs/2026-10-25-realtime-homework-collaboration-requirements.md)

- 北京时间执行。每次恢复先看执行记录、最新用户消息、工作区和已推送提交。下列日期是最迟目标，可以提前。遇到单条路径被阻，继续不依赖它的任务。只把改变产品取舍、账户权限、真实设备不可替代的步骤交给用户。
- 只在 main 指定文件提交并由独立人员评审，修复后重审再推。Mac 只做代码、Git 与客户端，使用 Go 时设置 `GOCACHE="${TMPDIR:-/tmp}/gocache-dsh"`。所有服务构建、依赖和运行测试在云端隔离目录，原始录音、照片、令牌、私有配置与构建物不得提交。
- 每项先写失败测试，确认具体原因，再实现。为关键条件在隔离副本反转一次，确认同一个断言会失败；恢复后再跑。时序测试使用可控时钟、通道和同步状态。每批保留云端结果、变异位置、独立评审和剩余风险。只做真实功能，模拟数据仅用于自动测试。
- 首期交付按下方 8 个任务组织。T1–T3 可在无平板时推进，T4 最早启动真机条件核实，T5 后合并语音和图片，T6–T7 可独立开展，T8 贯穿全程。每个具体改动的测试与代码随 Git 提交保存，执行记录是进度依据。

```sh
# 云端独立检出目录内。所有 go test 预期通过，缺依赖与实际失败分别记。
umask 022
export PATH=/opt/family-robot/toolchains/go1.27.3/bin:$PATH
go test -count=1 ./internal/realtimeaudio ./internal/realtimestate ./internal/realtimelive
go test -count=1 ./internal/realtimelive -run 'TestSpeaker(VerdictGateOnFinalTranscript|PendingTurnBlocksBystanderPreviewAndFinal|PreviewStopRequestNotRejectedAtFinal)$'
```

## Task 1 · 12 月 14 日，作业照片的共用输入边界

**文件** 新增 `internal/homework/photo.go`、`internal/homework/photo_test.go`。单图只允许 JPEG 和 PNG，限制为本次试用版工程默认值。照片由用户明确选择后交给这一步，HTTP 请求体另有限制。无网络调用、无文件写入。

- [x] 先测 `TestNormalizePhoto`。生成带注释的 JPEG、透明 PNG、伪装与截断输入、空输入、过大文件及像素超限图。预期合法图完整解码，去除附加元数据，透明区域合成白色；非法入参给固定错误且不带原始内容。
- [x] 云端运行 `go test -count=1 ./internal/homework -run TestNormalizePhoto`，确认失败后实现以下唯一入口。约束输入和输出各不超过 8 MiB，像素不超过 1600 万，单边不超过 8192。先 DecodeConfig 防止超大分配。两端需按相机方向转正后上传，返回标准 JPEG 供后续直接消费。不通过文件名判断类型。
- [x] 再跑 `go test -race -count=1 ./internal/homework && go vet ./internal/homework`。在隔离副本取消像素、体积限制和透明底处理分别验证红灯，恢复后全部通过。提交 `feat: normalize bounded single-question photos`。

```go
func NormalizePhoto(raw []byte) ([]byte, error)
// 核心反例
if b, err := NormalizePhoto([]byte("not an image")); err == nil || len(b) != 0 {
    t.Fatal("invalid input must not produce a usable photo")
}
```

## Task 2 · 12 月 14–16 日，用一张真图走到结构化讲解

**文件** `internal/homework/analysis.go`、`analysis_test.go`、`vision.go`、`vision_test.go`。复用云端现有视觉接口权限，不引入 SDK。只读受保护的服务端设置。测试中使用本地隔离 HTTP 服务模拟接口错误，真实试验用自制、无个人信息的算术纸。

- [x] 测清晰正确、计算错误、条件不足和无作答。要求关键数值和依据非空，信息不足给出具体补拍问题。拒绝空响应、未知判定、无法解析的内容、超长回复、截断、错误状态、重定向和超时；不盲重试。图片字句没有工具执行权。
- [x] 实现 `Analyze(ctx context.Context, photo []byte, question string) (Analysis, error)`，固定可信服务地址，发送转正后的 JPEG 和学习请求，按上下文取消。结果字段覆盖题干、学生作答、判定、依据、提示和澄清问题，禁止向普通日志回显正文、图片、密钥或供应商原始错误。
- [x] `go test -race ./internal/homework -run 'Analysis|Vision'`。反转“资料不全不强判”和“超时不重试”验证失败。云端分别检查识字、作答、对错、解释和调用次数。保存汇总。提交 `feat: analyze a single question with guarded vision results`。

```text
24 支铅笔平均分给 4 组，写 24 ÷ 4 = 6   → 正确，不能捏造错误
同一题写 24 × 4 = 96                   → 运算选择错误，第一句引导理解总数
遮住组数                               → 指出缺少组数，请求补拍
```

## Task 3 · 12 月 15–18 日，同题追问和重连

**文件** `internal/homework/task.go`、`store.go` 及对应 `_test.go`。参照 `internal/recordstore/store.go` 的提交回执和私有目录规则，照片单独保存，不塞进 1 MiB 文字快照。

- [x] 先测两个用户同题号、连续补拍、修改答案、重复请求、取消后迟到、断线恢复和删除。用可控分析器封住旧请求，先放行新结果再放旧结果，断言当前版本和结果认领次数。
- [x] 存储层依据调用方传入的 `Scope` 隔离任务，记录题目、当前版本、请求唯一标识、分析状态、追问及传入的播放状态。写入成功再确认受理。新题或改题使旧版本失效。重启中的未决调用按未知处理，不自动补交。限制私有路径，提供 7 天过期回收和按归属清除接口。会话鉴权、定时清理、撤权联动和实际播报由 T4、T5 接入并验证。
- [x] `go test -race -count=1 ./internal/homework`。去掉版本比较、取消检查、归属验证各应变红。提交 `feat: persist and revise scoped homework tasks`。

```text
A/题1/v1 请求甲 → A/题1/v2 请求乙 → 乙完成 → 甲迟到
当前 = v2，只有乙能认领一次，B 的归属不能读取 A 的任务，重启后不重复发放分析资格
```

## Task 4 · 12 月 14–19 日，验证并接通唯一平板端

**文件** `internal/management/server.go`、`internal/management/tablet.go`、`internal/realtimelive/server.go`、`tablet_wire.go` 及对应测试。小程序路径用 `web/miniprogram/src/pages/study/`、`src/app.json`、`tests/study.test.ts`；若微信不适用，按实机系统确定独立工程，记录路径和签名方式后只开发该端。

- [x] 14 日，确认孩子能独立使用微信。提供[平板自检入口和检查步骤](../../verification/2026-12-14-xiaoman-tablet-check.md)，先用本机前台提示音与麦克风分帧验证收放音可用性，由用户判断实际音量与清晰度。自检不上传声音与题图，不自动判定人声识别或降回声效果。
- [x] 14 日，修复首次打开提示家庭登录已过期的问题。在微信开发者工具核对未登录时进入自检并返回。
- [ ] 平板现场检查暂缓，待用户表示方便后再核对系统版本、扫码权限、麦克风、外放与相机返回。先推进 T5 的云端和 Mac 部分，不以现场检查为开工条件。
- [x] 15–17 日计划项已于 14 日在隔离环境完成。家庭授权、撤销和短期一次性票据。管理侧结合 `internal/management/config.go`、`onboarding_store.go` 的配置事务，新增平板身份，使用独立终端号。验证无管理权限、未绑定、错家庭、旧绑定、票据过期、重放、撤销、重新绑定和管理退出。拒绝借用硬件类型和长期管理登录。
- [x] 16–19 日计划项的代码与云端验证于 14 日完成，实机待验。接入现有 `internal/realtimelive/wire.go`、`session.go`、`internal/realtimestate/state.go` 与 `cmd/realtime-output-live/main.go`。验证只处理通过鉴权的平板流量，原 Mac 回环保留。核对 16 kHz 上行、24 kHz 下行、分包顺序、播放回调、主动停止和连接断开。音频进度不可靠时明确标记未知。隐藏、退出、拒绝授权时释放资源。
- [x] 17 日完成[平台风险复核](../../verification/2026-12-14-xiaoman-tablet-mac.md)。继续使用小程序，现场录放和拍摄能力待验。
- [ ] 先在 Mac 验证，平板恢复实测后再按同一脚本验证前台连续录放、本人插问、旁音、相机或文件选择返回和重连。完成日期以两端的实际测量为准。对外开放仅核实必需的 HTTPS 和 WSS 路径及微信后台配置，不直接开放内部接口。
- [x] 云端已分包验证，管理端用 race 测试二进制保留私有套接字权限检查，语音端跑全包 race。对应 `go test -race ./internal/management ./internal/realtimelive -run 'Tablet|Ticket|Ownership|Origin'`，仅选择微信时在云端 `cd web/miniprogram && npm ci --ignore-scripts && npm test && npm run typecheck && npm run build`。用过期票据和旧回调做变异复测。分别提交授权、语音、小程序和复审修复，见[执行记录](../../verification/2026-12-14-xiaoman-tablet-mac.md)。

## Task 5 · 12 月 18–23 日，两端完成拍题、讲解与再检查

**文件** `internal/realtimelive/homework.go`、`session.go`、`internal/realtimestate/identity.go` 及测试，`tools/realtime-output-live/{LiveClient.swift,main.swift}`，T4 所选平板入口。配置关闭或没有授权时维持当前能力说明。

- [x] T5a 在云端开放受限的单题接口，默认关闭。仅限已授权且有有效会话的原生 Mac，校验任务、请求和版本。云端边界样本单张解码进程峰值约 191 MiB。读取大请求体前先验权，只允许一张图进入解码。已测无图、过大、重复、并发、取消、换题、断网、回收、写入失败和迟到上传。
- [x] T5b Mac 客户端完成选图、预览、确认、改后再查、换题、取消检查、清除与重连查询。Swift 请求与 Go 接口在云端隔离测试通过。见[操作说明](../../../tools/realtime-output-live/README.md)。
- [x] T5c 首步让语音模型依据当前授权和面板实际查询状态介绍选图入口。非目标端、没有面板的旧客户端和失效会话保持原有能力说明。
- [x] T5 平板本机拍题预览。后置相机单张 JPEG 按方向标记转正，支持重拍、取消和离页清理。已在云端用合成图核对八种方向。暂未实现透视或文字倾斜校正，微信真机表现待验。
- [x] T5 作业提交前可直接重拍。保留换题或改后复核的选择及原题版本，重新连接后核对版本，点检查才上传。云端小程序测试已通过，平板实测仍暂缓。
- [x] T5 平板「改后再拍」在同一次连接内遇到口述更新时核对原图和版本，验证后保留新草稿，再次确认才提交。上传发生版本冲突只查进度，模拟回调通过，真机待验。
- [x] T5 首次照片判题与口述复核共用对照校验。缺失、重复和矛盾的判定不交付。模拟回包已通过，新照片提示待真实模型复验。
- [x] 平板单题授权与确认提交、任务状态、停止和再查。平板 C 路共用追问、原题重算和口述改答。云端隔离联调见[执行记录](../../verification/2026-12-14-xiaoman-tablet-mac.md)，默认关闭，未发布。现场同题实测遵循 T4 暂缓安排。
- [x] T5 Mac 讲解时保留本次提交的原图预览。口述改答、补充条件和重算按同题同图核对，清除、换图或断线后不复用旧预览。Swift 状态判断与 Go 接口已在云端联调，原生界面待验。
- [x] T5 两端同图连续口述改答与追问的云端回归通过。小程序同版本缺图清理与双端取消后照片标记核对已补齐。语音识别、模型判题和现场听感仍待单独核实。
- [x] T5 作业语音区分平板拍照和 Mac 选图。区分取消与换题、分析失败与结果未知。失败或结果未知时，两端查询进度、解释和复述不重判，明确要求用原图重查会发起下一版。已核对模型输入与接口，真实识别和播报待验。
- [x] T5 [单题判题复核](../../verification/2026-12-17-xiaoman-grading-check.md)已覆盖三组算式的正答、遮挡、错答、口述改对、再改错和沿用最后答案重算。云端离线检查通过，真实模型、手写和拍摄模糊仍待验。
- [x] T5 Mac 重选文件失败后不再允许提交旧草稿。取消系统选择器保留旧草稿。云端 Swift 状态检查和模拟回调已通过。
- [x] T5 Mac 改后草稿逐版核对题目和原图。云端已验证同图口述改答、重算、同题换图及上传冲突后的重新查询。不同原图的旧草稿不能覆盖新图。
- [x] T5 云端和两端开发版按选图或拍照时的取消状态核对提交。取消已生效、通知尚未收到时的旧草稿也会被拒绝。取消后可重新选图或拍照，发布需配套更新。
- [x] T5 追问、取消、口述改答或重判时发现题目过期或原图丢失，通知两端撤下旧讲解并刷新。云端模拟验证通过，现场待验。
- [x] T5 首次讲解和追问在发送第一段音频前核对原图。云端模拟了原图丢失、过期和检查过程中孩子开口，双端实测待验。
- [x] T5 小程序只在当前照片预览加载成功、原题核对通过后显示检查按钮。未加载时拦截提交，重拍后重新等待。云端模拟回调通过，微信真机显示待验。
- [ ] Mac 实测原生选择器、重选后取消与打开失败、方向与预览、文字显示、退出和重新进入。
- [x] T5c 首次讲解。限定发起检查的原生 Mac 与 C 路语音。确认结果已保存、当前版本仍有效、会话仍有权限且上一轮已让出播放，才给一次简短提示。首次语音只接收判定和提示或补拍问题。用合成题图、真实模型和测试端验证，播放回执模拟与实际听感分开记录。
- [x] T5c 同题追问第一步。Mac C 路按开口时的题目、权限和播放证据，由模型区分普通插问、复述、解释、查询进度、补充条件或重算、只停讲解、取消或换题。已接入同题讲解、普通聊天隔离和口头取消后的面板同步。断线重连不主动重读或重新判题。见[执行记录](../../verification/2026-12-14-xiaoman-tablet-mac.md)。
- [x] T5c 口头补充与再次分析。已授权的 Mac C 路按当前题图和最新明确作答或补充条件重判，普通追问沿用现有结果，材料不足时要求补充。面板区分照片和口述来源。云端已测版本、授权、去重、迟到、取消、失败和重连，使用合成题图和语音核对真实模型的数字与讲解。
- [x] 云端构建、六个 Go 包的竞态检查、跨语言接口、Swift 自动检查和 Mac 三种客户端的构建验签通过。
- [ ] 对照真实原题和最终听到的数值。缺图、模糊、正确、错误、改后、等待插话、取消、重连各一轮，两端分记。Mac 窗口和收音待验，平板实测暂缓。

## Task 6 · 12 月 19–25 日，自然交流、记忆和陪伴回归

**文件** `internal/realtimelive/{session_input.go,speaker_observation.go,memory_selection.go}` 及测试，`tools/speaker-lab/session_protocol_test.go`，两端交互状态。只对能复现的问题修改实现。

- [x] 修正已记录的实时短音频边界旧用例，验证 0.8 秒上下两个样本。运行 `(cd tools/speaker-lab && go test -count=1 ./...)`，缺真实模型的项目单列。不得靠放宽产品门限通过。
- [x] T6 云端清除与迟到选择。验证握手中清除、清除失败、旧清除晚到和中断不会把已失效的候选交给模型。核对清除后不再宣称已保存。验证双端服务端会话中插问前后的提示和跨会话保存内容。详见[执行记录](../../verification/2026-12-14-xiaoman-tablet-mac.md)。
- [ ] 复核本人、旁人、电视声、回声、重说、长回复、撤销、记忆清除与迟到选择。检查未播内容、私人作业和旧故事不污染普通新问答。保留工作中的音乐、时钟、表情和控制路径，未支持的端不显示虚假开关。
- [ ] `go test -race -count=1 ./internal/realtimelive ./internal/speakerlive ./internal/realtimestate`。至少三组“故事 → 插问 → 继续”，其中一组带背景声；分别记录原话被误切、本人未成功打断、内容未交付和话尾到可闻首音。提交具体现象及证据。

## Task 7 · 12 月 21–26 日，兑现一次性提醒

**文件** `internal/reminder/{store.go,scheduler.go}`、`internal/realtimelive/reminder.go`、`cmd/realtime-output-live/main.go`、对应测试与两个客户端。复用既有进程和回执，不另建服务。

- [x] 用可控时钟测试“北京时间今晚七点”缺对象、时间不明、取消、重启、重复触发、终端离线、投递超时、到点正在讲话。覆盖无人发起聊天仍然触发。本项使用结构化参数，语音理解和真人播报另验。
- [x] 云端独立计时与持久化、两端前台领取、撤权、取消和分阶段回执接口。默认关闭，云端隔离联调见[执行记录](../../verification/2026-12-14-xiaoman-tablet-mac.md)。
- [x] 服务端接入语音提醒的模型分类、本人本机核对、播放后口头确认、查询和取消。双端合成协议验证通过，能力仅在客户端明确协商后启用。
- [x] Mac 已接入前台独立领取、系统中文语音、播放与确认回执以及手动补听。云端通过 Swift 与 Go 回环联调，播放回调为模拟。AppKit 构建和真实播报待验，见[操作说明](../../../tools/realtime-output-live/README.md)。
- [x] 小程序学习页前台领取、合成、播报、本人确认及错过后补听。云端隔离验证使用模拟供应商和播放回调，尚未部署，真机与正式模型待验。见[执行记录](../../verification/2026-12-14-xiaoman-tablet-mac.md)。
- [x] 两端按会话协商语音创建、查询和取消。验证本机读取、前台、播放能力和服务端确认，并区分 Mac 窗口与平板学习页的播报条件。服务端与客户端使用隔离测试，真实语音、部署和现场验收另记。
- [x] 语音提议、拒绝、确认、查询、取消、通话结束后独立投递及错过补听的隔离回归，覆盖原账本重开和改答交替。使用模拟转写、前台和音频回调，见[回归与现场验收步骤](../../verification/2026-12-16-xiaoman-reminder-check.md)。
- [ ] 用真实模型和客户端验证下列行为。模型提取意图和时间，服务核对对象、时区、未来时刻、授权与重复请求。保存后才能确认。查询与取消按归属执行。后台只将有效任务交给指定终端。结束语音但仍在前台时，独立鉴权查询到期事项并按投递 ID 去重，确认麦克风已关闭且到点只播一次。退出后不伪报已送达。已触发、已收到、已播放和本人确认分开。
- [ ] `go test -race -count=1 ./internal/reminder ./internal/realtimelive -run 'Reminder|Scheduler'`。反转去重、取消和错误回执条件并复测。两端验证在线、退后台、退出、重连及错过提醒的提示。提交 `feat: deliver one-time reminders with verifiable receipts`。

## Task 8 · 12 月 26–30 日，家庭验收与发布

**文件** 更新执行记录、`README.md`、`docs/DEVELOPMENT_HANDOFF.md` 和所选客户端说明。按下表逐项登记版本、场景、成功数/尝试数、复现条件、责任端及结论。

- [ ] 26–27 日，云端 `go test -count=1 ./... && go vet ./... && go build ./...`，另跑独立声纹模块、受影响包 race 和选定客户端构建。已知基线失败与新增失败分列。独立评审，修正后重跑。
- [ ] 27–28 日，小范围试用。用同一组非敏感题图两端比较，另取获准真题检验孩子独立使用，记下家长介入次数。核对撤权、删除、重连和外部错误。错误归属、虚假成功、取消后播旧答案、重复调用、未授权访问均阻断交付。
- [ ] 29 日，锁定候选，演练回退，确认无活跃家庭会话再按方案发布。30 日复核真实入口、会话、权限、版本、回执，提交安装方式、使用说明、问题清单。31 日应急和交付核对；现场不足按实标记未验，不能宣布通过。

| 验收组 | 试用版建议通过条件 |
| --- | --- |
| 家庭使用 | 平板可独立进入和结束；同一轮提问可插话再续讲，Mac 可独立复核，另一端不串音 |
| 语音 | 每端 3 组完整故事与插问、至少 10 次本人插话和 10 次背景声对照。本人至少 9 次生效，背景声不得切断原答。记录首音中位数和慢样本，区分日志与人耳 |
| 作业 | 清楚、错误、模糊、改后各 3 个样本，关键数值、对错和解释逐项核实。信息不足不得强判。至少一轮由孩子独立拍题、追问、修改、复核 |
| 记忆与隐私 | 清除后新会话不能恢复已清资料，跨家庭与旧绑定访问均拒绝。普通聊天仍可用 |
| 提醒 | 在线准时触发一次，取消后零触发，重启不重复，离线显示未送达，单独说明锁屏和退出可用范围 |

以上数量是本轮建议的验收样本，不能据此推断所有家庭中的可靠率。
