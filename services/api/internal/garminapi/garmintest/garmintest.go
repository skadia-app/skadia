// Package garmintest is a stand-in for Garmin's server in tests.
package garmintest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/garminapi"
)

// Server answers for several Garmin accounts. The zero value knows none.
type Server struct {
	mu       sync.Mutex
	accounts map[string]account
	refuse   func(http.ResponseWriter, *http.Request) bool
	requests int
}

type account struct {
	token      string
	activities []garminapi.Activity
}

// Activity is an entry of the list. local and gmt are like 2026-05-01 08:00:00.
func Activity(id, owner int64, sport, local, gmt string, elapsed float64) garminapi.Activity {
	return garminapi.Activity{
		ActivityID: &id, OwnerID: &owner, ActivityName: "Synthetic " + strconv.FormatInt(id, 10), ActivityType: &garminapi.ActivityType{TypeKey: sport},
		StartTimeLocal: local, StartTimeGMT: gmt, ElapsedDuration: &elapsed,
	}
}

// Set makes a key valid and gives its account these activities.
func (s *Server) Set(key string, activities ...garminapi.Activity) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.accounts == nil {
		s.accounts = map[string]account{}
	}
	s.accounts[key] = account{token: "token-of-" + key, activities: activities}
}

// Refuse asks answer first, which reports whether it answered. nil ends that.
func (s *Server) Refuse(answer func(http.ResponseWriter, *http.Request) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refuse = answer
}

// Requests counts all requests so far.
func (s *Server) Requests() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requests
}

// Client starts the server for the time of the test.
func (s *Server) Client(t testing.TB) *garminapi.Client {
	t.Helper()
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	return garminapi.At(server.URL, http.DefaultTransport)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests++
	refuse := s.refuse
	s.mu.Unlock()
	if refuse != nil && refuse(w, r) {
		return
	}
	scheme, secret, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	s.mu.Lock()
	account, known := s.accounts[strings.TrimPrefix(secret, "token-of-")]
	s.mu.Unlock()
	switch path := r.URL.Path; {
	case !known:
		w.WriteHeader(http.StatusUnauthorized)
	case scheme == "ApiKey" && r.Method == http.MethodPost && path == "/personalapitoken-service/personal-api/personal-api-key/token":
		_, _ = w.Write([]byte(account.token))
	case scheme == "Bearer" && path == "/activitylist-service/activities/search/activities":
		_ = json.NewEncoder(w).Encode(page(account.activities, r))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func page(activities []garminapi.Activity, r *http.Request) []garminapi.Activity {
	from := r.FormValue("startDate")
	list := slices.DeleteFunc(slices.Clone(activities), func(a garminapi.Activity) bool { return a.StartTimeLocal < from })
	slices.SortStableFunc(list, func(a, b garminapi.Activity) int { return strings.Compare(b.StartTimeLocal, a.StartTimeLocal) })
	start, _ := strconv.Atoi(r.FormValue("start"))
	limit, _ := strconv.Atoi(r.FormValue("limit"))
	start = min(start, len(list))
	return append([]garminapi.Activity{}, list[start:min(start+limit, len(list))]...)
}
