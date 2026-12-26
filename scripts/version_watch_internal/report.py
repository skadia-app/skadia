"""Render version-watch results and synchronize the tracking issue."""

import json
import urllib.parse

from .checks import CHECKS
from .policy import (
    BODY_LIMIT,
    COMMENT_ROWS,
    ISSUE_AUTHOR,
    ISSUE_LABELS,
    ISSUE_TITLE,
    MARKER,
    STATE_RE,
    WatchError,
)


def merged_state(results, failures, previous):
    """{check: {key: item entry}} in the order of CHECKS.

    A failed check keeps its rows of the last successful run of that check.
    """
    state = {name: {item.key: item.entry() for item in items} for name, items in results.items()}
    state |= {name: previous.get(name, {}) for name in failures}
    order = [name for name, _ in CHECKS]
    names = sorted(state, key=lambda n: order.index(n) if n in order else len(order))
    return {name: state[name] for name in names if state[name]}


def render(state, failures, limit=BODY_LIMIT):
    """The issue body; rows that would exceed the size limit are left out.

    The stored state is never cut, so the next run still knows every row.
    """
    dump = json.dumps(state, sort_keys=True).replace("<", "\\u003c").replace(">", "\\u003e")
    introduction = (
        "This report tracks manual updates and compatibility checks. It does not open pull requests. Written by "
        "`scripts/version_watch.py`; manual edits are overwritten."
    )
    lines = [
        MARKER,
        f"<!-- version-watch-state: {dump} -->",
        introduction,
        "",
    ]
    if failures:
        failed = ", ".join(sorted(failures))
        lines += [f"> **Incomplete:** these checks failed, see the workflow log: {failed}", ""]
    rows = []
    for name, entries in state.items():
        for _, component, current, available, where, why in entries.values():
            if name in failures:
                why += "<br>_from the last successful run of this check_"
            row = (component, current, available, "<br>".join(where), why)
            rows.append("| " + " | ".join(v.replace("|", "\\|") for v in row) + " |")
    if rows:
        lines += [
            "| Component | Current | Available | Where | Notes |",
            "|---|---|---|---|---|",
        ]
    elif not failures:
        lines.append("Nothing is outdated.")
    used = sum(len(line) + 1 for line in lines)
    if used + sum(len(row) + 1 for row in rows) <= limit:
        lines += rows
    else:
        room = limit - used - 120  # for the note below
        shown = 0
        while shown < len(rows) and len(rows[shown]) + 1 <= room:
            room -= len(rows[shown]) + 1
            shown += 1
        lines += [*rows[:shown], "", f"{len(rows) - shown} more rows do not fit into an issue."]
    body = "\n".join(lines) + "\n"
    if len(body) > limit:
        raise WatchError(f"the stored state alone exceeds {limit} characters")
    return body


def tracking_issue(net, url):
    query = f"{url}?state=all&creator={urllib.parse.quote(ISSUE_AUTHOR)}"
    for issue in net.pages(query):
        if "pull_request" not in issue and MARKER in (issue.get("body") or ""):
            return issue
    return None


def previous_state(issue):
    match = STATE_RE.search((issue or {}).get("body") or "")
    try:
        state = json.loads(match[1]) if match else {}
    except json.JSONDecodeError:
        return {}
    well_formed = isinstance(state, dict) and all(
        isinstance(entries, dict)
        and all(isinstance(e, list) and len(e) == 6 for e in entries.values())
        for entries in state.values()
    )
    return state if well_formed else {}


def signals(key, signal):
    return signal if isinstance(signal, dict) else {key: signal}


def new_items(items, previous):
    """Match individual candidates even when they move into or out of a summary."""
    known = {}
    for key, entry in previous.items():
        known.update(signals(key, entry[0]))
    for item in items:
        current = signals(item.key, item.signal)
        if any(known.get(key) != value for key, value in current.items()):
            yield item


def sync(net, repository, results, failures):
    """Bring the single tracking issue up to date and return what was done."""
    url = f"https://api.github.com/repos/{repository}/issues"
    issue = tracking_issue(net, url)
    previous = previous_state(issue)
    state = merged_state(results, failures, previous)
    body = render(state, failures)

    if issue is None:
        if not state:
            return (
                "nothing outdated" if not failures else "nothing known yet, the run is incomplete"
            )
        new = {"title": ISSUE_TITLE, "body": body, "labels": ISSUE_LABELS}
        return f"created issue #{net.send('POST', url, new)['number']}"

    number = issue["number"]
    fresh = [
        item for name, items in results.items() for item in new_items(items, previous.get(name, {}))
    ]
    fields = {}
    if body != (issue.get("body") or "").replace("\r\n", "\n"):
        fields["body"] = body
    if not state and not failures:
        # An incomplete run never closes the issue.
        if issue["state"] == "open":
            fields |= {"body": body, "state": "closed", "state_reason": "completed"}
    elif fresh and issue["state"] == "closed":
        fields["state"] = "open"
    # The state is stored before the comment, so a write that keeps failing cannot
    # repeat the comment every week. Editing a body notifies nobody. The price: when
    # the comment fails after the state was stored, the next run sees these items as
    # known and never announces them; the error therefore names them.
    if fields:
        net.send("PATCH", f"{url}/{number}", fields)
    if fresh:
        rows = [f"- {i.component}: {i.current} → {i.available}" for i in fresh]
        if len(rows) > COMMENT_ROWS:
            rows = [*rows[:COMMENT_ROWS], f"- and {len(rows) - COMMENT_ROWS} more, see the table"]
        comment = "New since the last run:\n\n" + "\n".join(rows)
        try:
            net.send("POST", f"{url}/{number}/comments", {"body": comment})
        except WatchError as err:
            keys = ", ".join(i.key for i in fresh)
            raise WatchError(f"{err}; not announced by a comment: {keys}") from err
    return f"issue #{number}: {', '.join(fields) or 'unchanged'} ({len(fresh)} new)"
