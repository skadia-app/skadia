package database

import "testing"

func TestImportPage(t *testing.T) {
	f := newImportFixture(t)
	f.accept()
	f.newRecording()
	f.end(f.begin(f.accept()), ImportOutcome{Reason: "failed", Detail: "unreadable"})
	for i, after := range []string{"", "1", "2"} {
		counts, noted, entries, err := ImportPage(f.ctx, f.db.Pool, f.user, ImportRecording, "logbook", after, 1)
		if err != nil || noted != 0 || counts[ImportWaiting] != 1 || counts[ImportFailed] != 1 || len(entries) != min(1, 2-i) || i == 0 && entries[0].ExternalID != "1" || i == 1 && entries[0].Detail != "unreadable" {
			t.Fatalf("after %q: %v, %+v, %v", after, counts, entries, err)
		}
	}
}

func TestImportPageReferences(t *testing.T) {
	f := newImportFixture(t)
	a := f.begin(f.accept())
	a.Notes = []string{"tags_gone"}
	if err := f.create(a, nil); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE activities SET import_pending_hash=NULL,rule_unavailable_sources='{}' WHERE id=$1`, a.TargetID)
	f.end(a, ImportOutcome{})
	f.decide(a.OriginID, nil, false)
	f.newRecording()
	f.end(f.begin(f.accept()), ImportOutcome{Reason: ImportSimilar, SimilarID: a.TargetID})
	counts, noted, page, err := ImportPage(f.ctx, f.db.Pool, f.user, ImportRecording, "logbook", "", 10)
	if err != nil || counts[ImportCreated] != 1 || noted != 1 || len(page) != 1 || page[0].SimilarID != a.TargetID {
		t.Fatalf("counts %v, noted %d, entries %+v, %v", counts, noted, page, err)
	}
}
