package database

import (
	"slices"
	"testing"
)

// Deleting equipment, a part or a service keeps every document except the
// photos of the deleted subject, which are returned as file candidates.
func TestDeletingSubjectsKeepsAccountDocuments(t *testing.T) {
	db, user := gearTestDB(t)
	ctx := t.Context()
	scalar := func(sql string, args ...any) string {
		t.Helper()
		var out string
		if err := db.Pool.QueryRow(ctx, sql, args...).Scan(&out); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return out
	}
	gear := scalar(`INSERT INTO gear(user_id,name,type,scope) VALUES($1,'Touring','bike','bike') RETURNING id`, user)
	chain := scalar(`INSERT INTO gear_components(gear_id,name,type) VALUES($1,'Chain','chain') RETURNING id`, gear)
	tyre := scalar(`INSERT INTO gear_components(gear_id,name,type) VALUES($1,'Tyre','tire') RETURNING id`, gear)
	service := scalar(`INSERT INTO gear_service_events(component_id) VALUES($1) RETURNING id`, tyre)
	file := func(name string) string {
		return scalar(`INSERT INTO user_files(user_id,file_type,storage_backend,storage_path,content_type,file_name,size_bytes)
 VALUES($1,'gear_document','local',$2,'image/jpeg',$2,1) RETURNING id`, user, name+"-"+user[:8])
	}
	type doc struct{ id, file string }
	attach := func(column, subject, docType string) doc {
		f := file(docType + "-" + subject)
		return doc{scalar(`INSERT INTO gear_documents(user_id,`+column+`,doc_type,original_filename,content_type,file_size_bytes,file_id)
 VALUES($1,$2,$3,'a.jpg','image/jpeg',1,$4) RETURNING id`, user, subject, docType, f), f}
	}
	tyreInvoice, tyrePhoto := attach("component_id", tyre, "invoice"), attach("component_id", tyre, "photo")
	gearReceipt, gearPhoto := attach("gear_id", gear, "receipt"), attach("gear_id", gear, "photo")
	chainInvoice, chainPhoto := attach("component_id", chain, "invoice"), attach("component_id", chain, "photo")
	serviceManual, servicePhoto := attach("service_event_id", service, "manual"), attach("service_event_id", service, "photo")
	exists := func(d doc) bool {
		return scalar(`SELECT EXISTS(SELECT FROM gear_documents WHERE id=$1)::text`, d.id) == "true"
	}

	files, err := db.DeleteServiceEvent(ctx, user, service)
	if err != nil || !slices.Equal(files, []string{servicePhoto.file}) {
		t.Fatalf("delete service: %v %v", files, err)
	}
	if exists(servicePhoto) || !exists(serviceManual) || scalar(`SELECT coalesce(component_id::text,'') FROM gear_documents WHERE id=$1`, serviceManual.id) != tyre {
		t.Fatal("service documents: photo must go, manual must stay with the part")
	}
	if files, err = db.DeleteComponent(ctx, user, chain); err != nil || !slices.Equal(files, []string{chainPhoto.file}) {
		t.Fatalf("delete part: %v %v", files, err)
	}
	if exists(chainPhoto) || !exists(chainInvoice) {
		t.Fatal("part documents: photo must go, invoice must stay")
	}
	if files, err = db.DeleteGear(ctx, user, gear); err != nil || !slices.Equal(files, []string{gearPhoto.file, tyrePhoto.file}) {
		t.Fatalf("delete gear: %v %v", files, err)
	}
	if exists(gearPhoto) || exists(tyrePhoto) || !exists(gearReceipt) || !exists(tyreInvoice) {
		t.Fatal("gear documents: photos must go, receipts must stay")
	}
	// Nothing shows a part without gear here, and the inventory could not be
	// downgraded any more.
	if n := scalar(`SELECT count(*)::text FROM gear_components WHERE user_id=$1`, user); n != "0" {
		t.Fatalf("%s parts left without their gear", n)
	}
	if n := scalar(`SELECT count(*)::text FROM gear_documents WHERE id=ANY($1::uuid[]) AND gear_id IS NULL AND component_id IS NULL AND service_event_id IS NULL`,
		[]string{gearReceipt.id, chainInvoice.id, tyreInvoice.id}); n != "3" {
		t.Fatalf("kept documents still linked: %s", n)
	}
	if _, err := db.DeleteGear(ctx, user, gear); err != ErrGearNotFound {
		t.Fatalf("delete twice: %v", err)
	}
}
