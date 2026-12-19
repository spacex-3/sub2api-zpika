#!/usr/bin/env python3
"""Local candy grading and a bounded client for the account quality endpoint.

No Manxue, remote judge, or other site is contacted. Only the selected Sub2API
administrator quality-probe endpoint receives a request. Tokens stay in memory.
"""
import json
import re
import urllib.error
import urllib.request

# Adapted from ranxi2001/sub2api, production commit
# 06958da715c205487703037cc40f4209892236b4:
# backend/internal/service/pelican_scheduled.go and candy_answer.go.
# This uses their builtin local matcher, not their optional LLM/Jev judge.
PROMPT = """在一个黑色的袋子里放有三种口味的糖果，每种糖果有两种不同的形状（圆形和五角星形，不同的形状靠手感可以分辨）。现已知不同口味的糖和不同形状的数量统计如下表。参赛者需要在活动前决定摸出的糖果数目，那么，最少取出多少个糖果才能保证手中同时拥有不同形状的苹果味和桃子味的糖？（同时手中有圆形苹果味匹配五角星桃子味糖果，或者有圆形桃子味匹配五角星苹果味糖果都满足要求）
苹果味 桃子味 西瓜味
圆形 7 9 8
五角星形 7 6 4

只输出最终整数，不要解释。"""
BENCHMARK_VERSION = "ranxi-builtin-candy-06958da7-v1"
EXPECTED = 21
ANSWER_PATTERN = re.compile(
    r"^(?:(?:最终)?(?:答案|结果)(?:为|是)?[:：]?|(?:最少|至少)(?:需要)?(?:取出|抽取|摸出)?|(?:需要|取出|抽取|摸出))?"
    r"(?:21|二十一)(?:个|颗|粒)?(?:糖果|糖)?(?:即可)?[。.!！]?$|"
    r"^(?:(?:the)?answer(?:is|:)?|atleast)?21(?:candies)?[.!]?$"
)
SPLIT_NUMBER = re.compile(r"[0-9０-９][\s*_]+[0-9０-９]")


def candy_answer_correct(output):
    if SPLIT_NUMBER.search(output):
        return False
    cleaned = []
    for char in output:
        if char.isspace() or char in "*_`\"'“”":
            continue
        if "０" <= char <= "９":
            char = chr(ord(char) - ord("０") + ord("0"))
        cleaned.append(char.lower())
    return ANSWER_PATTERN.fullmatch("".join(cleaned)) is not None


def grade(text, completion):
    if not completion.get("complete") or completion.get("status") != "completed" or not text.strip():
        return "unknown"
    return "pass" if candy_answer_correct(text) else "incorrect"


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
    print(json.dumps({"benchmark": BENCHMARK_VERSION, "expected_answer": EXPECTED,
                      "judge": "ranxi builtin local matcher"}, ensure_ascii=False))
