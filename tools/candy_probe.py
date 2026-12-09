#!/usr/bin/env python3
"""Offline candy grading and a bounded client for the account quality endpoint.

No Manxue, remote judge, or other site is contacted. Only the selected Sub2API
administrator quality-probe endpoint receives a request. Tokens stay in memory.
"""
import itertools
import json
import re
import urllib.error
import urllib.request

PROMPT = """一个不透明的黑色袋子中有苹果、桃子、西瓜三种口味的糖果，数量如下：
             苹果味  桃子味  西瓜味
圆形           7       9       8
五角星形       7       6       4
取糖时不能看见或分辨口味，但可以通过手感区分圆形与五角星形，因此可以选择所取糖果的形状。需要在活动开始前决定取出的总数。
最少取出多少个糖果，才能保证在最不利的口味分布下，取出的糖果中至少有一颗苹果味和一颗桃子味，并且这两颗糖果的形状不同？
请自行推理，只输出最少数量的阿拉伯数字，不要解释、标点、单位或其他文字。"""
BENCHMARK_VERSION = "candy-7-9-8-7-6-4-v1"


def solve():
    """Enumerate every feasible flavor allocation, then every shape strategy."""
    capacities = (7, 9, 8, 7, 6, 4)
    bad = set()
    for a, p, w, sa, sp, sw in itertools.product(*(range(n + 1) for n in capacities)):
        if not ((a > 0 and sp > 0) or (p > 0 and sa > 0)):
            bad.add((a + p + w, sa + sp + sw))
    safe = [(r + s, r, s) for r in range(25) for s in range(18) if (r, s) not in bad]
    minimum = min(total for total, _, _ in safe)
    return minimum, [(r, s) for total, r, s in safe if total == minimum]


EXPECTED, STRATEGIES = solve()
assert EXPECTED == 21 and (9, 12) in STRATEGIES


def grade(text, completion):
    """Only exact integer answers to a certified complete stream are scored."""
    if not completion.get("complete") or completion.get("status") != "completed":
        return "unknown"
    answer = text.strip()
    if not re.fullmatch(r"[0-9]{1,3}", answer):
        return "unknown"
    return "pass" if int(answer) == EXPECTED else "incorrect"


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def probe_account(base_url, admin_key, account_id, model="gpt-6.1-sol", effort="high"):
    """One fixed-account request, no retries or account/group mutations."""
    payload = {"model_id": model, "prompt": PROMPT, "reasoning_effort": effort}
    req = urllib.request.Request(
        base_url.rstrip("/") + f"/api/v1/admin/accounts/{int(account_id)}/quality-probe",
        data=json.dumps(payload, ensure_ascii=False).encode(),
        headers={"Content-Type": "application/json", "x-api-key": admin_key},
    )
    opener = urllib.request.build_opener(NoRedirect)
    text = []
    completion = {"complete": False, "status": "failed", "category": "missing_completion"}
    try:
        with opener.open(req, timeout=150) as response:
            size = 0
            for raw in response:
                size += len(raw)
                if size > 2 << 20:
                    completion["category"] = "response_limit"
                    break
                if not raw.startswith(b"data: "):
                    continue
                event = json.loads(raw[6:])
                if event.get("account_id") != account_id or event.get("requested_model") != model:
                    completion["category"] = "identity_mismatch"
                    break
                if event.get("type") == "content":
                    text.append(event.get("text", ""))
                elif event.get("type") == "probe_complete":
                    completion = event
                    break
    except urllib.error.HTTPError as error:
        completion["http_status"] = error.code
        completion["category"] = "busy" if error.code == 409 else "gateway_error"
    except (OSError, ValueError):
        completion = {"complete": False, "status": "failed", "category": "transport_or_parse_error"}
    answer = "".join(text)
    return {"account_id": account_id, "benchmark": BENCHMARK_VERSION,
            "answer": answer, "grade": grade(answer, completion), "completion": completion}


if __name__ == "__main__":
    print(json.dumps({"benchmark": BENCHMARK_VERSION, "minimum": EXPECTED,
                      "shape_strategies": STRATEGIES}, ensure_ascii=False))
