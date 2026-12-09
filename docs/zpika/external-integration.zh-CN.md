# 外部程序接入逐账号糖果检测

当前实现是「Sub2API 固定账号请求接口 + 外部检测程序」。Sub2API 不提供本轮检测的配置页面、定时任务、判题历史或自动移组功能。外部程序负责来源分组、模型、题目、计划、批次并发、判题、复测及私有证据存储；无需连接 Manxue 或外部判题站点。

## 1. 接口与认证

```http
POST /api/v1/admin/accounts/{account_id}/quality-probe
Content-Type: application/json
Accept: text/event-stream
x-api-key: <管理员密钥>
```

也支持管理员登录 JWT：`Authorization: Bearer <管理员JWT>`。普通客户 API Key 不支持此接口。Scoped 管理密钥需要 `accounts.quality-probe` 权限及对应账号的范围授权；账号/分组发现还需要相应读取权限。凭据只保存在外部程序的秘密配置中，不写入报告或日志。

请求固定使用路径中的账号，不经分组随机选取，不失败换号。首版仅支持普通 OpenAI OAuth 账号，沿用其模型映射、身份和代理。

## 2. 完整请求内容

以下三个字段均必填，不接受其他字段。可直接使用同目录的 [candy-request.json](candy-request.json)：

```json
{
  "model_id": "gpt-6.1-sol",
  "prompt": "在一个黑色的袋子里放有三种口味的糖果，每种糖果有两种不同的形状（圆形和五角星形，不同的形状靠手感可以分辨）。现已知不同口味的糖和不同形状的数量统计如下表。参赛者需要在活动前决定摸出的糖果数目，那么，最少取出多少个糖果才能保证手中同时拥有不同形状的苹果味和桃子味的糖？（同时手中有圆形苹果味匹配五角星桃子味糖果，或者有圆形桃子味匹配五角星苹果味糖果都满足要求）\n苹果味 桃子味 西瓜味\n圆形 7 9 8\n五角星形 7 6 4\n\n只输出最终整数，不要解释。",
  "reasoning_effort": "high"
}
```

`reasoning_effort` 支持 `low`、`medium`、`high`、`xhigh`。请求体上限 24 KiB，题目上限 16 KiB UTF-8。模型名必须有效且被所选账号支持；目前不接受 `max_tokens` 等输出预算参数。

从仓库根目录执行，环境变量由调用方预先设置：

```bash
curl --no-buffer --fail-with-body --max-time 150 \
  "$SUB2API_BASE_URL/api/v1/admin/accounts/$SUB2API_ACCOUNT_ID/quality-probe" \
  -H "x-api-key: $SUB2API_ADMIN_KEY" \
  -H 'Content-Type: application/json' \
  -H 'Accept: text/event-stream' \
  --data-binary @docs/zpika/candy-request.json
```

只调用新接口。原有 `/test` 是连通性测试，不能替代该质量接口。

## 3. SSE 返回与完整性判定

响应为 `text/event-stream`，每个事件是 `data: <JSON>`，空行结束。JSON 内的 `type` 标识事件类型，没有必须配套的 SSE `event:` 行。以下为格式示例，数值不代表真实检测结果：

```text
data: {"type":"probe_start","account_id":123,"requested_model":"gpt-6.1-sol","mapped_model":"gpt-6.1-sol","status":"running","complete":false,"elapsed_ms":0,"usage":null}

data: {"type":"content","account_id":123,"requested_model":"gpt-6.1-sol","mapped_model":"gpt-6.1-sol","text":"21","complete":false,"elapsed_ms":12000,"usage":null}

data: {"type":"probe_complete","account_id":123,"requested_model":"gpt-6.1-sol","mapped_model":"gpt-6.1-sol","status":"completed","upstream_status":200,"complete":true,"elapsed_ms":12050,"usage":{"input_tokens":1600,"output_tokens":300,"total_tokens":1900}}

```

按顺序拼接所有 `content.text`，核对每个事件的账号和请求模型。只在收到 `probe_complete` 且 `complete == true`、`status == "completed"`、正文非空时判题。`mapped_model` 是账号映射后的请求模型，不是对提供方内部实际模型的独立证明。

仅 HTTP 200、看见正文 `21`、连接结束或 `[DONE]` 都不足以确认通过。缺少最终事件、断流、超时、incomplete、取消或失败一律为未知。`usage: null` 或其中某个计数为 null 代表未知，不能记成零消耗。

失败示例：

```text
data: {"type":"probe_complete","account_id":123,"requested_model":"gpt-6.1-sol","mapped_model":"gpt-6.1-sol","status":"failed","category":"upstream_rate_limit","upstream_status":429,"complete":false,"elapsed_ms":1000,"usage":null}

```

HTTP 层与流内失败需要分别处理：

| 返回 | 调用方处理 |
| --- | --- |
| HTTP 400 | 输入无效、账号类型或模型不支持；修正配置 |
| HTTP 401/403 | 管理认证/范围权限失败，不是被测账号降智 |
| HTTP 404 | 账号或接口不可用，检查地址/版本/账号 |
| HTTP 409，`code: busy` | 账号不可调度、额度占用或已有检测；跳过/稍后再排 |
| HTTP 503，`code: concurrency_unavailable` | 并发服务不可用，暂停调度检查 |
| 流内 `upstream_auth`、`upstream_status: 401` | 上游认证失效，不判降智；该实例账号会记录脱敏认证错误 |
| 流内 `upstream_rate_limit`、`upstream_status: 429` | 上游限流，不判降智 |
| 流内 `error`、`failed`、`incomplete`、`cancelled`、`timeout` 等 | 未知；保留类别、状态及已有正文 |
| `credential_expired` / `credential_unavailable` | 现有凭据不可用，不能当作错答 |

最大请求时长通常为 120 秒；配置较短共享 slot TTL 时会进一步缩短。建议客户端总超时 150 秒。正文上限 256 KiB，总流读取上限 2 MiB。

## 4. 本地判题和复测

固定题来自 ranxi2001/sub2api production `06958da715c205487703037cc40f4209892236b4`，标准答案为 `21`。使用其内置本地匹配器，不调用其可选 LLM/Jev 判题器，也不使用票据形态判定质量。

直接复用 [tools/candy_probe.py](../../tools/candy_probe.py) 的 `candy_answer_correct()` 和 `grade()`。匹配器支持 `21`、`答案是21个糖果。`、`二十一颗糖果`、全角数字、有限格式标记等；拒绝 `121`、`21或22`、`不是21`、`21.5`、`2 1`。不要改为简单的 `"21" in answer`。

本地一次调用示例（仓库根目录）：

```bash
PYTHONPATH=tools python3 - <<'PY'
import json, os
from candy_probe import probe_account
result = probe_account(
    os.environ["SUB2API_BASE_URL"],
    os.environ["SUB2API_ADMIN_KEY"],
    int(os.environ["SUB2API_ACCOUNT_ID"]),
    model="gpt-6.1-sol", effort="high",
)
print(json.dumps(result, ensure_ascii=False))
PY
```

该函数只发一次请求并返回 `answer`、`grade`（`pass` / `incorrect` / `unknown`）及 `completion`。它没有 cron、批处理、自动重试或自动移组；以上示例输出应进入私有存储。

外部调度规则：

1. 每轮快照账号 ID、来源组、模型、题目版本及时间，去重并持久化进度。
2. 每批最多 10 个不同账号并发；一个账号同时最多一个检测。整批完成后间隔 5 秒再发下一批，复测占用同一个工作位，不额外扩大并发。
3. 首次明确错答，等待 5 秒后追加两次独立复测。三次全部完整且明确错答才标记 `confirmed_incorrect`；任何通过或未知都记为 `mixed`，不确认降智。
4. 首次请求若返回明确上游 HTTP 429/500/502/503/504 且没有正文，可最多请求 3 次（间隔 1、2 秒）。不得自动重放已有正文或中断的流；两次判题复测不再套用这层重试，避免倍增。
5. 忙碌/跳过不算失败。连续传输失败应暂停后续批次，等待当前批次释放占用，再检查配置。
6. 保存每次原始正文、完成状态、HTTP 状态、类别、实际用量与时间。当前模式只记录，不移组、不恢复；通过仅证明本题本次通过。

## 5. 发现分组和账号

```http
GET /api/v1/admin/groups?page=1&page_size=100
GET /api/v1/admin/accounts?group=<group_id>&platform=openai&type=oauth&lite=true&page=1&page_size=100
x-api-key: <管理员密钥>
```

从 `data.items` 读取条目，按 `data.pages` 或 `data.total` 完成分页；按名称匹配所需分组后使用其 ID。账号列表筛选参数为 **`group`**，不是 `group_id`。读取权限和检测权限均需覆盖目标范围。只提取所需字段，不保存整份管理员账号对象。

## 6. 实例隔离与升级

接口会在当前实例 Redis 中占用业务共享并发槽及独占检测锁，完成/失败/取消后释放；不同实例使用独立 Redis 时不会自动协调同一个上游账号。若测试副本和原版共享同一批上游凭据，外部运行器还必须协调原版账号容量、凭据变化和恢复状态；上面的单次客户端没有代替这一部署层协调。

测试副本关闭 `TOKEN_REFRESH_ENABLED` 后，此接口只用存量 access token，临近过期时拒绝，不触发 refresh token 轮换。账号仍须有可用出站路径；隔离副本的临时出口停止后不能仅靠调用 API 获得上游回答。不要为接入程序直接开放副本所有自动任务或普通客户模型入口。

本补丁没有新增数据库表或迁移。但以 v0.2.28 为基线，原 0.2.25 升级时会自动执行上游 `243_ollama_cloud_channel_monitor_provider.sql`，扩展两张渠道监控表的 provider CHECK 约束。可保留现有 PostgreSQL/Redis/数据卷，不需要人工重建或导入数据库；这不等于数据库零变化，也不能把“只拉取镜像”当作完成切换。实际升级须重建目标应用容器，保留原环境/密钥并做好备份。迁移及旧版本回退已在隔离副本验证，原版没有因此升级。
