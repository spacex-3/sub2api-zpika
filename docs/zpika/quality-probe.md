# Administrator account quality probes

Based on upstream v0.2.28 (`aa5d53fe81509314f371d53e3b3aa6495ac88b00`).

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

`tools/candy_probe.py` contains the question, an exhaustive local solver, strict
answer grading and a standard-library client for the quality-probe endpoint.
It never contacts Manxue or a remote judge. Run `python3 tools/candy_probe.py`
to verify the answer locally, and `python3 -m unittest discover -s tools -p
test_candy_probe.py` to check the grading rules. The minimum is 21, uniquely
achieved at that total by choosing 9 round and 12 star candies. Only an exact
integer in a certified complete answer is scored; malformed answers and
incomplete/error streams remain unknown. The client performs one fixed-account
request without retries, migrations, notifications or public history writes.
Callers must reserve any shared upstream account capacity across independent
installations before issuing a real request, and must not refresh cloned tokens.
