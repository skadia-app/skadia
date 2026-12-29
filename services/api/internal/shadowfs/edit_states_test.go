package shadowfs

import (
	"fmt"
	"strings"
	"testing"
)

type priorEdit struct {
	backend string
	present bool
}

// A linked legacy or foreign file and an owned record can be on different
// backends. Either file can be missing independently of its registration.
func TestEditExistingStates(t *testing.T) {
	locations := func(exists bool) []priorEdit {
		if !exists {
			return []priorEdit{{}}
		}
		return []priorEdit{{"local", true}, {"local", false}, {"s3", true}, {"s3", false}}
	}
	for _, target := range []string{"local", "s3"} {
		for _, link := range []string{"none", "own", "legacy", "shared", "foreign"} {
			for _, status := range []string{"none", "active", "archived"} {
				if link == "own" && status == "none" {
					continue
				}
				for _, own := range locations(status != "none") {
					for _, extra := range locations(link != "none" && link != "own") {
						name := fmt.Sprintf("%s/%s/%s/own=%s-%t/extra=%s-%t", target, link, status, own.backend, own.present, extra.backend, extra.present)
						t.Run(name, func(t *testing.T) { checkExistingEdits(t, target, link, status, own, extra) })
					}
				}
			}
		}
	}
}

func checkExistingEdits(t *testing.T, target, link, status string, own, extra priorEdit) {
	t.Helper()
	local, objects := t.TempDir(), t.TempDir()
	fs := onceTestStore(t, target, local, NewLocalBackend(local), 0)
	fs.s3 = NewLocalBackend(objects)
	entry := editEntry(t, fs)
	ctx := t.Context()
	add := func(where priorEdit, name, state string, parent *string) string {
		t.Helper()
		path := entry.UserID + "/" + name + ".json"
		if where.present {
			be, err := fs.backendFor(where.backend)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := be.Write(ctx, path, strings.NewReader("old"), entry.ContentType, true, nil); err != nil {
				t.Fatal(err)
			}
		}
		var id string
		if err := fs.pool.QueryRow(ctx, `INSERT INTO user_files(user_id,file_type,file_name,content_type,storage_backend,
 storage_path,size_bytes,parent_type,parent_id,status) VALUES($1,'edit','draft.json','application/json',$2,$3,3,
 CASE WHEN $4::uuid IS NULL THEN NULL ELSE 'activity' END,$4,$5) RETURNING id`, entry.UserID, where.backend, path, parent, state).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	var owned, linked, other string
	var otherOwner *string
	if status != "none" {
		owned = add(own, "own", status, entry.ParentID)
	}
	keep := link == "shared" || link == "foreign"
	if keep {
		if err := fs.pool.QueryRow(ctx, "INSERT INTO activities(user_id,started_at,sport_type) VALUES($1,now(),'running') RETURNING id", entry.UserID).Scan(&other); err != nil {
			t.Fatal(err)
		}
	}
	switch link {
	case "own":
		linked = owned
	case "legacy", "shared":
		linked = add(extra, "legacy", "active", nil)
	case "foreign":
		otherOwner = &other
		linked = add(extra, "foreign", "active", otherOwner)
	}
	if linked != "" {
		storageSQL(t, fs.pool, "UPDATE activities SET sidecar_file_id=$1 WHERE id=$2", linked, entry.ParentID)
	}
	if keep {
		storageSQL(t, fs.pool, "UPDATE activities SET sidecar_file_id=$1 WHERE id=$2", linked, other)
	}
	// Both retired files count toward the precheck credit. A retained
	// file must still count after registration.
	fs.maxUserBytes = 3
	if keep {
		fs.maxUserBytes += 3
	}
	rec := putEdit(t, fs, entry, "new")
	if rec.Status != "active" || rec.StorageBackend != target || rec.ParentID == nil || *rec.ParentID != *entry.ParentID {
		t.Fatalf("save: %+v", rec)
	}
	if owned != "" && rec.ID != owned {
		t.Errorf("owned record %s replaced by %s", owned, rec.ID)
	}
	if owned == "" && link == "legacy" && rec.ID != linked {
		t.Error("legacy record not adopted")
	}
	records, files := 1, 1
	if keep {
		records++
		if extra.present {
			files++
		}
		var ok bool
		if err := fs.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM activities a JOIN user_files f ON a.sidecar_file_id=f.id
 WHERE a.id=$1 AND f.id=$2 AND f.storage_backend=$3 AND f.parent_id IS NOT DISTINCT FROM $4::uuid)`,
			other, linked, extra.backend, otherOwner).Scan(&ok); err != nil || !ok || rec.ID == linked {
			t.Errorf("other reference changed: %v", err)
		}
		if extra.present {
			rc, err := fs.Get(ctx, entry.UserID, linked)
			if err != nil {
				t.Fatal(err)
			}
			if got := readAllAndClose(t, rc); string(got) != "old" {
				t.Errorf("other edits = %q", got)
			}
		}
	}
	rows, err := fs.List(ctx, entry.UserID, new("edit"))
	if err != nil || len(rows) != records || countFiles(t, local)+countFiles(t, objects) != files {
		t.Fatalf("expected %d records and %d files, got %+v, %v", records, files, rows, err)
	}
	if used, err := fs.DiskUsage(ctx, entry.UserID); err != nil || used != int64(3*records) {
		t.Errorf("usage = %d, %v", used, err)
	}
}
