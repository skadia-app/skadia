package handler

import (
	"errors"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

func TestParseWorkshopQueryKind(t *testing.T) {
	q, err := parseWorkshopQuery("kind=part&limit=200&search=tyre")
	if err != nil || q.Kind != "part" || q.Limit != 200 || q.Search != "tyre" {
		t.Fatalf("kind=part: %+v %v", q, err)
	}
	q, err = parseWorkshopQuery("view=inventory")
	if err != nil || q.Kind != "" {
		t.Fatalf("omitted kind: %+v %v", q, err)
	}
	// The value is validated with the other enumerations of the selection;
	// a repeated parameter is rejected while parsing.
	if _, err = parseWorkshopQuery("kind=gear&kind=part"); !errors.Is(err, database.ErrWorkshopInvalid) {
		t.Fatalf("repeated kind: %v", err)
	}
}

func TestParseWorkshopQueryOrder(t *testing.T) {
	q, err := parseWorkshopQuery("section=operations&order=desc&limit=5")
	if err != nil || q.Order != "desc" || q.Section != "operations" || q.Limit != 5 {
		t.Fatalf("order=desc: %+v %v", q, err)
	}
	if _, err = parseWorkshopQuery("order=desc&order=asc"); !errors.Is(err, database.ErrWorkshopInvalid) {
		t.Fatalf("repeated order: %v", err)
	}
}

func TestParseWorkshopQueryTypeGroup(t *testing.T) {
	q, err := parseWorkshopQuery("typeGroup=bike.tire&kind=part")
	if err != nil || q.TypeGroup != "bike.tire" || q.Kind != "part" {
		t.Fatalf("typeGroup: %+v %v", q, err)
	}
	if _, err = parseWorkshopQuery("typeGroup=bike.tire&typeGroup=bike.chain"); !errors.Is(err, database.ErrWorkshopInvalid) {
		t.Fatalf("repeated typeGroup: %v", err)
	}
}
