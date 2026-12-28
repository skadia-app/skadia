package handler

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/geo"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
)

type coursePass struct {
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at"`
	DistanceM float64   `json:"distance_m"`
	Reversed  bool      `json:"reversed"`
}

type courseRide struct {
	database.CourseActivity
	Passes []coursePass `json:"passes"`
}

type coursePage struct {
	Activities []courseRide `json:"activities"`
	Next       string       `json:"next"`
}

func (h *Handler) SegmentCourseActivities(w http.ResponseWriter, r *http.Request) {
	deadline := time.Now().Add(3 * time.Second)
	user, id, _, ok := h.requireOwnedSegmentRequest(w, r, "only the owner can change a segment course", false)
	if !ok {
		return
	}
	ctx := r.Context()
	ep, wkb, err := h.DB.EditableCourse(ctx, id, user)
	if errors.Is(err, database.ErrSegmentNotFound) {
		httputil.WriteError(w, 404, "Not Found", "segment not found", r.URL.Path)
		return
	}
	if writeSegmentCourseError(w, r, err) || httputil.HandleDBErr(w, r, err, "segment not found") {
		return
	}
	geometry, err := geo.UnmarshalWKB(wkb)
	line, ok := geometry.(orb.LineString)
	if err != nil || !ok || len(line) < 2 {
		httputil.WriteError(w, 500, "Internal Error", "invalid course", r.URL.Path)
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(query["cursor"]) > 1 {
		httputil.WriteError(w, 400, "Bad Request", database.ErrCourseCursor.Error(), r.URL.Path)
		return
	}
	page, err := h.coursePage(ctx, user, query.Get("cursor"), ep, measurePassLine(line), deadline)
	if errors.Is(err, database.ErrCourseCursor) {
		httputil.WriteError(w, 400, "Bad Request", publicerr.Text(err), r.URL.Path)
		return
	}
	if ctx.Err() != nil || httputil.HandleDBErr(w, r, err, "activity not found") {
		return
	}
	httputil.WriteJSON(w, http.StatusOK, page)
}

const maxCourseCandidates = 60

func (h *Handler) coursePage(ctx context.Context, user, cursor string, ep database.SegmentEndpoints, line passLine, deadline time.Time) (coursePage, error) {
	candidates, err := h.DB.CourseCandidates(ctx, user, cursor, ep, maxCourseCandidates+1)
	if err != nil {
		return coursePage{}, err
	}
	return scanCoursePage(ctx, candidates, ep, line, deadline, func(ctx context.Context, id string) ([]database.GPSStreamPoint, error) {
		return h.DB.OwnedCoursePositions(ctx, user, id)
	})
}

func scanCoursePage(ctx context.Context, candidates []database.CourseActivity, ep database.SegmentEndpoints, line passLine, deadline time.Time, load func(context.Context, string) ([]database.GPSStreamPoint, error)) (coursePage, error) {
	page := coursePage{Activities: []courseRide{}}
	// A page must advance even if the first recording alone takes the budget.
	budget, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	for i, activity := range candidates {
		if err := ctx.Err(); err != nil {
			return page, err
		}
		if i > 0 && (len(page.Activities) == 20 || i == maxCourseCandidates || !time.Now().Before(deadline)) {
			page.Next = candidates[i-1].Cursor()
			break
		}
		loadCtx := budget
		if i == 0 {
			loadCtx = ctx
		}
		stream, err := load(loadCtx, activity.ID)
		if i > 0 && budget.Err() != nil && ctx.Err() == nil {
			// Retry an interrupted load on the next page.
			page.Next = candidates[i-1].Cursor()
			break
		}
		if errors.Is(err, database.ErrActivityNotFound) {
			continue
		}
		if err != nil {
			return page, err
		}
		passes := coursePasses(stream, ep, line)
		if len(passes) > 0 {
			page.Activities = append(page.Activities, courseRide{activity, passes})
		}
	}
	return page, nil
}
