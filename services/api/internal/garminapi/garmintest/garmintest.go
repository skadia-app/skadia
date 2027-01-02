// Package garmintest is a stand-in for Garmin's server in tests.
package garmintest

import (
	"archive/zip"
	"bytes"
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
	files    map[int64][]byte
	loaded   []int64
	asked    []Asked
}

type account struct {
	token      string
	activities []garminapi.Activity
	health     Health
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
	s.accounts[key] = account{token: "token-of-" + key, activities: activities, health: s.accounts[key].health}
}

// SetFile has the server send this instead of an archive with a recording.
func (s *Server) SetFile(id int64, archive []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.files == nil {
		s.files = map[int64][]byte{}
	}
	s.files[id] = archive
}

// Loaded returns the activities whose files were asked for since the last call.
func (s *Server) Loaded() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	loaded := s.loaded
	s.loaded = nil
	return loaded
}

// Archive packs files with the given content, each under its name.
func Archive(files map[string]string) []byte {
	var packed bytes.Buffer
	archive := zip.NewWriter(&packed)
	for name, content := range files {
		if file, err := archive.Create(name); err == nil {
			_, _ = file.Write([]byte(content))
		}
	}
	_ = archive.Close()
	return packed.Bytes()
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
	id := FileID(r)
	if id != 0 {
		s.loaded = append(s.loaded, id)
	}
	asked := AskedFor(r)
	if asked.Kind != "" {
		s.asked = append(s.asked, asked)
	}
	s.mu.Unlock()
	if refuse != nil && refuse(w, r) {
		return
	}
	scheme, secret, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	s.mu.Lock()
	account, known := s.accounts[strings.TrimPrefix(secret, "token-of-")]
	s.mu.Unlock()
	listed := slices.IndexFunc(account.activities, func(a garminapi.Activity) bool { return *a.ActivityID == id })
	switch path := r.URL.Path; {
	case !known:
		w.WriteHeader(http.StatusUnauthorized)
	case scheme == "ApiKey" && r.Method == http.MethodPost && path == "/personalapitoken-service/personal-api/personal-api-key/token":
		_, _ = w.Write([]byte(account.token))
	case scheme == "Bearer" && path == "/activitylist-service/activities/search/activities":
		_ = json.NewEncoder(w).Encode(page(account.activities, r))
	case scheme == "Bearer" && listed >= 0:
		_, _ = w.Write(s.file(*account.activities[listed].ActivityID))
	case scheme == "Bearer" && asked.Kind != "":
		account.health.answer(w, asked)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// FileID returns the activity whose file a request asks for, 0 if none.
func FileID(r *http.Request) int64 {
	id, _ := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/download-service/files/activity/"), 10, 64)
	return id
}

func (s *Server) file(id int64) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if archive, ok := s.files[id]; ok {
		return archive
	}
	name := strconv.FormatInt(id, 10)
	return Archive(map[string]string{name + ".fit": "recording " + name})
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
