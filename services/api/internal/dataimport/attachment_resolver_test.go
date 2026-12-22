package dataimport

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/gdprartifacts"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func attachmentTestSource(t *testing.T, kind string, entries map[string][]byte, failed []string, sourceUsers ...string) Source {
	t.Helper()
	manifest := Manifest{FormatVersion: 1, FailedFiles: failed}
	if len(sourceUsers) != 0 {
		manifest.UserID = sourceUsers[0]
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	all := make(map[string][]byte, len(entries)+1)
	maps.Copy(all, entries)
	all["manifest.json"] = raw
	var source Source
	switch kind {
	case "directory":
		dir := t.TempDir()
		for name, data := range all {
			file := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		source = NewDirSource(dir)
	case "zip":
		file := filepath.Join(t.TempDir(), "export.zip")
		if err := os.WriteFile(file, buildZipBytesForArtifactTest(t, all), 0o600); err != nil {
			t.Fatal(err)
		}
		source, err = NewZipSource(file)
	case "artifact_zip":
		store := newArtifactSourceTestStore()
		ref := store.put("export.zip", gdprartifacts.RoleSingleZIP, "application/zip", buildZipBytesForArtifactTest(t, all))
		source, err = NewArtifactZipSource(context.Background(), store, ref)
	case "multipart", "artifact_multipart":
		store := newArtifactSourceTestStore()
		meta := store.put("metadata.zip", gdprartifacts.RoleMetadataZIP, "application/zip", buildZipBytesForArtifactTest(t, map[string][]byte{"data/user_files.json": []byte(`[]`)}))
		// Separate canonical, legacy and companion entries across actual parts.
		keys := make([]string, 0, len(entries))
		for name := range entries {
			keys = append(keys, name)
		}
		sort.Strings(keys)
		refs := []gdprartifacts.ObjectRef{meta}
		parts := []ManifestPart{{Name: meta.Name, Role: "metadata", SizeBytes: meta.SizeBytes, SHA256: meta.SHA256}}
		for i, name := range keys {
			partName := fmt.Sprintf("files-%04d.zip", i+1)
			ref := store.put(partName, gdprartifacts.RoleFilesZIP, "application/zip", buildZipBytesForArtifactTest(t, map[string][]byte{name: entries[name]}))
			refs = append(refs, ref)
			parts = append(parts, ManifestPart{Name: ref.Name, Role: "files", SizeBytes: ref.SizeBytes, SHA256: ref.SHA256})
		}
		manifest.Multipart, manifest.Parts = true, parts
		raw, err = json.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}
		manifestRef := store.put("manifest.json", gdprartifacts.RoleManifest, "application/json", raw)
		if kind == "artifact_multipart" {
			source, err = NewArtifactMultiPartSource(context.Background(), store, artifactForSourceTest(append([]gdprartifacts.ObjectRef{manifestRef}, refs...)...))
		} else {
			dir := t.TempDir()
			for name, data := range store.objects {
				if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			source, err = NewMultiPartSource(dir)
		}
	default:
		t.Fatalf("unknown source kind %q", kind)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = source.Close() })
	return source
}

func readAttachmentTest(t *testing.T, rc io.ReadCloser, err error) string {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	data, readErr := io.ReadAll(rc)
	closeErr := rc.Close()
	if readErr != nil || closeErr != nil {
		t.Fatalf("read attachment: %v / %v", readErr, closeErr)
	}
	return string(data)
}

func TestAttachmentResolverUsesExactRecordedLayout(t *testing.T) {
	for _, kind := range []string{"directory", "zip", "multipart", "artifact_zip", "artifact_multipart"} {
		for _, tc := range []struct {
			name      string
			status    string
			canonical bool
		}{
			{"legacy_active", "active", false}, {"legacy_archived", "archived", false},
			{"canonical_active", "active", true}, {"canonical_archived", "archived", true},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				prefix := "activity/"
				if tc.status == "archived" {
					prefix = "_versions/" + prefix
				}
				name := prefix + "sample.fit"
				entries := map[string][]byte{name: []byte("legacy"), name + ".meta": []byte("legacy-meta")}
				if tc.canonical {
					entries["files/"+name] = []byte("canonical")
					entries["files/"+name+".meta"] = []byte("canonical-meta")
				}
				src := attachmentTestSource(t, kind, entries, nil)
				if rc, err := src.OpenFile(name); err == nil {
					rc.Close()
					t.Fatal("public OpenFile accepted a raw legacy name")
				}
				rec := userFileRecord{ID: "record", FileType: "activity", FileName: "sample.fit", Status: tc.status, HasSidecar: true}
				r, err := newAttachmentResolver(src, map[string]userFileRecord{rec.ID: rec})
				if err != nil {
					t.Fatal(err)
				}
				defer r.Close()
				rc, selected, err := r.Open(rec)
				want := "legacy"
				if tc.canonical {
					want = "canonical"
				}
				if got := readAttachmentTest(t, rc, err); got != want {
					t.Fatalf("attachment = %q, want %q", got, want)
				}
				meta, err := r.openCompanion(rec, selected+".meta")
				if got := readAttachmentTest(t, meta, err); got != want+"-meta" {
					t.Fatalf("companion = %q", got)
				}
				if kind == "directory" && src.EstimatedFileBytes() < int64(len("legacy")+len("legacy-meta")) {
					t.Fatal("legacy attachments missing from size estimate")
				}
			})
		}
	}
}

func TestAttachmentResolverDoesNotSubstituteOtherAttachments(t *testing.T) {
	for _, kind := range []string{"directory", "zip", "multipart", "artifact_zip", "artifact_multipart"} {
		for _, tc := range []struct {
			name    string
			rec     userFileRecord
			entries map[string][]byte
			failed  []string
		}{
			{"archived_is_not_active", userFileRecord{FileType: "activity", FileName: "sample.fit", Status: "archived"}, map[string][]byte{"files/activity/sample.fit": []byte("active"), "activity/sample.fit": []byte("active")}, nil},
			{"wrong_type", userFileRecord{FileType: "activity", FileName: "sample.fit", Status: "active"}, map[string][]byte{"files/media/sample.fit": []byte("media")}, nil},
			{"unsupported_legacy_type", userFileRecord{FileType: "data", FileName: "activities.json", Status: "active"}, map[string][]byte{"data/activities.json": []byte("metadata")}, nil},
			{"failed_canonical", userFileRecord{FileType: "activity", FileName: "sample.fit", Status: "active"}, map[string][]byte{"files/activity/sample.fit": []byte("partial"), "activity/sample.fit": []byte("other")}, []string{"files/activity/sample.fit"}},
			{"failed_legacy", userFileRecord{FileType: "activity", FileName: "sample.fit", Status: "active"}, map[string][]byte{"activity/sample.fit": []byte("partial")}, []string{"activity/sample.fit"}},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				src := attachmentTestSource(t, kind, tc.entries, tc.failed)
				r, err := newAttachmentResolver(src, map[string]userFileRecord{"record": tc.rec})
				if err != nil {
					t.Fatal(err)
				}
				defer r.Close()
				if rc, _, err := r.Open(tc.rec); err == nil {
					rc.Close()
					t.Fatal("unrelated or incomplete attachment was selected")
				}
			})
		}
	}
}

func TestAttachmentResolverRejectsDuplicateEntries(t *testing.T) {
	var data bytes.Buffer
	zw := zip.NewWriter(&data)
	for _, item := range []struct{ name, body string }{{"manifest.json", `{}`}, {"activity/sample.fit", "one"}, {"activity/sample.fit", "two"}} {
		w, err := zw.Create(item.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.Write([]byte(item.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "duplicate.zip")
	if err := os.WriteFile(file, data.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	src, err := NewZipSource(file)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	rec := userFileRecord{FileType: "activity", FileName: "sample.fit", Status: "active"}
	r, err := newAttachmentResolver(src, map[string]userFileRecord{"one": rec})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if rc, _, err := r.Open(rec); err == nil {
		rc.Close()
		t.Fatal("duplicate ZIP attachment accepted")
	}
}

func TestAttachmentResolverDirectoryDoesNotFollowLinks(t *testing.T) {
	for _, directory := range []bool{false, true} {
		dir := t.TempDir()
		outside := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(outside, "sample.fit"), []byte("not an attachment"), 0o600); err != nil {
			t.Fatal(err)
		}
		if directory {
			if err := os.Symlink(outside, filepath.Join(dir, "activity")); err != nil {
				t.Fatal(err)
			}
		} else {
			if err := os.Mkdir(filepath.Join(dir, "activity"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(outside, "sample.fit"), filepath.Join(dir, "activity", "sample.fit")); err != nil {
				t.Fatal(err)
			}
		}
		rec := userFileRecord{FileType: "activity", FileName: "sample.fit", Status: "active"}
		r, err := newAttachmentResolver(NewDirSource(dir), map[string]userFileRecord{"record": rec})
		if err != nil {
			t.Fatal(err)
		}
		if rc, _, err := r.Open(rec); err == nil {
			rc.Close()
			t.Fatal("linked attachment accepted")
		}
		r.Close()
	}
}

func TestAttachmentResolverCompanionsStayWithSelectedLayout(t *testing.T) {
	for _, canonical := range []bool{false, true} {
		for _, kind := range []string{"directory", "zip", "multipart", "artifact_zip", "artifact_multipart"} {
			t.Run(fmt.Sprintf("%s/canonical_%t", kind, canonical), func(t *testing.T) {
				blob, meta := "activity/sample.fit", "files/activity/sample.fit.meta"
				if canonical {
					blob, meta = "files/activity/sample.fit", "activity/sample.fit.meta"
				}
				src := attachmentTestSource(t, kind, map[string][]byte{blob: []byte("original"), meta: []byte("other-layout")}, nil)
				rec := userFileRecord{FileType: "activity", FileName: "sample.fit", Status: "active", HasSidecar: true}
				r, err := newAttachmentResolver(src, map[string]userFileRecord{"one": rec})
				if err != nil {
					t.Fatal(err)
				}
				defer r.Close()
				rc, selected, err := r.Open(rec)
				if err != nil {
					t.Fatal(err)
				}
				rc.Close()
				if rc, err := r.openCompanion(rec, selected+".meta"); err == nil {
					rc.Close()
					t.Fatal("companion came from another layout")
				}
			})
		}
	}
}

func TestAttachmentResolverMetadataIdentityIsUnambiguous(t *testing.T) {
	rec := userFileRecord{FileType: "activity", FileName: "sample.fit", Status: "active", HasSidecar: true}
	for _, companion := range []bool{false, true} {
		other := rec
		if companion {
			other.FileName += ".meta"
			other.HasSidecar = false
		}
		src := attachmentTestSource(t, "zip", map[string][]byte{"activity/sample.fit": []byte("original"), "activity/sample.fit.meta": []byte("metadata")}, nil)
		r, err := newAttachmentResolver(src, map[string]userFileRecord{"one": rec, "two": other})
		if err != nil {
			t.Fatal(err)
		}
		if companion {
			if rc, err := r.openCompanion(rec, "activity/sample.fit.meta"); err == nil {
				rc.Close()
				t.Fatal("primary file borrowed as a companion")
			}
		} else if rc, _, err := r.Open(rec); err == nil {
			rc.Close()
			t.Fatal("two records bound to one attachment")
		}
		r.Close()
	}
	for _, row := range []string{
		`{"id":"same","file_type":"media","file_name":"other.jpg","status":"active"}`,
		`{"id":"same","file_type":"activity","file_name":"sample.fit","status":"archived"}`,
	} {
		raw := `[{"id":"same","file_type":"activity","file_name":"sample.fit","status":"active"},` + row + `]`
		src := attachmentTestSource(t, "zip", map[string][]byte{"data/user_files.json": []byte(raw)}, nil)
		if _, err := loadUserFilesIndex(src); err == nil {
			t.Fatal("duplicate record ID replaced its original binding")
		}
	}
}

func TestAttachmentResolverRejectsDuplicatesAcrossFileParts(t *testing.T) {
	for _, kind := range []string{"multipart", "artifact_multipart"} {
		store := newArtifactSourceTestStore()
		meta := store.put("metadata.zip", gdprartifacts.RoleMetadataZIP, "application/zip", buildZipBytesForArtifactTest(t, map[string][]byte{"data/user_files.json": []byte(`[]`)}))
		refs := []gdprartifacts.ObjectRef{meta}
		parts := []ManifestPart{{Name: meta.Name, Role: "metadata", SHA256: meta.SHA256, SizeBytes: meta.SizeBytes}}
		for i := range 2 {
			ref := store.put(fmt.Sprintf("files-%04d.zip", i+1), gdprartifacts.RoleFilesZIP, "application/zip", buildZipBytesForArtifactTest(t, map[string][]byte{"activity/sample.fit": []byte(fmt.Sprint(i))}))
			refs = append(refs, ref)
			parts = append(parts, ManifestPart{Name: ref.Name, Role: "files", SHA256: ref.SHA256, SizeBytes: ref.SizeBytes})
		}
		manifest := store.putManifest(t, parts)
		var src Source
		var err error
		if kind == "artifact_multipart" {
			src, err = NewArtifactMultiPartSource(context.Background(), store, artifactForSourceTest(append([]gdprartifacts.ObjectRef{manifest}, refs...)...))
		} else {
			dir := t.TempDir()
			for name, data := range store.objects {
				if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			src, err = NewMultiPartSource(dir)
		}
		if err != nil {
			t.Fatal(err)
		}
		rec := userFileRecord{FileType: "activity", FileName: "sample.fit", Status: "active"}
		r, err := newAttachmentResolver(src, map[string]userFileRecord{"one": rec})
		if err != nil {
			t.Fatal(err)
		}
		if rc, _, err := r.Open(rec); err == nil {
			rc.Close()
			t.Fatal("duplicate legacy attachment across parts accepted")
		}
		r.Close()
		src.Close()
	}
}

func TestAttachmentResolverIdentifiesSameNamedRecords(t *testing.T) {
	for _, kind := range []string{"directory", "zip", "multipart", "artifact_zip", "artifact_multipart"} {
		t.Run(kind, func(t *testing.T) {
			records := []userFileRecord{
				{ID: "11111111-1111-4111-8111-111111111111", FileType: "activity", FileName: "original/sample.fit", Status: "active", HasSidecar: true},
				{ID: "22222222-2222-4222-8222-222222222222", FileType: "activity", FileName: "sample.fit", Status: "active", HasSidecar: true},
			}
			entries := map[string][]byte{"files/activity/sample.fit": []byte("old ambiguous"), "activity/sample.fit": []byte("older ambiguous")}
			index := map[string]userFileRecord{}
			for i, rec := range records {
				name, err := shadowfs.ExportAttachmentPath(rec.ID, rec.FileType, rec.FileName, rec.Status)
				if err != nil {
					t.Fatal(err)
				}
				entries[name] = []byte("identical bytes")
				entries[name+".meta"] = []byte(fmt.Sprintf("companion %d", i))
				index[rec.ID] = rec
			}
			src := attachmentTestSource(t, kind, entries, nil)
			r, err := newAttachmentResolver(src, index)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			for i, rec := range records {
				rc, name, err := r.Open(rec)
				if got := readAttachmentTest(t, rc, err); got != "identical bytes" {
					t.Fatalf("blob = %q", got)
				}
				rc, err = r.openCompanion(rec, name+".meta")
				if got := readAttachmentTest(t, rc, err); got != fmt.Sprintf("companion %d", i) {
					t.Fatalf("companion = %q", got)
				}
			}
		})
	}
}

func TestAttachmentResolverFailedIdentifiedPathBlocksFallback(t *testing.T) {
	rec := userFileRecord{ID: "11111111-1111-4111-8111-111111111111", FileType: "activity", FileName: "sample.fit", Status: "active"}
	name, err := shadowfs.ExportAttachmentPath(rec.ID, rec.FileType, rec.FileName, rec.Status)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"directory", "zip", "multipart", "artifact_zip", "artifact_multipart"} {
		t.Run(kind, func(t *testing.T) {
			src := attachmentTestSource(t, kind, map[string][]byte{name: []byte("partial"), "files/activity/sample.fit": []byte("old"), "activity/sample.fit": []byte("older")}, []string{name})
			r, err := newAttachmentResolver(src, map[string]userFileRecord{rec.ID: rec})
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			if rc, _, err := r.Open(rec); err == nil {
				rc.Close()
				t.Fatal("incomplete identified file used another layout")
			}
		})
	}
}

type attachmentZIPEntry struct {
	name, body string
	mode       fs.FileMode
}

func attachmentTestZIP(t *testing.T, entries []attachmentZIPEntry) []byte {
	t.Helper()
	var data bytes.Buffer
	zw := zip.NewWriter(&data)
	for _, entry := range entries {
		h := &zip.FileHeader{Name: entry.name, Method: zip.Store}
		h.SetMode(entry.mode)
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.Write([]byte(entry.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func attachmentSourceWithZIP(t *testing.T, kind string, raw []byte, metadata bool) Source {
	t.Helper()
	store := newArtifactSourceTestStore()
	var src Source
	var err error
	switch kind {
	case "zip":
		file := filepath.Join(t.TempDir(), "export.zip")
		if err = os.WriteFile(file, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		src, err = NewZipSource(file)
	case "artifact_zip":
		ref := store.put("export.zip", gdprartifacts.RoleSingleZIP, "application/zip", raw)
		src, err = NewArtifactZipSource(t.Context(), store, ref)
	default:
		metaBytes := buildZipBytesForArtifactTest(t, map[string][]byte{"data/user_files.json": []byte(`[]`)})
		fileBytes := raw
		if metadata {
			metaBytes = raw
			fileBytes = buildZipBytesForArtifactTest(t, map[string][]byte{"files/unused": []byte("unused")})
		}
		meta := store.put("metadata.zip", gdprartifacts.RoleMetadataZIP, "application/zip", metaBytes)
		file := store.put("files-0001.zip", gdprartifacts.RoleFilesZIP, "application/zip", fileBytes)
		manifest := store.putManifest(t, []ManifestPart{{Name: meta.Name, Role: "metadata", SHA256: meta.SHA256, SizeBytes: meta.SizeBytes}, {Name: file.Name, Role: "files", SHA256: file.SHA256, SizeBytes: file.SizeBytes}})
		if kind == "artifact_multipart" {
			src, err = NewArtifactMultiPartSource(t.Context(), store, artifactForSourceTest(manifest, meta, file))
		} else {
			dir := t.TempDir()
			for name, data := range store.objects {
				if err = os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			src, err = NewMultiPartSource(dir)
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = src.Close() })
	return src
}

func TestAttachmentResolverRejectsNonregularEntriesBeforeFallback(t *testing.T) {
	rec := userFileRecord{ID: "11111111-1111-4111-8111-111111111111", FileType: "activity", FileName: "sample.fit", Status: "active"}
	identified, err := shadowfs.ExportAttachmentPath(rec.ID, rec.FileType, rec.FileName, rec.Status)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{identified, "files/activity/sample.fit", "activity/sample.fit"} {
		for _, mode := range []fs.FileMode{fs.ModeSymlink | 0o777, fs.ModeDir | 0o700, fs.ModeNamedPipe | 0o600} {
			for _, kind := range []string{"zip", "artifact_zip"} {
				t.Run(fmt.Sprintf("%s/%s/%v", kind, name, mode), func(t *testing.T) {
					entries := []attachmentZIPEntry{{"manifest.json", `{}`, 0o600}, {name, "sample", mode}}
					if name != "activity/sample.fit" {
						entries = append(entries, attachmentZIPEntry{"activity/sample.fit", "legacy", 0o600})
					}
					src := attachmentSourceWithZIP(t, kind, attachmentTestZIP(t, entries), false)
					r, err := newAttachmentResolver(src, map[string]userFileRecord{rec.ID: rec})
					if err != nil {
						t.Fatal(err)
					}
					defer r.Close()
					if rc, _, err := r.Open(rec); err == nil {
						rc.Close()
						t.Fatal("nonregular entry fell back or opened")
					}
				})
			}
		}
	}
	for _, directory := range []bool{false, true} {
		src := attachmentTestSource(t, "directory", map[string][]byte{"activity/sample.fit": []byte("legacy")}, nil)
		dir := src.(*DirSource).root
		name := filepath.Join(dir, identified)
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if directory {
			err = os.Mkdir(name, 0o700)
		} else {
			err = os.Symlink(filepath.Join(dir, "activity/sample.fit"), name)
		}
		if err != nil {
			t.Fatal(err)
		}
		r, err := newAttachmentResolver(src, map[string]userFileRecord{rec.ID: rec})
		if err != nil {
			t.Fatal(err)
		}
		if rc, _, err := r.Open(rec); err == nil {
			rc.Close()
			t.Fatal("invalid identified directory entry fell back")
		}
		r.Close()
	}
}

func TestAttachmentMetadataRejectsPhysicalAndEquivalentIdentityDuplicates(t *testing.T) {
	for _, kind := range []string{"zip", "artifact_zip", "multipart", "artifact_multipart"} {
		t.Run(kind, func(t *testing.T) {
			raw := attachmentTestZIP(t, []attachmentZIPEntry{{"manifest.json", `{}`, 0o600}, {"data/user_files.json", `[]`, 0o600}, {"data/user_files.json", `[{"id":"other"}]`, 0o600}})
			src := attachmentSourceWithZIP(t, kind, raw, true)
			if _, err := loadUserFilesIndex(src); err == nil {
				t.Fatal("ambiguous physical metadata accepted")
			}
		})
	}
	id := "a1111111-1111-4111-8111-111111111111"
	src := attachmentTestSource(t, "zip", map[string][]byte{"data/user_files.json": []byte(fmt.Sprintf(`[{"id":%q},{"id":%q}]`, id, strings.ToUpper(id)))}, nil)
	if _, err := loadUserFilesIndex(src); err == nil {
		t.Fatal("equivalent record identities accepted")
	}
}

func TestAttachmentResolverDoesNotReadAttachmentsFromMetadataPart(t *testing.T) {
	for _, kind := range []string{"multipart", "artifact_multipart"} {
		raw := attachmentTestZIP(t, []attachmentZIPEntry{{"data/user_files.json", `[]`, 0o600}, {"activity/sample.fit", "not a file part", 0o600}})
		src := attachmentSourceWithZIP(t, kind, raw, true)
		rec := userFileRecord{FileType: "activity", FileName: "sample.fit", Status: "active"}
		r, err := newAttachmentResolver(src, map[string]userFileRecord{"one": rec})
		if err != nil {
			t.Fatal(err)
		}
		if rc, _, err := r.Open(rec); err == nil {
			rc.Close()
			t.Fatal("attachment read from metadata part")
		}
		r.Close()
	}
}

func TestAttachmentRestoreKeepsOriginalWhenCompanionIsUnavailable(t *testing.T) {
	for _, issue := range []string{"missing", "duplicate", "failed"} {
		t.Run(issue, func(t *testing.T) {
			rec := userFileRecord{ID: "11111111-1111-4111-8111-111111111111", FileType: "activity", FileName: "sample.fit", Status: "active", HasSidecar: true, SizeBytes: 8}
			name, err := shadowfs.ExportAttachmentPath(rec.ID, rec.FileType, rec.FileName, rec.Status)
			if err != nil {
				t.Fatal(err)
			}
			index, err := json.Marshal([]userFileRecord{rec})
			if err != nil {
				t.Fatal(err)
			}
			manifest := `{}`
			if issue == "failed" {
				manifest = fmt.Sprintf(`{"failed_files":[%q]}`, name+".meta")
			}
			entries := []attachmentZIPEntry{{"manifest.json", manifest, 0o600}, {"data/user_files.json", string(index), 0o600}, {name, "original", 0o600}}
			if issue != "missing" {
				entries = append(entries, attachmentZIPEntry{name + ".meta", "partial", 0o600})
			}
			if issue == "duplicate" {
				entries = append(entries, attachmentZIPEntry{name + ".meta", "other", 0o600})
			}
			src := attachmentSourceWithZIP(t, "zip", attachmentTestZIP(t, entries), false)
			store := newMockShadowFS()
			eng := &Engine{ShadowFS: store}
			result := &ImportResult{}
			_, err = eng.importAllFiles(t.Context(), src, NewIDMap("source", "target"), "target", result, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if result.FilesImported != 1 || len(result.Warnings) != 1 || len(store.files) != 1 || len(store.companions) != 0 {
				t.Fatalf("original/companion result = %+v", result)
			}
			for _, entry := range store.entries {
				if entry.HasSidecar {
					t.Fatal("unavailable companion was declared present")
				}
			}
			for _, body := range store.files {
				if string(body) != "original" {
					t.Fatal("original changed")
				}
			}
		})
	}
}

func TestAttachmentRestoreRequestsDistinctNonEditRecords(t *testing.T) {
	for _, typ := range []string{"activity", "media", "edit"} {
		t.Run(typ, func(t *testing.T) {
			records := map[string]userFileRecord{}
			entries := map[string][]byte{}
			for _, id := range []string{"11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"} {
				rec := userFileRecord{ID: id, FileType: typ, FileName: "same.bin", Status: "active", SizeBytes: 4, HasSidecar: typ != "edit"}
				records[id] = rec
				name, err := shadowfs.ExportAttachmentPath(id, typ, rec.FileName, rec.Status)
				if err != nil {
					t.Fatal(err)
				}
				entries[name] = []byte("same")
				if rec.HasSidecar {
					entries[name+".meta"] = []byte(id)
				}
			}
			src := attachmentTestSource(t, "zip", entries, nil)
			r, err := newAttachmentResolver(src, records)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			store := newMockShadowFS()
			eng := &Engine{ShadowFS: store}
			result := &ImportResult{}
			ids := NewIDMap("source", "target")
			for id := range records {
				if err := eng.importFileByID(t.Context(), r, ids, "target", id, records, nil, result); err != nil {
					t.Fatal(err)
				}
			}
			if len(store.entries) != 2 || result.FilesImported != 2 {
				t.Fatal("record identities collapsed")
			}
			for id, entry := range store.entries {
				if entry.DistinctUpload != (typ != "edit") {
					t.Fatalf("DistinctUpload = %t for %s", entry.DistinctUpload, typ)
				}
				if typ != "edit" && len(store.companions[id+".meta"]) == 0 {
					t.Fatal("own companion missing")
				}
			}
		})
	}
}

func TestDirectoryAttachmentEstimateDoesNotFollowLegacyRootLink(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(outside, "activity"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "activity", "sample.fit"), []byte("not in export"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "_versions")); err != nil {
		t.Fatal(err)
	}
	if size := NewDirSource(dir).EstimatedFileBytes(); size != 0 {
		t.Fatalf("followed legacy root link: %d bytes", size)
	}
}

func TestAttachmentResolverLegacyFilesystemUsesExactOwnedStoragePaths(t *testing.T) {
	const sourceID = "33333333-3333-4333-8333-333333333333"
	hash := strings.Repeat("a", 64)
	for _, kind := range []string{"directory", "zip", "multipart", "artifact_zip", "artifact_multipart"} {
		for _, status := range []string{"active", "archived"} {
			t.Run(kind+"/"+status, func(t *testing.T) {
				prefix := "activities/2026/"
				if status == "archived" {
					prefix += "_archive/"
				}
				records := map[string]userFileRecord{}
				entries := map[string][]byte{}
				for i, id := range []string{"11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"} {
					relative := fmt.Sprintf("%sphysical-%d.fit", prefix, i)
					rec := userFileRecord{ID: id, UserID: sourceID, StorageBackend: "local", StoragePath: sourceID + "/" + relative, FileType: "activity", FileName: "same.fit", FileHash: &hash, Status: status, HasSidecar: true}
					records[id] = rec
					entries["files/"+relative] = []byte(id)
					entries["files/"+relative+".meta"] = []byte("meta " + id)
				}
				src := attachmentTestSource(t, kind, entries, nil, sourceID)
				r, err := newAttachmentResolver(src, records)
				if err != nil {
					t.Fatal(err)
				}
				defer r.Close()
				for id, rec := range records {
					rc, name, err := r.Open(rec)
					if got := readAttachmentTest(t, rc, err); got != id {
						t.Fatal("wrong physical original")
					}
					rc, err = r.openCompanion(rec, name+".meta")
					if got := readAttachmentTest(t, rc, err); got != "meta "+id {
						t.Fatal("wrong physical companion")
					}
				}
			})
		}
	}
	rec := userFileRecord{ID: "11111111-1111-4111-8111-111111111111", UserID: sourceID, StorageBackend: "local", StoragePath: sourceID + "/activities/2026/sample.fit", FileType: "activity", FileName: "sample.fit", FileHash: &hash, Status: "active"}
	for _, change := range []func(*userFileRecord){
		func(r *userFileRecord) { r.UserID = r.ID }, func(r *userFileRecord) { r.StorageBackend = "s3" },
		func(r *userFileRecord) { r.StoragePath = r.ID + "/activities/2026/sample.fit" },
		func(r *userFileRecord) { r.StoragePath = sourceID + "/media/sample.fit" },
		func(r *userFileRecord) { r.Status = "archived" }, func(r *userFileRecord) { r.FileHash = nil },
		func(r *userFileRecord) { r.StoragePath = sourceID + "/activities/../sample.fit" },
		func(r *userFileRecord) { r.StoragePath = sourceID + "/activities/_edits/sample.fit" },
	} {
		bad := rec
		change(&bad)
		r := &attachmentResolver{sourceUserID: sourceID}
		if name, ok := r.storedAttachmentPath(bad); ok {
			t.Fatalf("unsupported physical identity produced %q", name)
		}
	}
	// A physical name cannot borrow another metadata identity's canonical entry.
	other := userFileRecord{ID: "22222222-2222-4222-8222-222222222222", FileType: "media", FileName: "sample.jpg", Status: "active"}
	name, err := shadowfs.ExportAttachmentPath(other.ID, other.FileType, other.FileName, other.Status)
	if err != nil {
		t.Fatal(err)
	}
	rec.FileType = "media"
	rec.FileName = "other.jpg"
	rec.StoragePath = sourceID + "/" + strings.TrimPrefix(name, "files/")
	src := attachmentTestSource(t, "zip", map[string][]byte{name: []byte("other identity")}, nil, sourceID)
	r, err := newAttachmentResolver(src, map[string]userFileRecord{rec.ID: rec, other.ID: other})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if rc, _, err := r.Open(rec); err == nil {
		rc.Close()
		t.Fatal("physical alias borrowed a canonical identity")
	}
}

func TestAttachmentResolverRequiresUniqueRegularSingleManifest(t *testing.T) {
	for _, kind := range []string{"zip", "artifact_zip"} {
		for _, mode := range []fs.FileMode{0o600, fs.ModeSymlink | 0o777} {
			entries := []attachmentZIPEntry{{"manifest.json", `{"failed_files":["activity/sample.fit"]}`, mode}, {"data/user_files.json", `[]`, 0o600}}
			if mode.IsRegular() {
				entries = append(entries, attachmentZIPEntry{"manifest.json", `{}`, 0o600})
			}
			src := attachmentSourceWithZIP(t, kind, attachmentTestZIP(t, entries), false)
			if _, err := newAttachmentResolver(src, nil); err == nil {
				t.Fatal("ambiguous or nonregular manifest accepted")
			}
		}
	}
}
