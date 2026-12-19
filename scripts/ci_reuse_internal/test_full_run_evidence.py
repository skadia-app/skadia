"""In-memory regression checks for complete, consistent full-run evidence."""

import sys
from copy import deepcopy
from datetime import datetime, timezone
from pathlib import Path
from unittest import TestCase
from urllib.parse import parse_qs, urlsplit

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / ".github/actions/ci-reuse"))
import ci_reuse  # noqa: E402

NOW = datetime(2030, 1, 10, 12, tzinfo=timezone.utc)
CFG = {"repo": "example-org/example-repo", "branch": "main"}
SHA = "a" * 40
OTHER_SHA = "b" * 40


def run(**changes):
    value = {
        "id": 1,
        "event": "schedule",
        "head_branch": "main",
        "head_sha": SHA,
        "created_at": "2030-01-09T12:00:00Z",
        "status": "completed",
        "conclusion": "success",
        "run_attempt": 1,
    }
    return value | changes


FRESH = ("schedule", "workflow_dispatch")


def answer(runs):
    return {"total_count": len(runs), "workflow_runs": runs}


class EvidenceAPI:
    """Never uses a process or network; returns independent response copies.

    Answers the freshness window per requested event, and the runs of a
    commit. An entry in later replaces the answer from the second request
    for its listing on.
    """

    def __init__(self, scheduled=None, manual=None, commit=None):
        self.answers = {
            "schedule": answer([run()] if scheduled is None else scheduled),
            "workflow_dispatch": answer(manual or []),
            "commit": answer([run()] if commit is None else commit),
        }
        self.later = {}
        self.calls = []
        self.keys = []

    def get(self, endpoint):
        self.calls.append(endpoint)
        query = parse_qs(urlsplit(endpoint).query)
        key = query.get("event", ["all events"])[0] if "created" in query else "commit"
        self.keys.append(key)
        if key in self.later and self.keys.count(key) > 1:
            return deepcopy(self.later[key])
        return deepcopy(self.answers[key])


class FullRunEvidence(TestCase):
    def check(self, api):
        try:
            return ci_reuse.check_full_run(api, CFG, "tests.yml", 48, NOW)[0]
        except ci_reuse.ReuseError:
            return False

    def test_complete_manual_and_scheduled_evidence_remains_eligible(self):
        self.assertTrue(self.check(EvidenceAPI()))
        manual = run(event="workflow_dispatch")
        self.assertTrue(self.check(EvidenceAPI(scheduled=[], manual=[manual], commit=[manual])))

    def test_all_comparable_entries_decide_regardless_of_order(self):
        for timestamp in ("2030-01-09T12:00:00Z", "2030-01-10T08:00:00Z"):
            failed = run(id=2, head_sha=OTHER_SHA, created_at=timestamp, conclusion="failure")
            for batch in ([run(), failed], [failed, run()]):
                with self.subTest(timestamp=timestamp, batch=batch):
                    self.assertFalse(self.check(EvidenceAPI(scheduled=batch)))

    def test_observed_doubt_is_not_forgotten_by_commit_listing(self):
        failed = run(conclusion="failure")
        green = run(id=2, event="workflow_dispatch", created_at="2030-01-10T08:00:00Z")
        self.assertFalse(self.check(EvidenceAPI([failed], [green], [green])))

    def test_later_pending_rerun_after_completed_entry_blocks(self):
        pending = run(
            id=2,
            head_sha=OTHER_SHA,
            created_at="2030-01-10T08:00:00Z",
            status="in_progress",
            conclusion=None,
            run_attempt=2,
        )
        self.assertFalse(self.check(EvidenceAPI(scheduled=[run(), pending])))

    def test_pending_entry_requires_explicit_null_conclusion_and_time(self):
        for field in ("conclusion", "created_at"):
            pending = run(id=2, status="queued", conclusion=None)
            del pending[field]
            with self.subTest(field=field):
                self.assertFalse(self.check(EvidenceAPI(scheduled=[run(), pending])))

    def test_all_observed_selected_commit_runs_must_remain_consistent(self):
        pending = run(id=2, status="queued", conclusion=None)
        self.assertFalse(self.check(EvidenceAPI(scheduled=[pending, run()], commit=[run()])))
        changed = pending | {"status": "in_progress"}
        self.assertFalse(self.check(EvidenceAPI([pending, run()], commit=[changed, run()])))

    def test_creation_time_difference_between_lists_blocks(self):
        self.assertFalse(self.check(EvidenceAPI(commit=[run(created_at="2030-01-09T11:00:00Z")])))

    def test_unrecognized_or_missing_commit_event_is_not_ignored(self):
        for event in (None, "", "new_event", 42):
            with self.subTest(event=event):
                self.assertFalse(self.check(EvidenceAPI(commit=[run(), run(id=2, event=event)])))
        incomplete = run(id=2)
        del incomplete["event"]
        self.assertFalse(self.check(EvidenceAPI(commit=[run(), incomplete])))

    def test_known_other_events_do_not_count_as_full_runs(self):
        for event in ("push", "pull_request", "pull_request_target", "merge_group"):
            with self.subTest(event=event):
                self.assertTrue(self.check(EvidenceAPI(commit=[run(), run(id=2, event=event)])))

    def test_unknown_completed_conclusion_is_invalid(self):
        for value in ("unknown", "pending", "in_progress"):
            with self.subTest(value=value), self.assertRaises(ci_reuse.ReuseError):
                ci_reuse.full_run_state(run(conclusion=value), CFG)

    def test_nonpositive_ids_are_invalid(self):
        for value in (0, -1, True):
            with self.subTest(value=value), self.assertRaises(ci_reuse.ReuseError):
                ci_reuse.full_run_state(run(id=value), CFG)

    def test_future_creation_time_blocks(self):
        future = run(created_at="2030-01-10T12:00:01Z")
        self.assertFalse(self.check(EvidenceAPI([future], commit=[future])))

    def test_complete_metadata_is_required_on_every_evidence_listing(self):
        for key in (*FRESH, "commit"):
            for count in (None, True, "1", -1, 2, 1000, 1001):
                api = EvidenceAPI()
                api.answers[key]["total_count"] = count
                with self.subTest(key=key, count=count):
                    self.assertFalse(self.check(api))
            api = EvidenceAPI()
            del api.answers[key]["total_count"]
            with self.subTest(key=key, count="missing"):
                self.assertFalse(self.check(api))

    def test_duplicate_ids_cannot_prove_complete_coverage(self):
        for key in (*FRESH, "commit"):
            api = EvidenceAPI()
            twice = run(event=key) if key in FRESH else run()
            api.answers[key] = {"total_count": 2, "workflow_runs": [twice, twice]}
            with self.subTest(key=key):
                self.assertFalse(self.check(api))

    def test_mutable_multiple_pages_fall_back_without_further_requests(self):
        for key, calls in (("schedule", 1), ("workflow_dispatch", 2), ("commit", 4)):
            api = EvidenceAPI()
            event = key if key in FRESH else "schedule"
            batch = [run(id=i + 1, event=event) for i in range(100)]
            api.answers[key] = {"total_count": 101, "workflow_runs": batch}
            with self.subTest(key=key):
                self.assertFalse(self.check(api))
                self.assertEqual(len(api.calls), calls)
                self.assertTrue(all("page=2" not in call for call in api.calls))

    def test_complete_single_page_boundary_is_accepted(self):
        batch = [run(id=i + 1) for i in range(100)]
        self.assertTrue(self.check(EvidenceAPI(scheduled=batch, commit=batch)))

    def test_freshness_queries_have_inclusive_lower_bound_and_no_status_filter(self):
        api = EvidenceAPI()
        self.assertTrue(self.check(api))
        self.assertEqual(len(api.calls), 4)
        for endpoint in api.calls[:3]:
            query = parse_qs(urlsplit(endpoint).query)
            self.assertEqual(query.get("branch"), ["main"])
            self.assertEqual(query.get("created"), [">=2030-01-08T12:00:00Z"])
            self.assertNotIn("status", query)
            self.assertEqual(query["per_page"], ["100"])

    def test_old_same_commit_failure_still_blocks(self):
        failed = run(id=2, created_at="2029-01-01T12:00:00Z", conclusion="failure")
        self.assertFalse(self.check(EvidenceAPI(commit=[run(), failed])))

    def test_new_commit_recovers_from_old_failure(self):
        old = run(
            id=2,
            head_sha=OTHER_SHA,
            created_at="2030-01-08T13:00:00Z",
            conclusion="failure",
        )
        self.assertTrue(self.check(EvidenceAPI(scheduled=[old, run()])))

    def test_untyped_status_is_invalid_evidence(self):
        for status in ([], {}):
            with self.subTest(status=status), self.assertRaises(ci_reuse.ReuseError):
                ci_reuse.full_run_state(run(status=status), CFG)

    def test_every_required_state_field_must_be_present(self):
        for field in run():
            value = run()
            del value[field]
            with self.subTest(field=field), self.assertRaises(ci_reuse.ReuseError):
                ci_reuse.full_run_state(value, CFG)

    def test_new_recent_run_seen_only_in_commit_listing_blocks(self):
        self.assertFalse(self.check(EvidenceAPI(commit=[run(), run(id=2)])))

    def test_same_id_cannot_be_reclassified_as_non_full(self):
        self.assertFalse(self.check(EvidenceAPI(commit=[run(event="push")])))

    def test_pending_successor_with_complete_evidence_does_not_block(self):
        pending = run(
            id=2,
            status="in_progress",
            conclusion=None,
            created_at="2030-01-10T08:00:00Z",
        )
        self.assertTrue(self.check(EvidenceAPI([run(), pending], commit=[run(), pending])))

    def test_older_other_commit_pending_rerun_does_not_block_new_green_commit(self):
        pending = run(
            id=2,
            head_sha=OTHER_SHA,
            created_at="2030-01-08T13:00:00Z",
            status="in_progress",
            conclusion=None,
            run_attempt=2,
        )
        self.assertTrue(self.check(EvidenceAPI(scheduled=[pending, run()])))

    def test_equal_rank_green_runs_of_different_commits_require_full_ci(self):
        other = run(id=2, head_sha=OTHER_SHA)
        for batch in ([run(), other], [other, run()]):
            with self.subTest(batch=batch):
                self.assertFalse(self.check(EvidenceAPI(scheduled=batch, commit=batch[:1])))
        manual = other | {"event": "workflow_dispatch"}
        self.assertFalse(self.check(EvidenceAPI([run()], [manual], [run()])))

    def test_equal_rank_green_runs_of_same_commit_remain_eligible(self):
        manual = run(id=2, event="workflow_dispatch")
        self.assertTrue(self.check(EvidenceAPI([run()], [manual], [run(), manual])))

    def test_startup_failure_is_known_negative_but_new_commit_can_recover(self):
        failed = run(id=2, conclusion="startup_failure", created_at="2030-01-08T13:00:00Z")
        self.assertFalse(self.check(EvidenceAPI(scheduled=[failed, run()])))
        self.assertTrue(
            self.check(EvidenceAPI(scheduled=[failed | {"head_sha": OTHER_SHA}, run()]))
        )
        self.assertFalse(self.check(EvidenceAPI(scheduled=[run(conclusion="startup_failure")])))
        self.assertFalse(self.check(EvidenceAPI(commit=[run(), failed])))
        self.assertFalse(
            self.check(
                EvidenceAPI(
                    scheduled=[
                        run(),
                        failed | {"head_sha": OTHER_SHA, "created_at": "2030-01-10T08:00:00Z"},
                    ]
                )
            )
        )

    def test_fresh_window_is_read_per_event_as_one_snapshot(self):
        api = EvidenceAPI()
        self.assertTrue(self.check(api))
        self.assertEqual(api.keys, ["schedule", "workflow_dispatch", "schedule", "commit"])

    def test_scheduled_runs_changing_while_the_window_is_read_block(self):
        pending = run(id=2, status="in_progress", conclusion=None)
        for later in (
            [run(), pending | {"status": "completed", "conclusion": "failure"}],
            [run(), pending | {"run_attempt": 2}],
            [run(), pending | {"head_sha": OTHER_SHA}],
            [run(), pending, run(id=3, status="queued", conclusion=None)],
            [run()],
            [pending],
            [],
        ):
            with self.subTest(later=later):
                api = EvidenceAPI(scheduled=[run(), pending], commit=[run(), pending])
                api.later["schedule"] = answer(later)
                with self.assertRaisesRegex(ci_reuse.ReuseError, "changed while"):
                    ci_reuse.check_full_run(api, CFG, "tests.yml", 48, NOW)
                self.assertEqual(api.keys, ["schedule", "workflow_dispatch", "schedule"])

    def test_same_evidence_in_another_order_or_with_other_fields_is_unchanged(self):
        pending = run(id=2, status="in_progress", conclusion=None)
        api = EvidenceAPI(scheduled=[run(), pending], commit=[run(), pending])
        api.later["schedule"] = answer([pending | {"updated_at": "2030-01-10T11:59:59Z"}, run()])
        self.assertTrue(self.check(api))

    def test_second_reading_must_be_complete_too(self):
        api = EvidenceAPI()
        api.later["schedule"] = {"total_count": 101, "workflow_runs": [run()]}
        self.assertFalse(self.check(api))
        self.assertEqual(api.keys, ["schedule", "workflow_dispatch", "schedule"])

    def test_non_full_commit_rows_must_match_branch_and_commit_filters(self):
        for changes in (
            {"head_branch": "topic"},
            {"head_sha": OTHER_SHA},
            {"head_branch": None},
            {"head_sha": None},
        ):
            with self.subTest(changes=changes):
                other = run(id=2, event="push") | changes
                self.assertFalse(self.check(EvidenceAPI(commit=[run(), other])))

    def test_event_listing_must_hold_only_the_requested_event(self):
        for event in (None, "", "new_event", 42, "push", "workflow_dispatch"):
            with self.subTest(event=event):
                api = EvidenceAPI(scheduled=[run(), run(id=2, event=event)])
                with self.assertRaisesRegex(ci_reuse.ReuseError, "not a schedule run"):
                    ci_reuse.check_full_run(api, CFG, "tests.yml", 48, NOW)
                self.assertEqual(api.keys, ["schedule"])
        incomplete = run(id=2)
        del incomplete["event"]
        self.assertFalse(self.check(EvidenceAPI(scheduled=[run(), incomplete])))
        api = EvidenceAPI(manual=[run(id=2)])
        with self.assertRaisesRegex(ci_reuse.ReuseError, "not a workflow_dispatch run"):
            ci_reuse.check_full_run(api, CFG, "tests.yml", 48, NOW)

    def test_run_listed_under_both_events_blocks(self):
        api = EvidenceAPI(manual=[run(event="workflow_dispatch")])
        with self.assertRaisesRegex(ci_reuse.ReuseError, "more than one full-run event"):
            ci_reuse.check_full_run(api, CFG, "tests.yml", 48, NOW)
        self.assertEqual(api.keys, ["schedule", "workflow_dispatch", "schedule"])

    def test_fresh_rows_must_match_branch_and_time_filters(self):
        for changes, message in (
            ({"head_branch": "topic"}, "unexpected branch"),
            ({"head_sha": None}, "without a commit"),
            ({"created_at": "2029-01-01T12:00:00Z"}, "outside the requested freshness window"),
            ({"created_at": None}, "without a readable creation time"),
        ):
            for event in FRESH:
                with self.subTest(changes=changes, event=event):
                    other = run(id=2, event=event, status="queued", conclusion=None) | changes
                    api = EvidenceAPI(**{"manual" if event != "schedule" else "scheduled": [other]})
                    with self.assertRaisesRegex(ci_reuse.ReuseError, message):
                        ci_reuse.check_full_run(api, CFG, "tests.yml", 48, NOW)

    def test_runs_of_other_events_are_not_requested(self):
        # The window is asked per full-run event only, so the pushes to a
        # busy branch are never listed and cannot exhaust the page bound.
        api = EvidenceAPI()
        api.answers["all events"] = answer([run(id=i + 2, event="push") for i in range(101)])
        self.assertTrue(self.check(api))
        self.assertNotIn("all events", api.keys)

    def test_full_run_volume_beyond_one_page_requires_full_ci(self):
        batch = [run(id=i + 1) for i in range(101)]
        api = EvidenceAPI(scheduled=batch, commit=batch)
        api.answers["schedule"]["workflow_runs"] = batch[:100]
        self.assertFalse(self.check(api))
        self.assertEqual(api.keys, ["schedule"])

    def test_empty_commit_listing_requires_full_ci(self):
        self.assertFalse(self.check(EvidenceAPI(commit=[])))

    def test_startup_failure_is_not_a_valid_pending_conclusion(self):
        pending = run(status="in_progress", conclusion="startup_failure")
        self.assertFalse(self.check(EvidenceAPI([pending], commit=[pending])))
