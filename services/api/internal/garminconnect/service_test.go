package garminconnect

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/garminapi"
	"github.com/skadia-app/skadia/services/api/internal/garminapi/garmintest"
)

func openSession(t *testing.T, server *garmintest.Server) *garminapi.Session {
	t.Helper()
	session, err := server.Client(t).Open(t.Context(), "key")
	if err != nil {
		t.Fatal(err)
	}
	return session
}

func TestReadList(t *testing.T) {
	var all []garminapi.Activity
	for i := range 2 * garminapi.MaxPage {
		all = append(all, entry(int64(i+1), i*86400))
	}
	for _, tc := range []struct {
		name           string
		since          time.Time
		want, requests int
	}{
		{"all, the last page full", time.Time{}, 400, 3},
		{"since a day", time.Date(2027, 5, 1, 0, 0, 0, 0, time.UTC), 35, 1},
		{"since the start of the day", time.Date(2026, 5, 2, 0, 0, 0, 0, time.UTC), 399, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := &garmintest.Server{}
			server.Set("key", all...)
			session := openSession(t, server)
			list, err := readList(t.Context(), session, tc.since)
			if err != nil || len(list) != tc.want || server.Requests()-1 != tc.requests {
				t.Fatalf("%d activities in %d requests (%v), want %d in %d", len(list), server.Requests()-1, err, tc.want, tc.requests)
			}
			if *list[0].ActivityID != 400 {
				t.Errorf("begins with %d, want the newest", *list[0].ActivityID)
			}
		})
	}
}

// A new recording moves the others back while the pages are read.
func TestReadList_MovingPages(t *testing.T) {
	var all []garminapi.Activity
	for i := range garminapi.MaxPage + 10 {
		all = append(all, entry(int64(i+1), i*86400))
	}
	server := &garmintest.Server{}
	server.Set("key", all...)
	session := openSession(t, server)
	server.Refuse(func(_ http.ResponseWriter, r *http.Request) bool {
		if r.FormValue("start") == "200" {
			server.Set("key", append(all, entry(1000, 1000*86400))...)
		}
		return false
	})
	list, err := readList(t.Context(), session, time.Time{})
	if err != nil || len(list) != len(all) {
		t.Errorf("%d activities (%v), want %d", len(list), err, len(all))
	}
}

func TestReadList_RepeatedPage(t *testing.T) {
	var all []garminapi.Activity
	for i := range garminapi.MaxPage {
		all = append(all, entry(int64(i+1), i))
	}
	server := &garmintest.Server{}
	server.Set("key", all...)
	session := openSession(t, server)
	server.Refuse(func(_ http.ResponseWriter, r *http.Request) bool {
		query := r.URL.Query()
		query.Set("start", "0")
		r.URL.RawQuery = query.Encode()
		return false
	})
	if _, err := readList(t.Context(), session, time.Time{}); !errors.Is(err, garminapi.ErrUnexpected) {
		t.Errorf("got %v", err)
	}
}
