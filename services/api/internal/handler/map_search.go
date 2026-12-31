package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httpcache"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// SearchMap rechecks a selected outing or passage using the complete search.
func (h *Handler) SearchMap(w http.ResponseWriter, r *http.Request) {
	httpcache.Set(w.Header(), httpcache.NoStore)
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxTrackPreviewBodyBytes))
	if _, large := errors.AsType[*http.MaxBytesError](err); large {
		httputil.WriteError(w, 413, "Request Entity Too Large", "request body exceeds 64 KiB limit", r.URL.Path)
		return
	}
	req := model.MapSearch{Limit: defaultTrackPreviewLimit}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err != nil || !json.Valid(data) || dec.Decode(&req) != nil || !mapFieldsValid(data, &req) {
		httputil.WriteError(w, 400, "Bad Request", "invalid map search", r.URL.Path)
		return
	}
	result, err := h.DB.SearchMap(r.Context(), userID, req)
	switch {
	case req.Mode == "passages" && errors.Is(r.Context().Err(), context.Canceled):
		return
	case errors.Is(err, database.ErrMapPassageLimit):
		httputil.WriteProblem(w, 422, "Unprocessable Entity", "passage search exceeded its memory budget", "map_passages_limit", r.URL.Path)
	case req.Mode == "passages" && errors.Is(err, context.DeadlineExceeded):
		httputil.WriteProblem(w, 504, "Gateway Timeout", "narrow the map filters", "map_passages_timeout", r.URL.Path)
	case errors.Is(err, database.ErrSegmentValidation):
		httputil.WriteError(w, 400, "Bad Request", "invalid map controls", r.URL.Path)
	case errors.Is(err, database.ErrMapArea):
		httputil.WriteError(w, 400, "Bad Request", "invalid search area", r.URL.Path)
	case errors.Is(err, database.ErrMapSearchChanged):
		httputil.WriteProblem(w, 409, "Conflict", "reload map search", "map_search_changed", r.URL.Path)
	case !httputil.HandleDBErr(w, r, err, "outing not found", "op", "map_search"):
		httputil.WriteJSON(w, 200, result)
	}
}

// Check the original keys as well as decoded values. Nulls, repeated keys
// and case aliases can silently drop or overwrite a filter.
func mapFieldsValid(data []byte, req *model.MapSearch) bool {
	var root map[string]bool
	d := json.NewDecoder(bytes.NewReader(data))
	var objects []map[string]bool
	for {
		tok, err := d.Token()
		if err != nil {
			return errors.Is(err, io.EOF) && validMapSearch(req, root)
		}
		switch tok {
		case nil:
			return false
		case json.Delim('{'):
			objects = append(objects, map[string]bool{})
			if len(objects) == 1 {
				root = objects[0]
			}
		case json.Delim('}'):
			objects = objects[:len(objects)-1]
		default:
			key, ok := tok.(string)
			if !ok || len(objects) == 0 || !bytes.HasPrefix(bytes.TrimLeft(data[d.InputOffset():], " \r\n\t"), []byte(":")) {
				continue
			}
			seen := objects[len(objects)-1]
			if seen[key] || !mapFieldKey.MatchString(key) {
				return false
			}
			seen[key] = true
		}
	}
}

func validMapSearch(q *model.MapSearch, fields map[string]bool) bool {
	if q.Limit < 1 || q.Limit > maxTrackPreviewLimit || q.Offset < 0 || !validMapFilters(q.Filters) {
		return false
	}
	if q.Offset > 0 && q.Revision == "" {
		return false
	}
	if q.Mode == "passages" {
		return validPassageSearch(q, fields)
	}
	if q.Mode != "area" || fields["controls"] || fields["direction"] || fields["sort"] || fields["order"] || fields["passage_id"] || fields["passage_revision"] {
		return false
	}
	if q.AnchorID != "" && (q.Offset != 0 || q.Revision != "" || q.OutingID != "") {
		return false
	}
	if q.OutingID != "" && (q.Offset != 0 || q.Revision != "") {
		return false
	}
	for _, id := range []*string{&q.AnchorID, &q.OutingID} {
		if *id == "" {
			continue
		}
		if !httputil.IsDatabaseUUID(*id) {
			return false
		}
		*id = uuid.MustParse(*id).String()
	}
	return true
}

func validPassageSearch(q *model.MapSearch, fields map[string]bool) bool {
	if fields["area"] ||
		q.Direction != "forward" && q.Direction != "reverse" ||
		q.Sort != "date" && q.Sort != "duration" && q.Sort != "distance" ||
		q.Order != "asc" && q.Order != "desc" {
		return false
	}
	if fields["passage_id"] || fields["passage_revision"] || fields["outing_id"] {
		return validPassageDetail(q, fields)
	}
	if fields["anchor_id"] {
		return mapDigest.MatchString(q.AnchorID) && !fields["offset"] && !fields["revision"]
	}
	return !fields["revision"] || mapDigest.MatchString(q.Revision)
}

func validPassageDetail(q *model.MapSearch, fields map[string]bool) bool {
	if !httputil.IsDatabaseUUID(q.OutingID) || !mapDigest.MatchString(q.PassageID) || !mapDigest.MatchString(q.PassageRevision) {
		return false
	}
	q.OutingID = uuid.MustParse(q.OutingID).String()
	return !fields["limit"] && !fields["offset"] && !fields["revision"] && !fields["anchor_id"]
}

var (
	mapFieldKey    = regexp.MustCompile(`^[a-z_]+$`)
	mapDigest      = regexp.MustCompile(`^[0-9a-f]{64}$`)
	mapSportKey    = regexp.MustCompile(`^[a-z0-9_]+(:[a-z0-9_]*)?$`)
	mapCountryCode = regexp.MustCompile(`^[a-zA-Z]{2}$`)
)

func validMapFilters(filters map[string]string) bool {
	for k, v := range filters {
		if !validMapFilter(k, v) {
			return false
		}
	}
	return filters["date_to"] == "" || filters["date_from"] <= filters["date_to"]
}

func validMapFilter(k, v string) bool {
	switch k {
	case "date_from", "date_to":
		date, err := time.Parse(time.DateOnly, v)
		return err == nil && date.Year() > 0
	case "is_electric", "is_commute":
		return v == "true" || v == "false"
	case "teleport_threshold_m":
		n, err := strconv.Atoi(v)
		return err == nil && n >= 100 && n <= 50000
	case "sport_type":
		return v == "" || mapListValid(v, mapSportKey.MatchString)
	case "sub_type":
		return !strings.Contains(v, ":") && mapListValid(v, mapSportKey.MatchString)
	case "country_codes":
		return mapListValid(v, mapCountryCode.MatchString)
	case "include_tags", "exclude_tags", "include_gear", "exclude_gear":
		return mapListValid(v, httputil.IsDatabaseUUID)
	}
	return false
}

func mapListValid(list string, valid func(string) bool) bool {
	for entry := range strings.SplitSeq(list, ",") {
		if !valid(entry) {
			return false
		}
	}
	return true
}
