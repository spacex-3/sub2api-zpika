# Administrator account quality probes

Version `0.2.30-zpika.1` is based on upstream v0.2.30 (`bbdd6de93`) with
fixes for concurrent account cache access (#9553), sticky session rollback
(#9537) and revoked OAuth credentials on quota refresh (#9557).

For complete Chinese request examples, SSE parsing, batch scheduling and upgrade
notes, see [外部程序接入指南](external-integration.zh-CN.md) and the ready-to-send
[candy request JSON](candy-request.json).

`POST /api/v1/admin/accounts/:id/quality-probe` accepts administrator JWTs,
admin keys, or scoped admin keys with the new `accounts.quality-probe`
permission covering the selected account. Normal API keys cannot use it.

```json
{"model_id":"gpt-6.1-sol","prompt":"Your question","reasoning_effort":"high"}
```

All three fields are required. Reasoning accepts `low`, `medium`, `high`,
`xhigh`. Unknown fields, empty questions, bodies over 24 KiB and questions over
16 KiB are rejected. Only ordinary OpenAI OAuth accounts are supported;
credential shadows, Agent Identity, personal tokens, plugins, synthetic
accounts and other providers are rejected. Account mapping and identity,
proxy, OAuth token provider and existing HTTP/TLS transport are retained.
There is no failover to another account.

Each request acquires a Redis exclusive probe lease and the same account
concurrency slot used by business traffic. Unavailable capacity or an account
that is not schedulable returns HTTP 409 with `code: busy`, `status: skipped`.
Requests last at most 120 seconds, or the configured slot lifetime minus
15 seconds if that is shorter. The exclusive lease outlives the deadline by
30 seconds. Both reservations are released on every exit; abandoned leases
expire. This coordinates instances sharing Redis, not separate installations.

SSE events are `probe_start`, `content` and `probe_complete`. Every event carries
`account_id`, `requested_model`, `mapped_model`, `elapsed_ms`, `complete`, and
`usage`. Only `probe_complete` with `complete: true` and `status: completed`
certifies a complete answer. Usage is `null` when absent upstream; missing
usage counters remain null. Text arrives in `content.text` fragments.

There must be a complete `response.completed` SSE frame with
`response.status == completed`, no error/incomplete details, and nonempty text.
EOF, `[DONE]` alone, failed/incomplete/cancelled responses, parsing errors,
client cancellation and limits are failures. Limits are 256 KiB of output,
512 KiB per event and 2 MiB of stream input. No upstream token-budget parameter
is sent because the Codex OAuth transport does not consistently support it.

Upstream failures are SSE results, not administrator HTTP 401 responses.
`category` distinguishes `upstream_auth`, `upstream_rate_limit`,
`upstream_error`, `transport_error`, `timeout`, `cancelled`, etc.;
`upstream_status` contains the actual upstream HTTP status. Provider error
bodies, transport errors, credentials and proxy URLs are never emitted.
An explicit upstream HTTP 401 records a sanitized account authentication error.
Success does not clear errors, restore scheduling, update groups, persist
answers or change billing. The existing `/test` endpoint remains unchanged.

The external degradation monitor owns scoring, history, retries and group
changes. This endpoint does not coordinate an independent browser recovery
service: callers must verify recovery ownership before probing or migrating.
No automatic migration is enabled by this change. Copies of production
credentials must stay isolated from upstream access until their ownership
has been explicitly assigned.

When `TOKEN_REFRESH_ENABLED=false`, quality probes use only the stored access
token and reject missing/near-expiry expiry metadata with `credential_expired`.
They do not invoke the token provider or rotate shared refresh tokens. Other
ordinary gateway endpoints retain their existing behavior.

## Local candy benchmark

`tools/candy_probe.py` uses the original fixed question and delivery contract
from ranxi2001/sub2api production commit
`06958da715c205487703037cc40f4209892236b4`, `pelican_scheduled.go`, and ports
its `candy_answer.go` local matcher. The expected answer is the configured
constant `21`; no solver, external website, or judge model is needed.

The matcher accepts unambiguous answers including `21`, `21个`, `二十一颗糖果`
and `The answer is 21.`. It rejects `121`, `21或22`, `不是21`, split digits,
decimals and contradictory text. Only certified complete, nonempty answers
are graded. Transport failures, incomplete streams and empty output remain
unknown. Test vectors are taken from ranxi's `candy_answer_test.go`.

This is the builtin local candy path. Ranxi's general quality operations also
support a separately configured LLM/Jev semantic judge; that path is not used
here. Similarly, its optional repeated-429 degradation policy, model isolation,
BPS and automatic recovery are not enabled. A wrong answer requires two more
independent wrong answers before the caller labels it confirmed; mixed unknown
or passed samples cannot confirm degradation. The original answer and complete
status must remain in private evidence. No group writes are performed.

Run `python3 -m unittest discover -s tools -p test_candy_probe.py` locally.
The client makes a single fixed-account request to the selected Sub2API quality
endpoint. Callers must reserve shared upstream capacity across installations,
keep cloned token refresh disabled, and coordinate any recovery in progress.

Sources:
- https://github.com/ranxi2001/sub2api/blob/06958da715c205487703037cc40f4209892236b4/backend/internal/service/pelican_scheduled.go
- https://github.com/ranxi2001/sub2api/blob/06958da715c205487703037cc40f4209892236b4/backend/internal/service/candy_answer.go
- https://github.com/ranxi2001/sub2api/blob/06958da715c205487703037cc40f4209892236b4/docs/account-quality-operations.md
