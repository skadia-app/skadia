#!/usr/bin/env python3
"""Stand-in for `gh api` in the reuse check tests.

FAKE_GH_ROUTES names a JSON file {endpoint: [answer, ...]}; each answer is
{"exit": int, "body": any}. Calls to one endpoint take the answers in
order and repeat the last one. Every call is appended to FAKE_GH_LOG as a
JSON line; the tests check from that log that every call is a GET.
"""

import json
import os
import sys


def main(argv):
    with open(os.environ["FAKE_GH_LOG"], "a", encoding="utf-8") as log:
        log.write(json.dumps(argv) + "\n")
    endpoint = argv[-1]
    with open(os.environ["FAKE_GH_ROUTES"], encoding="utf-8") as handle:
        routes = json.load(handle)
    if endpoint not in routes:
        print(f"gh: Not Found (HTTP 404) {endpoint}", file=sys.stderr)
        return 1
    with open(os.environ["FAKE_GH_LOG"], encoding="utf-8") as log:
        calls = sum(1 for line in log if json.loads(line)[-1] == endpoint)
    answers = routes[endpoint]
    answer = answers[min(calls, len(answers)) - 1]
    if answer.get("exit", 0) != 0:
        print(answer.get("stderr", "gh: Server Error (HTTP 502)"), file=sys.stderr)
        return answer["exit"]
    body = answer["body"]
    sys.stdout.write(body if isinstance(body, str) else json.dumps(body))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
