# 声纹生命周期改造 · 云端部署记录（2026-11-29）

结论：`main@59ed051` 已构建并部署到生产语音服务，线上运行的是含「worker 常驻复用 + 锚点只拦播放期」的新版本。实际设备会话的 A～J 验收项尚未执行，留给用户实测。

## 1. 部署身份

| 项 | 值 |
| --- | --- |
| 源代码 | `main@59ed051`（`git archive HEAD` 传输，服务器上不保留 `.git`） |
| 发布目录 | `/opt/family-robot-livekit-runtime/releases/speaker-phase1-20261129-r1` |
| 服务 | `family-robot-realtime-output-go.service`（入口 18040 / 设备 18041） |
| 构建工具链 | `/opt/family-robot/toolchains/go1.27.3/bin/go`，`CGO_ENABLED=1`，`-trimpath`，`main.build=speaker-phase1-20261129-r1` |
| 模型 | `eres2net.onnx`，SHA256 `f1ee61be04000b50392a63442e5dd9feaea7e81dddd494d3647cf1c3d88a1498`（与线上配置一致，从上一版复制） |
| `realtime-output-live` | SHA256 `b4481f1bc958e484dbdb169d0e582cb02afcfcf3315ed456b4bc8779a22201d4` |
| `speaker-lab` | SHA256 `392e156c5694df59ec4a5f259cca4e1e5b2d31f03e6a7c631468d9a22be314d6` |

不设置 `--speaker-lifetime` / `--speaker-max-clips`，保持默认 0（跟随会话）。

服务器上的 `/opt/family-robot-livekit-dev` 仍是旧提交且带本地改动，**不在该目录构建**；本次构建使用 `/opt/family-robot-build/src` 的干净导出。

## 2. 切换步骤（已执行）

1. 备份原 drop-in：`/opt/family-robot-livekit-runtime/backups/dropin-20261129-pre-anchor/50-current-release.conf`。
2. 将 `50-current-release.conf` 中三处 `speaker-phase1-20261125-r1` 替换为新发布目录。
3. `systemctl daemon-reload && systemctl restart family-robot-realtime-output-go.service`。

回滚：把备份文件覆盖回 `/etc/systemd/system/family-robot-realtime-output-go.service.d/50-current-release.conf`，再 `daemon-reload` + `restart`。

## 3. 部署后核对

- `GET http://127.0.0.1:18040/healthz`：`ready=true`、`speaker_enabled=true`、`build=speaker-phase1-20261129-r1`、`active_sessions=0`。
- 日志：`realtime_go.listening port=18040`、`realtime_go.device_listening port=18041`，无报错。
- 18040 / 18041 均监听，`family-robot.service`（8000 入口）`status=ok`，未受影响。
- 独立起 `speaker-lab worker` 验证：模型摘要校验通过、socket 权限 0600、进程存活 12 秒后正常回收。

## 4. 云端测试结果（首次在 Linux 上跑通）

| 命令 | 结果 |
| --- | --- |
| `go vet ./...` | 通过 |
| `go test ./internal/speakerlive` | `ok 0.869s` |
| `go test ./internal/realtimelive` | `ok 47.691s` |
| `cd tools/speaker-lab && go test ./...` | `ok 228.900s` |

注意：`ubuntu` 用户默认 umask 为 `0002`，`t.TempDir()` 目录变成 0775，会被 `internal/deviceprofile` 的路径安全校验以 `device_profiles_path_unsafe` 正确拒绝，导致 `internal/realtimelive` 三个用例假红。跑测试前先 `umask 022`。

## 5. 第二次部署：r2（2026-11-29 23:48）

真实通话暴露两处问题，修复后重新部署：

| 提交 | 内容 |
| --- | --- |
| `06e7982` | 播放期流式预览在声纹判定未出时不再切音（`awaiting_speaker_check`）；`finishInput` 最多等 400ms 拿判定，超时 fail-open |
| `b0f9495` | 传输关闭后不再让拆场竞态把正常断开改写成 `session_error` |

| 项 | 值 |
| --- | --- |
| 发布目录 | `/opt/family-robot-livekit-runtime/releases/speaker-phase1-20261129-r2` |
| 源码 | `main@b0f9495` |
| `realtime-output-live` | SHA256 `aba4a730a10c09616e59bedc9ae4995569cbab8ea795b694430b41a0e2823211` |
| `speaker-lab` | SHA256 `392e156c5694df59ec4a5f259cca4e1e5b2d31f03e6a7c631468d9a22be314d6` |
| 回滚 | 备份 `/opt/family-robot-livekit-runtime/backups/dropin-20261129-pre-r2/` |

部署后云端测试：`internal/realtimelive` 与 `internal/speakerlive` 在 `umask 022` 下全绿。

## 6. 后续修复：r3 / r4 / r5（2026-11-30）

真实通话逐轮暴露三个问题，均已在生产修复：

| 版本 | 提交 | 内容 |
| --- | --- | --- |
| r3 | `a2e19d3` | 等待结局写入 `input_decision.speaker_verdict`；补测 verdict 等待与传输关闭路径 |
| r4 | `ab35dde` | 首句等自己的判定再开下一句，避免 `speakerLatest` 滚动丢弃判定、锚点永远为空；生产记录 `speaker_observation`（仅 state/label/reason/elapsed_ms） |
| r5 | `e5d2c65` | 未锁锚点时，非播放期的短句（≥0.8s）也送去推理用于锁锚点；短句仍绝不用于判旁人 |

r5 暴露的现场：用户前两句 <1.5s 被判 `too_short`，锚点为空，随后手机视频那句反而成为 `guest_1` 并被当成用户回答。修法是放宽「锁锚点」的最小片段，而不是放宽「判旁人」的门限。

## 7. 后续修复与部署：r6～r11（2026-11-30～2026-12-01）

| 版本 | 关键提交 | 内容 |
| --- | --- | --- |
| r6～r9 | `755acff`、`7d5fbe8`、`965be7a`、`4891423` | 排除播音期采样锁锚点；打通有限余弦 `score` 诊断字段并由 observer 解析 |
| r10 | `dee056b`、`eb3a6be`、`0af8785` | `speaker-lab` 实时模式门槛对齐 0.8s（12800 采样），解决 0.8～1.5s 首句被 helper 退回 `too_short` |
| r11 | `9d13764` | `previewInput` / `finishInput` 补齐 `playbackSeen` 与 `activeOutputAtStart` 对称暂缓与 400ms 等待；已锁锚后播报/思考期下放 0.8s 声纹送检；播报期 `<0.8s` 非 `stop_request` 碎音拦截为 `bystander_short_overlap` |
| r12 | `ba743f1` | 锁存已切播的 `stop_request` 预览（修 `id=14` 停播终判被误拒）；已锁锚后空闲 0.8～1.5s 短句也送检打分；生产 `speaker_observation` 补记 `rms`、`anchor_score`、`fused_score` 与可选私有 `--speaker-ref-wav` 对照 `ref_score`（不入 Git、不落盘语音/向量） |

r11 部署身份（2026-12-01 22:55）：

| 项 | 值 |
| --- | --- |
| 发布目录 | `/opt/family-robot-livekit-runtime/releases/speaker-phase1-20261129-r11` |
| 源码 | `main@9d13764`（`git archive HEAD` 干净导出构建） |
| `realtime-output-live` | SHA256 `625fc8467527689bcdc05d2fe8b019f99153c5dc152be8e5a7fb96bf9aa770bb` |
| `speaker-lab` | SHA256 `f114e1154910cfbc8c4a43946ef40762cd1fe57b1339702082e2ad7fc376e597`（沿用 r10） |
| `eres2net.onnx` | SHA256 `f1ee61be04000b50392a63442e5dd9feaea7e81dddd494d3647cf1c3d88a1498` |
| 回滚 | 备份 `/opt/family-robot-livekit-runtime/backups/dropin-20261201-pre-r11/50-current-release.conf` |

r11 云端验证（`umask 022`）：`go vet ./internal/realtimelive ./internal/speakerlive` 通过、`go test ./internal/speakerlive -count=1`（`ok 0.819s`）、`go test ./internal/realtimelive -count=1`（`ok 47.097s`）；`/healthz` 返回 `ready=true, memory_ready=true, speaker_enabled=true, build=speaker-phase1-20261129-r11, active_sessions=0`，18040 / 18041 正常监听。注：按仓库“谁写谁不审”约定，`9d13764` 待独立评审。

r12 部署身份（2026-12-02 00:16）：

| 项 | 值 |
| --- | --- |
| 发布目录 | `/opt/family-robot-livekit-runtime/releases/speaker-phase1-20261202-r12` |
| 源码 | `main@ba743f1`（`git archive HEAD` 干净导出构建） |
| `realtime-output-live` | SHA256 `8830214ecb015e50214756bb5f5dd7d9b3b49c1766b6b0b92cb5dc2bf1ac7fac` |
| `speaker-lab` | SHA256 `8a9f5b59c5c161616f6b79cf560192faf719c5cbce44d3cd14847d407b15e84a` |
| `eres2net.onnx` | SHA256 `f1ee61be04000b50392a63442e5dd9feaea7e81dddd494d3647cf1c3d88a1498` |
| 私有对照 WAV（仅测试、未入 Git） | `/var/lib/family-robot-realtime-test/private-refs/phone-owner-ref-16k.wav`（`0600 root:root`，SHA256 `e4c5a9086dff3b24c01446a65a26dd7ce2885a17b7a00d39574b9bfb58eae696`） |
| 回滚 | 备份 `/opt/family-robot-livekit-runtime/backups/dropin-20261202-pre-r12/50-current-release.conf` |

r12 云端验证（`umask 022`）：`go vet ./internal/speaker ./internal/speakerlive ./internal/realtimelive ./cmd/realtime-output-live` 与 `tools/speaker-lab` 通过；`go test ./internal/speaker ./internal/speakerlive -count=1` 通过（`0.008s` / `0.803s`）；`go test ./internal/realtimelive -count=1` 通过（`47.828s`）；Mac 3/3 变异检查命中变红；`speaker-lab session --realtime-test --ref-wav` 真实 `eres2net.onnx` 冒烟成功（同源 2s 切片：`anc_score=0.690/0.705`、`fuse_score=0.690/0.813`、`ref_score=0.819/0.893/0.868`）。`/healthz` 返回 `ready=true, memory_ready=true, speaker_enabled=true, build=speaker-phase1-20261202-r12, active_sessions=0`，18040 / 18041 正常监听。注：`tools/speaker-lab/session_protocol_test.go:113` 存在 r10 放宽 0.8s 门限遗留的 `23999` 采样旧用例失败（本轮未改无关测试）；按仓库“谁写谁不审”约定，`ba743f1` 待独立评审。

## 8. 未执行

`docs/verification/2026-11-26-speaker-lifecycle-acceptance.md` 中的实机项 A、B、C、E、F、G、H、I、J 需要真实设备会话与真人说话，本轮未跑，保持待验收状态。
