package importer

import (
	"cmp"
	"context"
	"fmt"
	"image"
	"image/color"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/photofile/exiftest"
)

// photoAt returns a photo taken the given time after questionTime. Photos with
// different numbers look different.
func (q *photoTest) photoAt(number int, after time.Duration, place *[2]float64) []byte {
	q.Helper()
	return q.photoWith(number, exiftest.Tags{
		Original: questionTime.Add(after).Format("2006:01:02 15:04:05"), OriginalOffset: "+00:00", Place: place,
	})
}

func (q *photoTest) photoWith(number int, tags exiftest.Tags) []byte {
	q.Helper()
	const size, squares = 64, 8
	random := rand.New(rand.NewPCG(uint64(number), 0))
	var shades [squares][squares]color.Gray
	for i := range shades {
		for j := range shades[i] {
			shades[i][j].Y = uint8(random.UintN(256))
		}
	}
	img := image.NewGray(image.Rect(0, 0, size, size))
	for x := range size {
		for y := range size {
			img.SetGray(x, y, shades[x*squares/size][y*squares/size])
		}
	}
	return exiftest.JPEG(q, encodeJPEGImage(q.T, img, 90), tags)
}

// testTour is an activity, from and to in minutes from questionTime.
type testTour struct {
	from, to int
	zone     string
	track    *[2]float64 // where it was all the time
	until    int         // the last minute with a point, if not to
	virtual  bool
	indoor   bool
	noEnd    bool // only the duration is stored
	parent   string
	sport    string
}

func (q *photoTest) tour(tour testTour) string {
	q.Helper()
	id := uuid.NewString()
	at := func(minute int) time.Time { return questionTime.Add(time.Duration(minute) * time.Minute) }
	if tour.sport == "" {
		tour.sport = "cycling"
	}
	q.exec(`INSERT INTO activities (id, user_id, parent_id, sport_type, title, started_at, ended_at, timezone, has_gps, is_virtual, is_indoor)
		VALUES ($1, $2, NULLIF($3, '')::uuid, $4, 'Synthetic tour', $5, $6, NULLIF($7, ''), $8, $9, $10)`,
		id, q.user, tour.parent, tour.sport, at(tour.from), at(tour.to), tour.zone, tour.track != nil, tour.virtual, tour.indoor)
	if tour.noEnd {
		q.exec(`UPDATE activities SET ended_at = NULL, elapsed_time_s = $2 WHERE id = $1`, id, 60*(tour.to-tour.from))
	}
	if tour.track != nil {
		var points []model.StreamPoint
		for minute := tour.from; minute <= cmp.Or(tour.until, tour.to); minute++ {
			points = append(points, model.StreamPoint{Time: at(minute), Lat: &tour.track[0], Lng: &tour.track[1]})
		}
		if err := (&database.DB{Pool: q.fixture}).ReplaceStreams(q.Context(), id, points); err != nil {
			q.Fatal(err)
		}
	}
	return id
}

func (q *photoTest) exec(sql string, args ...any) {
	q.Helper()
	if _, err := q.fixture.Exec(q.Context(), sql, args...); err != nil {
		q.Fatalf("%s: %v", sql, err)
	}
}

// group makes the recordings one tour, which the first one stands for.
func (q *photoTest) group(activities ...string) {
	q.Helper()
	q.exec(`WITH grp AS (
			INSERT INTO recording_groups (id, user_id, primary_activity_id, primary_choice) VALUES ($1, $2, $3, 'user') RETURNING id
		) INSERT INTO recording_group_members (group_id, activity_id) SELECT grp.id, m.id FROM grp, unnest($4::uuid[]) m(id)`,
		uuid.NewString(), q.user, activities[0], activities)
}

func (q *photoTest) merge(result string, sources ...string) {
	q.Helper()
	for i, source := range sources {
		q.exec(`INSERT INTO activity_fusion_memberships (merged_id, source_id, field_key, user_id) VALUES ($1, $2, $3, $4)`,
			result, source, []string{"gps", "hr"}[i], q.user)
	}
}

// outcome delivers the photo and returns the name of the activity that got it,
// or "?" and the names of the suggestions. Activities are named A, B, C and so on.
func (q *photoTest) outcome(photo []byte, uploaded bool, activities []string) string {
	q.Helper()
	result, err := q.deliver(photo, uploaded)
	if err != nil {
		q.Fatal(err)
	}
	var names []string
	for i, id := range activities {
		names = append(names, id, string(rune('A'+i)))
	}
	named := strings.NewReplacer(append(names, `"`, "", ",", "", "[", "", "]", "")...)
	if result.Status != "queued" && result.Status != "matched" {
		q.Fatalf("photo = %+v", result) // It would say nothing about the tour.
	}
	if result.Status == "queued" {
		return named.Replace(q.text(`SELECT concat_ws(' ', '?', metadata->>'candidate_ids') FROM import_queue WHERE id = $1`, result.QueueEntryID))
	}
	return named.Replace(q.text(photoActivitySQL+` ORDER BY created_at DESC LIMIT 1`, q.user))
}

// bothWays runs the test as an import and as an upload, which have the same rules.
func bothWays(t *testing.T, name string, test func(q *photoTest, uploaded bool)) {
	t.Helper()
	for way, uploaded := range map[string]bool{"import": false, "upload": true} {
		t.Run(strings.TrimPrefix(name+"/"+way, "/"), func(t *testing.T) { test(newPhotoTest(t, 0), uploaded) })
	}
}

// Case 1: the next start is closer than the start of the tour that runs.
func TestPhotoDuringATourShortlyBeforeTheNextOne(t *testing.T) {
	bothWays(t, "", func(q *photoTest, uploaded bool) {
		first, second := q.activity(0), q.activity(time.Hour)
		result := q.want(q.photoAt(1, 50*time.Minute, nil), uploaded, "matched")
		if result.ActivityID != first {
			q.Errorf("photo on %s, want the first tour %s, not the second %s", result.ActivityID, first, second)
		}
	})
}

// Cases 2, 3, 6, 7, 13 and 14.
func TestPhotoGoesToTheTourOfItsTimeAndPlace(t *testing.T) {
	here, metresAway, threeKm, farAway := &[2]float64{45, 20}, &[2]float64{45.001, 20}, &[2]float64{45.027, 20}, &[2]float64{47.7, 20}
	for _, tc := range []struct {
		name  string
		tours []testTour
		taken int
		place *[2]float64
		want  string
	}{
		{"shortly before the start", []testTour{{from: 0, to: 60}}, -3, nil, "A"},
		{"12 minutes after the end", []testTour{{from: 0, to: 60}}, 72, nil, "? A"},
		{"45 minutes after the end", []testTour{{from: 0, to: 60}}, 105, nil, "?"},
		{"between two", []testTour{{from: 0, to: 60}, {from: 67, to: 120}}, 63, nil, "? A B"},
		{"between two, near the first", []testTour{{from: 0, to: 60, track: here}, {from: 67, to: 120, track: threeKm}}, 63, metresAway, "A"},
		{"between two, near the second", []testTour{{from: 0, to: 60, track: threeKm}, {from: 67, to: 120, track: here}}, 63, metresAway, "B"},
		{"ride within a hike", []testTour{{from: 0, to: 480}, {from: 120, to: 180}}, 150, nil, "? A B"},
		{"two nearly equal ones and one further away", []testTour{
			{from: 0, to: 100, track: here}, {from: 0, to: 104, track: metresAway}, {from: 30, to: 90, track: threeKm},
		}, 50, here, "B"},
		{"far away", []testTour{{from: 0, to: 60, track: here}}, 30, farAway, "? A"},
		{"far away, near one that is over", []testTour{{from: 0, to: 60, track: here}, {from: -60, to: 27, track: farAway}}, 30, farAway, "? B A"},
		{"far away, another one without a track", []testTour{{from: 0, to: 60, track: here}, {from: 10, to: 60}}, 30, farAway, "? A B"},
		{"at home on a virtual ride", []testTour{{from: 0, to: 60, track: here, virtual: true}}, 30, farAway, "A"},
		{"far away on an indoor ride", []testTour{{from: 0, to: 60, track: here, indoor: true}}, 30, farAway, "A"},
		{"far away, 10 minutes after the last point", []testTour{{from: 0, to: 60, track: here, until: 20}}, 30, farAway, "? A"},
		{"far away, 11 minutes after the last point", []testTour{{from: 0, to: 60, track: here, until: 19}}, 30, farAway, "A"},
		{"only the duration is stored", []testTour{{from: 0, to: 60, noEnd: true}}, 50, nil, "A"},
	} {
		bothWays(t, tc.name, func(q *photoTest, uploaded bool) {
			var activities []string
			for _, tour := range tc.tours {
				activities = append(activities, q.tour(tour))
			}
			if got := q.outcome(q.photoAt(1, time.Duration(tc.taken)*time.Minute, tc.place), uploaded, activities); got != tc.want {
				q.Errorf("photo: %s, want %s", got, tc.want)
			}
		})
	}
}

// Case 4: the devices of a group are one tour. The time without an offset is
// read where the main recording was.
func TestPhotoOfAGroupGoesToItsMainRecording(t *testing.T) {
	bothWays(t, "", func(q *photoTest, uploaded bool) {
		second, main := q.tour(testTour{from: 0, to: 90, zone: "UTC"}), q.tour(testTour{from: 0, to: 60, zone: "Asia/Tokyo"})
		q.group(main, second)
		for number, minute := range []int{30, 80} {
			at := questionTime.Add(time.Duration(minute) * time.Minute)
			photo := q.photoWith(number, exiftest.Tags{Original: clockReading(at, "Asia/Tokyo")})
			if got := q.outcome(photo, uploaded, []string{main, second}); got != "A" {
				q.Errorf("minute %d: %s, want the main recording", minute, got)
			}
			q.wantTime(at)
		}
	})
}

// The track of any device of a group tells where the user was.
func TestPhotoIsComparedWithAllTracksOfAGroup(t *testing.T) {
	bothWays(t, "", func(q *photoTest, uploaded bool) {
		main, second := q.tour(testTour{from: 0, to: 60}), q.tour(testTour{from: 0, to: 60, track: &[2]float64{45, 20}})
		q.group(main, second)
		if got := q.outcome(q.photoAt(1, 30*time.Minute, &[2]float64{47.7, 20}), uploaded, []string{main, second}); got != "? A" {
			q.Errorf("photo from far away: %s, want a question", got)
		}
	})
}

// A source such as a service can know a place that the file does not state.
func TestPhotoIsComparedWithThePlaceOfItsSource(t *testing.T) {
	q := newPhotoTest(t, 0)
	q.tour(testTour{from: 0, to: 60, track: &[2]float64{47.7, 20}})
	near := q.tour(testTour{from: 20, to: 120, track: &[2]float64{45, 20}})
	result, err := q.svc.ProcessOrphanPhoto(q.ctx, q.user, q.photoAt(1, 30*time.Minute, nil),
		PhotoMetadata{OriginalFilename: "synthetic.jpg", ContentType: "image/jpeg", Lat: new(45.001), Lng: new(20.0)})
	if err != nil || result.Status != "matched" || result.ActivityID != near {
		t.Errorf("photo = %+v, %v, want it on %s", result, err, near)
	}
}

// The activity the service lists the photo for was deleted. Nothing is asked,
// even if two others were on.
func TestPhotoOfADeletedActivityIsLeftOutBetweenTours(t *testing.T) {
	q := newPhotoTest(t, 0)
	q.tour(testTour{from: 0, to: 480})
	q.tour(testTour{from: 0, to: 60})
	result, err := q.svc.ProcessOrphanPhotoWithOptions(q.ctx, q.user, q.photoAt(1, 30*time.Minute, nil),
		PhotoMetadata{OriginalFilename: "synthetic.jpg", ContentType: "image/jpeg"}, PhotoProcessOptions{LeaveOut: true})
	if err != nil || result.Status != "left_out" {
		t.Errorf("photo = %+v, %v, want it left out", result, err)
	}
	q.check("left out", 0, 0, 0, 0, 0)
}

// A photo uploaded to one device of a group is read like one the user assigns to
// it, also when it comes again for another activity.
func TestPhotoOfADeviceIsReadInTheZoneOfItsGroup(t *testing.T) {
	q := newPhotoTest(t, 0)
	main, second, other := q.tour(testTour{from: 0, to: 60, zone: "Asia/Tokyo"}), q.tour(testTour{from: 0, to: 60}), q.tour(testTour{from: 6000, to: 6060})
	q.group(main, second)
	at := questionTime.Add(30 * time.Minute)
	photo := q.photoWith(1, exiftest.Tags{Original: clockReading(at, "Asia/Tokyo")})
	for _, tc := range []struct{ step, target string }{{"uploaded", second}, {"uploaded again", second}, {"uploaded to another activity", other}} {
		if result, err := q.attach(photo, tc.target); err != nil || result.ActivityID != second {
			q.Fatalf("%s = %+v, %v, want the photo on %s", tc.step, result, err, second)
		}
		q.wantTime(at)
		q.exec(`UPDATE activity_photos SET taken_at = NULL WHERE user_id = $1`, q.user)
	}
}

// wantTime compares the time stored with the newest photo.
func (q *photoTest) wantTime(want time.Time) {
	q.Helper()
	var got time.Time
	if err := q.fixture.QueryRow(q.Context(), `SELECT COALESCE(taken_at, 'epoch') FROM activity_photos WHERE user_id = $1 ORDER BY created_at DESC LIMIT 1`, q.user).Scan(&got); err != nil {
		q.Fatal(err)
	}
	if !got.Equal(want) {
		q.Errorf("photo taken at %v, want %v", got.UTC(), want)
	}
}

// Case 5: two recordings that are nearly equal, but in no group.
func TestPhotosOfNearlyEqualToursStayTogether(t *testing.T) {
	for _, tc := range []struct {
		name        string
		first, last int // when the first recording ends, and the second one
		has         int // minute of a photo that the first one has, if any
		taken       []int
		want        string
	}{
		{"no photos", 100, 104, 0, []int{50, 103, 20}, "B"},
		{"photos on the shorter one", 100, 104, 10, []int{50, 103}, "A"},
		{"photos on one that ended long before", 560, 600, 10, []int{595, 300}, "A"},
	} {
		bothWays(t, tc.name, func(q *photoTest, uploaded bool) {
			activities := []string{q.tour(testTour{from: 0, to: tc.first}), q.tour(testTour{from: 0, to: tc.last})}
			if tc.has > 0 {
				if _, err := q.attach(q.photoAt(9, time.Duration(tc.has)*time.Minute, nil), activities[0]); err != nil {
					q.Fatal(err)
				}
			}
			for i, minute := range tc.taken {
				if got := q.outcome(q.photoAt(i, time.Duration(minute)*time.Minute, nil), uploaded, activities); got != tc.want {
					q.Errorf("minute %d: %s, want %s", minute, got, tc.want)
				}
			}
		})
	}
}

// The second recording does not know its time zone, so that of the account
// would count. The photo was found by the time of the first one.
func TestPhotoKeepsTheTimeThatFoundIt(t *testing.T) {
	const minute = 30
	for name, prepare := range map[string]func(q *photoTest) (first, second, holder string){
		"photos on the second": func(q *photoTest) (string, string, string) {
			first, second := q.tour(testTour{from: 0, to: 100, zone: "Asia/Tokyo"}), q.tour(testTour{from: 0, to: 96})
			if _, err := q.attach(q.photoAt(9, 10*time.Minute, nil), second); err != nil {
				q.Fatal(err)
			}
			return first, second, second
		},
		"second more complete": func(q *photoTest) (string, string, string) {
			first, second := q.tour(testTour{from: 0, to: 100, zone: "Asia/Tokyo"}), q.tour(testTour{from: 0, to: 104})
			return first, second, second
		},
		"second with legs": func(q *photoTest) (string, string, string) {
			first, second := q.tour(testTour{from: 0, to: 100, zone: "Asia/Tokyo"}), q.tour(testTour{from: 0, to: 104, sport: "multisport"})
			leg := q.tour(testTour{from: 0, to: 40, sport: "swimming", parent: second})
			q.tour(testTour{from: 41, to: 104, parent: second})
			return first, second, leg
		},
	} {
		bothWays(t, name, func(q *photoTest, uploaded bool) {
			first, second, holder := prepare(q)
			at := questionTime.Add(minute * time.Minute)
			photo := q.photoWith(1, exiftest.Tags{Original: clockReading(at, "Asia/Tokyo")})
			if got := q.outcome(photo, uploaded, []string{first, second, holder}); got != map[bool]string{true: "B", false: "C"}[holder == second] {
				q.Errorf("photo: %s, want it on the second recording", got)
			}
			q.wantTime(at)
		})
	}
}

// Case 8.
func TestPhotoOfAMultisportActivityGoesToItsLeg(t *testing.T) {
	bothWays(t, "", func(q *photoTest, uploaded bool) {
		whole := q.tour(testTour{from: 0, to: 120, sport: "multisport"})
		activities := []string{
			whole, q.tour(testTour{from: 0, to: 30, sport: "swimming", parent: whole}), q.tour(testTour{from: 40, to: 120, parent: whole}),
		}
		for i, tc := range []struct {
			minute int
			want   string
		}{{20, "B"}, {34, "B"}, {35, "B"}, {36, "C"}, {100, "C"}, {123, "C"}, {130, "? A"}} {
			if got := q.outcome(q.photoAt(i, time.Duration(tc.minute)*time.Minute, nil), uploaded, activities); got != tc.want {
				q.Errorf("minute %d: %s, want %s", tc.minute, got, tc.want)
			}
		}
		// The user can also choose the whole.
		question := q.text(`SELECT id FROM import_queue WHERE user_id = $1 AND status = 'pending'`, q.user)
		if result, err := q.svc.ResolveQueuedPhoto(q.ctx, q.user, question, whole); err != nil || result.ActivityID != whole {
			q.Errorf("answer = %+v, %v, want the photo on %s", result, err, whole)
		}
	})
}

// Case 9.
func TestPhotoOfAMergedActivityIsNeverHidden(t *testing.T) {
	bothWays(t, "result", func(q *photoTest, uploaded bool) {
		result, source, other := q.tour(testTour{from: 0, to: 60}), q.tour(testTour{from: 0, to: 60}), q.tour(testTour{from: 0, to: 70})
		q.merge(result, source, other)
		for number, minute := range []int{30, 62} {
			if got := q.outcome(q.photoAt(number, time.Duration(minute)*time.Minute, nil), uploaded, []string{result, source, other}); got != "A" {
				q.Errorf("minute %d: %s, want the result", minute, got)
			}
		}
	})
	bothWays(t, "source as the main recording", func(q *photoTest, uploaded bool) {
		result, source := q.tour(testTour{from: 0, to: 60}), q.tour(testTour{from: 0, to: 60})
		q.merge(result, source)
		q.group(source, result)
		if got := q.outcome(q.photoAt(1, 30*time.Minute, nil), uploaded, []string{result, source}); got != "B" {
			q.Errorf("photo: %s, want the source", got)
		}
	})
}

// Cases 10 to 12: the photo does not state its offset from UTC.
func TestPhotoTimeIsReadInTheZoneOfTheTour(t *testing.T) {
	minute := func(at time.Time) int { return int(at.Sub(questionTime) / time.Minute) }
	span := func(from, to time.Time, zone string) testTour {
		return testTour{from: minute(from), to: minute(to), zone: zone}
	}
	for i := range 2 {
		bothWays(t, fmt.Sprintf("answer %d of two in different zones", i+1), func(q *photoTest, uploaded bool) {
			// It was 18:00 in Tokyo and, 13 hours later, in New York.
			at := []time.Time{questionTime, questionTime.Add(13 * time.Hour)}
			activities := []string{q.tour(testTour{from: -60, to: -10, zone: "Asia/Tokyo"}), q.tour(testTour{from: 13*60 + 11, to: 14 * 60, zone: "America/New_York"})}
			photo := q.photoWith(1, exiftest.Tags{Original: clockReading(at[0], "Asia/Tokyo")})
			if got := q.outcome(photo, uploaded, activities); got != "? A B" {
				q.Fatalf("photo: %s, want a question with both", got)
			}
			q.answerWith(activities[i])
			q.wantTime(at[i])
		})
	}

	bothWays(t, "answer with the second device of a group", func(q *photoTest, uploaded bool) {
		main, second := q.tour(testTour{from: 0, to: 60, zone: "Asia/Tokyo"}), q.tour(testTour{from: 0, to: 60, zone: "UTC"})
		q.group(main, second)
		at := questionTime.Add(72 * time.Minute)
		if got := q.outcome(q.photoWith(1, exiftest.Tags{Original: clockReading(at, "Asia/Tokyo")}), uploaded, []string{main, second}); got != "? A" {
			q.Fatalf("photo: %s, want a question", got)
		}
		q.answerWith(second)
		q.wantTime(at)
	})

	// Clocks in Berlin showed 2:30 twice.
	first := time.Date(2031, 10, 26, 0, 30, 0, 0, time.UTC)
	second := first.Add(time.Hour)
	photo := func(q *photoTest) []byte {
		return q.photoWith(1, exiftest.Tags{Original: clockReading(second, "Europe/Berlin")})
	}
	bothWays(t, "answer about the second of two equal hours", func(q *photoTest, uploaded bool) {
		tour := q.tour(span(first.Add(25*time.Minute), second.Add(-12*time.Minute), "Europe/Berlin"))
		if got := q.outcome(photo(q), uploaded, []string{tour}); got != "? A" {
			q.Fatalf("photo: %s, want a question", got)
		}
		q.answerWith(tour)
		q.wantTime(second)
	})
	bothWays(t, "during the second of two equal hours", func(q *photoTest, uploaded bool) {
		tour := q.tour(span(first.Add(3*time.Minute), second.Add(time.Hour), "Europe/Berlin"))
		if got := q.outcome(photo(q), uploaded, []string{tour}); got != "A" {
			q.Fatalf("photo: %s, want it on the tour", got)
		}
		q.wantTime(second)
	})
}

// answerWith answers the only open question.
func (q *photoTest) answerWith(activity string) {
	q.Helper()
	question := q.text(`SELECT id FROM import_queue WHERE user_id = $1 AND status = 'pending'`, q.user)
	if result, err := q.svc.ResolveQueuedPhoto(q.ctx, q.user, question, activity); err != nil || result.ActivityID != activity {
		q.Fatalf("answer = %+v, %v, want the photo on %s", result, err, activity)
	}
}

// Case 15.
func TestPhotoIgnoresToursOfAnotherAccount(t *testing.T) {
	here := &[2]float64{45, 20}
	bothWays(t, "", func(q *photoTest, uploaded bool) {
		other := q.as(insertImporterPhotoTestUser(q.T, q.fixture))
		theirs := other.tour(testTour{from: 0, to: 100, track: here})
		if _, err := other.attach(other.photoAt(9, 10*time.Minute, here), theirs); err != nil {
			q.Fatal(err)
		}
		if got := q.outcome(q.photoAt(1, 30*time.Minute, here), uploaded, []string{theirs}); got != "?" {
			q.Errorf("photo without a tour: %s, want a question without suggestions", got)
		}
		mine := q.tour(testTour{from: 0, to: 98})
		if got := q.outcome(q.photoAt(2, 30*time.Minute, here), uploaded, []string{theirs, mine}); got != "B" {
			q.Errorf("photo of my tour: %s", got)
		}
		if got := q.outcome(q.photoAt(3, 110*time.Minute, here), uploaded, []string{theirs, mine}); got != "? B" {
			q.Errorf("photo after both tours: %s, want mine as the only suggestion", got)
		}
		tours, err := q.svc.DB.PhotoToursOf(q.ctx, q.user, []string{theirs, mine})
		if err != nil || len(tours) != 1 || tours[mine].Main.ID != mine {
			q.Errorf("tours = %+v, %v, want only mine", tours, err)
		}
		if _, err := q.svc.ResolveQueuedPhoto(context.WithoutCancel(q.ctx), q.user, q.text(`SELECT id FROM import_queue WHERE user_id = $1 AND status = 'pending' LIMIT 1`, q.user), theirs); err == nil {
			q.Error("photo answered with the tour of another account")
		}
	})
}
