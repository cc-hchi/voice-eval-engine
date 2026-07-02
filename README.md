# Voice Eval Engine 后端查验说明

这是一套本地运行的 Go 后端服务，用来对比实时语音转文字服务在不同模型和参数下的表现。当前交付重点是后端能力：任务提交、任务编排、音频标准化、Provider WebSocket 调用、结果入库、指标计算和报告聚合。前端目录仍处于原型阶段，不作为本次主要查验内容。

## 项目目标

Voice Eval Engine 面向类似 Typeless、Wispr 这类语音输入产品的 STT 选型问题。一次评测不是简单比较 provider，而是比较「provider + model + params」组成的 target，例如：

- OpenAI Realtime transcription，`commit_interval_ms=500`
- OpenAI Realtime transcription，`commit_interval_ms=1000`
- Deepgram Nova-3，`endpointing_ms=300`

后端会把一组音频样本按 target、sample、repetition 展开成任务，异步执行，并输出错误率、首字延迟和估算成本等聚合结果。

## 后端能力清单

- HTTP API：提交评测 run、查询 run 状态、任务列表、转写事件、聚合报告和取消 run。
- SQLite 状态存储：保存 run、target、sample、audio asset、task、attempt、transcript event、result、metric。
- Reconciler：把已提交的 run 展开为可执行任务。
- Worker：基于 DB lease 抢占任务、续租、重试，并按 provider 维度限流。
- 音频处理：用 `ffmpeg` / `ffprobe` 转为 24kHz mono `s16le` PCM，并复用本地 cache。
- Provider adapter：已实现 OpenAI Realtime transcription 和 Deepgram live streaming 两个 WebSocket adapter。
- 结果计算：保存 partial/final transcript event，计算 MER/WER/CER、TTFT、成本，并生成 leaderboard。
- 崩溃恢复：通过 task/audio lease 和 sweeper 释放 stale running 状态。

## 快速运行

依赖：

- Go 1.25 或兼容版本
- `ffmpeg` 和 `ffprobe`
- OpenAI / Deepgram API key，用于真实 provider 端到端评测

启动后端：

```bash
cp config.example.yaml config.yaml
go run ./cmd/server --config config.yaml
```

默认监听地址：

```text
127.0.0.1:8765
```

本地运行状态会写入 `.voice-eval/`，该目录不会提交到 Git。

## 提交评测任务

最小请求模板在 `examples/submit-demo.json`。需要把里面的内容替换为：

- 本机绝对路径 `audio_path`
- 样本 ground truth
- OpenAI / Deepgram API key
- 想比较的 model 和 params

提交：

```bash
curl -sS -X POST http://127.0.0.1:8765/api/v1/runs \
  -H 'Content-Type: application/json' \
  -d @examples/submit-demo.json
```

查询：

```bash
curl -sS http://127.0.0.1:8765/api/v1/runs
curl -sS http://127.0.0.1:8765/api/v1/runs/1
curl -sS http://127.0.0.1:8765/api/v1/runs/1/tasks
curl -sS http://127.0.0.1:8765/api/v1/runs/1/events
curl -sS http://127.0.0.1:8765/api/v1/runs/1/report
```

取消：

```bash
curl -sS -X POST http://127.0.0.1:8765/api/v1/runs/1/cancel
```

## Demo 数据集

仓库里保留了小型 demo 音频数据，便于快速验证流程。生成本机可用的 submit JSON：

```bash
python3 -m pip install -r scripts/requirements-datasets.txt
python3 scripts/prepare_demo_datasets.py
```

脚本会生成带本机绝对路径的：

- `examples/submit-fleurs-demo.json`：中英文 FLEURS demo 样本
- `examples/submit-fsdd-smoke.json`：更小的 FSDD smoke 样本

这两个文件包含本机路径，因此被 `.gitignore` 排除。重新生成后替换 API key 即可提交。

## API 概览

所有接口统一使用 `/api/v1` 前缀，响应格式为：

```json
{
  "data": {},
  "error": null
}
```

核心接口：

- `POST /api/v1/runs`：提交评测请求，只做轻量校验并写入 `eval_runs`。
- `GET /api/v1/runs`：列出最近 run 和聚合状态。
- `GET /api/v1/runs/{id}`：查询单个 run 的状态、任务计数和统计信息。
- `GET /api/v1/runs/{id}/tasks`：查看展开后的 task。
- `GET /api/v1/runs/{id}/events`：查看 provider 原始/标准化 transcript event。
- `GET /api/v1/runs/{id}/report`：查看 leaderboard 和逐任务结果。
- `POST /api/v1/runs/{id}/cancel`：取消尚未完成的 run/task。

## 状态流转

Run：

```text
submitted -> preparing -> queued -> running -> completed
                                      -> completed_with_failures
                                      -> failed
                                      -> canceled
```

Task：

```text
pending -> running -> succeeded
                   -> failed
                   -> canceled
```

Worker 每次 claim task 时创建 attempt。可重试失败会根据 attempt count 设置 backoff；不可重试失败会直接进入 terminal 状态。Sweeper 会回收 lease 过期的 running task，避免进程异常退出后任务永久卡住。

## 指标说明

- `MER`：Mixed Error Rate，中英文混合 token。中文按汉字切分，英文和数字按连续 token 切分。
- `WER`：Word Error Rate，主要用于英文样本。
- `CER`：Character Error Rate，主要用于中文样本。
- `ttft_ms`：从首次发送音频到首次 partial/final transcript 的延迟。
- `cost.usd`：按提交 target 的 `pricing.unit=audio_minute` 和音频时长估算。
- `overall_score`：当前 MVP 的排序分数，主要基于 MER，并扣除一部分延迟惩罚。

## 代码结构

```text
cmd/server              后端启动入口
internal/api            HTTP 路由、请求校验、响应封装
internal/config         YAML 配置和默认值
internal/db             SQLite schema、迁移、状态机和查询
internal/reconciler     run -> target/sample/task 展开
internal/worker         task claim、lease、重试、provider 限流
internal/audio          ffmpeg 标准化和音频 cache
internal/provider       provider adapter 接口
internal/provider/openai
internal/provider/deepgram
internal/scoring        MER/WER/CER tokenizer 和编辑距离
internal/report         leaderboard 和逐任务报告聚合
scripts                 demo 数据准备脚本
data                    小型 demo 音频样本
web                     前端原型，非本次交付重点
```

## 本地验证

单元测试不会调用真实 provider：

```bash
go test ./...
```

当前测试覆盖：

- submit 请求校验
- run 列表 API
- run prepare / task claim / failure 状态更新
- scoring tokenizer 和 WER 计算

真实端到端验证需要 provider API key，并依赖本机网络、`ffmpeg` 和 `ffprobe`。

## MVP 边界

- 当前服务定位为本地评测工具，没有生产鉴权。
- API key 会随提交请求写入本地 SQLite，适合本地查验，不适合直接部署到公网。
- Provider 参数只做白名单校验，不做完整 provider schema 校验。
- 前端还在原型阶段，本次主要查验后端 API 和任务执行链路。
- `DESIGN.md` 中保留了更完整的设计文档和后续扩展方向。

