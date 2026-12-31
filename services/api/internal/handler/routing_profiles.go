package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// brouterCache caches the result of the BRouter profiles directory scan.
var (
	brouterCacheMu    sync.Mutex
	brouterCacheTime  time.Time
	brouterCacheItems []profileListItem
)

const brouterCacheTTL = 30 * time.Second

// profileListItem is one entry in the HandleListProfiles response.
type profileListItem struct {
	ID              *string               `json:"id"`
	Name            string                `json:"name"`
	Engine          string                `json:"engine"`
	BaseProfile     string                `json:"base_profile"`
	SportTypes      []string              `json:"sport_types"`
	Predicates      []sport.Predicate     `json:"predicates"`
	ModifierFilters sport.ModifierFilters `json:"modifier_filters"`
	Source          string                `json:"source"`
	Config          *json.RawMessage      `json:"config"`
	Editable        bool                  `json:"editable"`
}

func profileListItemFromDBProfile(dp database.RoutingProfile, userID string) profileListItem {
	id := dp.ID
	editable := dp.Source == routing.SourceUser && dp.UserID != nil && *dp.UserID == userID
	var configMsg *json.RawMessage
	if len(dp.Config) > 0 {
		msg := json.RawMessage(dp.Config)
		configMsg = &msg
	}
	preds := dp.Predicates
	if len(preds) == 0 {
		var err error
		preds, err = sport.PredicatesFromSportTypes(dp.SportTypes)
		if err != nil {
			preds = []sport.Predicate{}
		}
	}
	sportTypes := sport.SportTypesFromPredicates(preds)
	return profileListItem{
		ID:              &id,
		Name:            dp.Name,
		Engine:          "badrouter",
		BaseProfile:     dp.BaseProfile,
		SportTypes:      sportTypes,
		Predicates:      preds,
		ModifierFilters: dp.ModifierFilters,
		Source:          dp.Source,
		Config:          configMsg,
		Editable:        editable,
	}
}

func profileListItemFromBRouterProfile(name string, preds []sport.Predicate) profileListItem {
	if err := sport.ValidatePredicates(preds, true); err != nil {
		preds = []sport.Predicate{}
	}
	return profileListItem{
		ID:              nil,
		Name:            name,
		Engine:          "brouter",
		BaseProfile:     name,
		SportTypes:      sport.SportTypesFromPredicates(preds),
		Predicates:      preds,
		ModifierFilters: sport.ModifierFilters{},
		Source:          routing.SourceFilesystem,
		Config:          nil,
		Editable:        false,
	}
}

func normalizeProfileStorageFields(predicates *[]sport.Predicate, modifierFilters *sport.ModifierFilters, sportTypes []string) ([]sport.Predicate, sport.ModifierFilters, []string, error) {
	var preds []sport.Predicate
	var err error
	if predicates != nil {
		preds, err = sport.NormalizePredicates(*predicates)
	} else {
		preds, err = sport.PredicatesFromSportTypes(sportTypes)
	}
	if err != nil {
		return nil, sport.ModifierFilters{}, nil, err
	}
	if err := sport.ValidatePredicates(preds, false); err != nil {
		return nil, sport.ModifierFilters{}, nil, err
	}
	filters := sport.ModifierFilters{}
	if modifierFilters != nil {
		filters = *modifierFilters
	}
	return preds, filters, sport.SportTypesFromPredicates(preds), nil
}

func validateLegacySportTypesForProfile(sportTypes []string) ([]sport.Predicate, error) {
	preds, err := sport.PredicatesFromSportTypes(sportTypes)
	if err != nil {
		return nil, err
	}
	if err := sport.ValidatePredicates(preds, false); err != nil {
		return nil, err
	}
	return preds, nil
}

func brouterProfilePredicates(name string) []sport.Predicate {
	switch name {
	case "trekking":
		return routing.DefaultPredicates("trekking")
	case "fastbike":
		return routing.DefaultPredicates("road")
	case "mtb":
		return routing.DefaultPredicates("mtb")
	case "gravel":
		return routing.DefaultPredicates("gravel")
	case "hiking-mountain":
		return []sport.Predicate{{Sport: "hiking"}, {Sport: "mountaineering"}}
	default:
		return []sport.Predicate{}
	}
}

func isVisibleBRouterProfile(name string) bool {
	if _, ok := legacyBRouterProfileAliases[name]; ok {
		return false
	}
	switch name {
	case "all", "softaccess":
		return false
	default:
		return isSafeBRouterProfileName(name)
	}
}

// HandleListProfiles returns the combined list of system, user/filesystem, and BRouter profiles.
// GET /routing/profiles
func (h *Handler) HandleListProfiles(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	var profiles []profileListItem

	if h.featureUnavailableReasonWithContext(r.Context(), capabilities.KeyBadRouter) == "" {
		// 1. All BadRouter profiles from DB (system, filesystem, user)
		dbProfiles, err := h.DB.ListRoutingProfiles(r.Context(), userID)
		if err != nil {
			slog.Error("HandleListProfiles: ListRoutingProfiles failed", "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to list profiles", r.URL.Path)
			return
		}
		for _, dp := range dbProfiles {
			profiles = append(profiles, profileListItemFromDBProfile(dp, userID))
		}
	}

	// 2. BRouter profiles from filesystem (cached with TTL to avoid per-request Glob).
	brouterCacheMu.Lock()
	if time.Since(brouterCacheTime) < brouterCacheTTL && brouterCacheItems != nil {
		cached := brouterCacheItems
		brouterCacheMu.Unlock()
		profiles = append(profiles, cached...)
	} else {
		brouterCacheMu.Unlock()
		brouterDir := h.Config.BRouterProfilesDir
		matches, _ := filepath.Glob(filepath.Join(brouterDir, "*.brf"))
		var items []profileListItem
		for _, path := range matches {
			base := strings.TrimSuffix(filepath.Base(path), ".brf")
			if !isVisibleBRouterProfile(base) {
				continue
			}
			items = append(items, profileListItemFromBRouterProfile(base, brouterProfilePredicates(base)))
		}
		brouterCacheMu.Lock()
		brouterCacheItems = items
		brouterCacheTime = time.Now()
		brouterCacheMu.Unlock()
		profiles = append(profiles, items...)
	}

	if profiles == nil {
		profiles = []profileListItem{}
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{"profiles": profiles})
}

// createProfileRequest is the request body for POST /routing/profiles.
type createProfileRequest struct {
	Name            string                 `json:"name"`
	BaseProfile     string                 `json:"base_profile"`
	SportTypes      []string               `json:"sport_types"`
	Predicates      *[]sport.Predicate     `json:"predicates,omitempty"`
	ModifierFilters *sport.ModifierFilters `json:"modifier_filters,omitempty"`
	Config          routing.ProfileConfig  `json:"config"`
}

// HandleCreateProfile creates a new user-owned routing profile.
// POST /routing/profiles
func (h *Handler) HandleCreateProfile(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if !h.requireFeature(w, r, capabilities.KeyBadRouter) {
		return
	}

	req, ok := httputil.DecodeJSON[createProfileRequest](w, r)
	if !ok {
		return
	}

	if strings.TrimSpace(req.Name) == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "name is required", r.URL.Path)
		return
	}
	if strings.TrimSpace(req.BaseProfile) == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "base_profile is required", r.URL.Path)
		return
	}
	if !slices.Contains(routing.ValidProfileNames, req.BaseProfile) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "unknown base_profile", r.URL.Path)
		return
	}
	preds, modifierFilters, canonicalSportTypes, err := normalizeProfileStorageFields(req.Predicates, req.ModifierFilters, req.SportTypes)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return
	}
	req.Config.Predicates = preds
	req.Config.ModifierFilters = modifierFilters
	req.Config.SportTypes = canonicalSportTypes

	if err := routing.ValidateFullProfile(req.Config, canonicalSportTypes); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return
	}

	configJSON, err := json.Marshal(req.Config)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to serialize config", r.URL.Path)
		return
	}

	profile, err := h.DB.CreateRoutingProfile(r.Context(), userID, req.Name, req.BaseProfile, preds, modifierFilters, configJSON)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			httputil.WriteError(w, http.StatusConflict, "Conflict", "profile name already exists", r.URL.Path)
			return
		}
		slog.Error("HandleCreateProfile: CreateRoutingProfile failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to create profile", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusCreated, profileListItemFromDBProfile(*profile, userID))
}

// updateProfileRequest is the request body for PUT /routing/profiles/{id}.
type updateProfileRequest struct {
	Name            string                 `json:"name"`
	SportTypes      []string               `json:"sport_types"`
	Predicates      *[]sport.Predicate     `json:"predicates,omitempty"`
	ModifierFilters *sport.ModifierFilters `json:"modifier_filters,omitempty"`
	Config          routing.ProfileConfig  `json:"config"`
}

// HandleUpdateProfile updates an existing user-owned routing profile.
// PUT /routing/profiles/{id}
func (h *Handler) HandleUpdateProfile(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if !h.requireFeature(w, r, capabilities.KeyBadRouter) {
		return
	}
	id := chi.URLParam(r, "id")

	// Ownership check
	existing, err := h.DB.GetRoutingProfile(r.Context(), id)
	if err != nil {
		slog.Error("HandleUpdateProfile: GetRoutingProfile failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to fetch profile", r.URL.Path)
		return
	}
	if existing == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "profile not found", r.URL.Path)
		return
	}
	if existing.UserID == nil || *existing.UserID != userID {
		httputil.WriteError(w, http.StatusForbidden, "Forbidden", "you do not own this profile", r.URL.Path)
		return
	}

	req, ok := httputil.DecodeJSON[updateProfileRequest](w, r)
	if !ok {
		return
	}

	if strings.TrimSpace(req.Name) == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "name is required", r.URL.Path)
		return
	}
	preds, modifierFilters, canonicalSportTypes, err := normalizeProfileStorageFields(req.Predicates, req.ModifierFilters, req.SportTypes)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return
	}
	req.Config.Predicates = preds
	req.Config.ModifierFilters = modifierFilters
	req.Config.SportTypes = canonicalSportTypes

	if err := routing.ValidateFullProfile(req.Config, canonicalSportTypes); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
		return
	}

	configJSON, err := json.Marshal(req.Config)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to serialize config", r.URL.Path)
		return
	}

	updated, err := h.DB.UpdateRoutingProfile(r.Context(), id, req.Name, preds, modifierFilters, configJSON)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			httputil.WriteError(w, http.StatusConflict, "Conflict", "profile name already exists", r.URL.Path)
			return
		}
		slog.Error("HandleUpdateProfile: UpdateRoutingProfile failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to update profile", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, profileListItemFromDBProfile(*updated, userID))
}

// HandleDeleteProfile deletes a user-owned routing profile.
// DELETE /routing/profiles/{id}
func (h *Handler) HandleDeleteProfile(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if !h.requireFeature(w, r, capabilities.KeyBadRouter) {
		return
	}
	id := chi.URLParam(r, "id")

	if err := h.DB.DeleteRoutingProfile(r.Context(), id, userID); err != nil {
		if strings.Contains(err.Error(), "not found") {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "profile not found or not owned by user", r.URL.Path)
			return
		}
		slog.Error("HandleDeleteProfile: DeleteRoutingProfile failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to delete profile", r.URL.Path)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// HandleImportProfiles imports one or more profiles from a multipart form with .json files.
// POST /routing/profiles/import
func (h *Handler) HandleImportProfiles(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if !h.requireFeature(w, r, capabilities.KeyBadRouter) {
		return
	}

	if err := r.ParseMultipartForm(32 << 20); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "failed to parse multipart form", r.URL.Path)
		return
	}

	files := r.MultipartForm.File["files"]
	if len(files) == 0 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "no files provided", r.URL.Path)
		return
	}
	if len(files) > 50 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request",
			"too many files (max 50)", r.URL.Path)
		return
	}

	type importResult struct {
		Name    string `json:"name"`
		Success bool   `json:"success"`
		Error   string `json:"error,omitempty"`
	}
	var results []importResult

	for _, fh := range files {
		if !strings.HasSuffix(strings.ToLower(fh.Filename), ".json") {
			results = append(results, importResult{Name: fh.Filename, Success: false, Error: "only .json files are supported"})
			continue
		}

		f, err := fh.Open()
		if err != nil {
			results = append(results, importResult{Name: fh.Filename, Success: false, Error: "failed to open file"})
			continue
		}
		data, err := io.ReadAll(io.LimitReader(f, 1<<20))
		f.Close()
		if err != nil {
			results = append(results, importResult{Name: fh.Filename, Success: false, Error: "failed to read file"})
			continue
		}

		var cfg routing.ProfileConfig
		if err := json.Unmarshal(data, &cfg); err != nil {
			results = append(results, importResult{Name: fh.Filename, Success: false, Error: fmt.Sprintf("invalid JSON: %v", err)})
			continue
		}

		// Backward compat: old wrapper format had nested "config" object
		if cfg.Profile == "" {
			var wrapper struct {
				Name            string                 `json:"name"`
				BaseProfile     string                 `json:"base_profile"`
				SportTypes      []string               `json:"sport_types"`
				Predicates      *[]sport.Predicate     `json:"predicates"`
				ModifierFilters *sport.ModifierFilters `json:"modifier_filters"`
				Config          routing.ProfileConfig  `json:"config"`
			}
			if err := json.Unmarshal(data, &wrapper); err == nil && wrapper.BaseProfile != "" {
				cfg = wrapper.Config
				cfg.Profile = wrapper.BaseProfile
				if cfg.Name == "" {
					cfg.Name = wrapper.Name
				}
				if len(cfg.SportTypes) == 0 {
					cfg.SportTypes = wrapper.SportTypes
				}
				if wrapper.Predicates != nil {
					cfg.Predicates = *wrapper.Predicates
				}
				if wrapper.ModifierFilters != nil {
					cfg.ModifierFilters = *wrapper.ModifierFilters
				}
			}
		}

		if cfg.Profile == "" {
			results = append(results, importResult{Name: fh.Filename, Success: false, Error: "profile field is required"})
			continue
		}

		// Name fallback
		if cfg.Name == "" {
			cfg.Name = strings.TrimSuffix(fh.Filename, ".json")
		}

		inputPredicates := &cfg.Predicates
		if len(cfg.Predicates) == 0 {
			inputPredicates = nil
		}
		sportTypes := cfg.SportTypes
		if len(sportTypes) == 0 && inputPredicates == nil {
			defaultPredicates := routing.DefaultPredicates(cfg.Profile)
			inputPredicates = &defaultPredicates
		}
		preds, modifierFilters, canonicalSportTypes, err := normalizeProfileStorageFields(inputPredicates, &cfg.ModifierFilters, sportTypes)
		if err != nil {
			results = append(results, importResult{Name: cfg.Name, Success: false, Error: err.Error()})
			continue
		}
		cfg.Predicates = preds
		cfg.ModifierFilters = modifierFilters
		cfg.SportTypes = canonicalSportTypes
		if err := routing.ValidateFullProfile(cfg, canonicalSportTypes); err != nil {
			results = append(results, importResult{Name: cfg.Name, Success: false, Error: err.Error()})
			continue
		}

		configJSON, err := json.Marshal(cfg)
		if err != nil {
			results = append(results, importResult{Name: cfg.Name, Success: false, Error: "failed to serialize config"})
			continue
		}

		_, err = h.DB.CreateRoutingProfile(r.Context(), userID, cfg.Name, cfg.Profile, preds, modifierFilters, configJSON)
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				results = append(results, importResult{Name: cfg.Name, Success: false, Error: "profile name already exists"})
				continue
			}
			results = append(results, importResult{Name: cfg.Name, Success: false, Error: "failed to create profile"})
			continue
		}

		results = append(results, importResult{Name: cfg.Name, Success: true})
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{"results": results})
}

// HandleExportProfile exports a single routing profile as a JSON download.
// GET /routing/profiles/{id}/export
func (h *Handler) HandleExportProfile(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if !h.requireFeature(w, r, capabilities.KeyBadRouter) {
		return
	}
	id := chi.URLParam(r, "id")

	profile, err := h.DB.GetRoutingProfile(r.Context(), id)
	if err != nil {
		slog.Error("HandleExportProfile: GetRoutingProfile failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to fetch profile", r.URL.Path)
		return
	}
	if profile == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "profile not found", r.URL.Path)
		return
	}
	// Only allow export of own profiles or filesystem/system profiles (not other users' profiles)
	if profile.UserID != nil && *profile.UserID != userID {
		httputil.WriteError(w, http.StatusForbidden, "Forbidden", "you do not own this profile", r.URL.Path)
		return
	}

	var exportConfig routing.ProfileConfig
	if len(profile.Config) > 0 {
		if err := json.Unmarshal(profile.Config, &exportConfig); err != nil {
			slog.Warn("HandleExportProfile: unmarshal config failed", "id", id, "error", err)
		}
	}

	// Merge with base defaults so export is always complete
	if exportConfig.Profile != "" {
		if base, err := routing.BuiltinProfile(exportConfig.Profile); err == nil {
			exportConfig = routing.MergeProfile(base, exportConfig)
		}
	}

	// Set metadata from DB record
	exportConfig.Name = profile.Name
	exportPredicates := profile.Predicates
	if len(exportPredicates) == 0 {
		exportPredicates, _ = sport.PredicatesFromSportTypes(profile.SportTypes)
	}
	exportConfig.Predicates = exportPredicates
	exportConfig.ModifierFilters = profile.ModifierFilters
	exportConfig.SportTypes = sport.SportTypesFromPredicates(exportPredicates)

	data, err := json.MarshalIndent(exportConfig, "", "  ")
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to serialize profile", r.URL.Path)
		return
	}

	filename := profile.Name + ".json"
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", attachmentDisposition(filename))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// Codes of the BRouter profile routes.
const (
	// brouterProfileProtected refuses deleting a profile the segment build
	// reads (details: name, build_profiles); replacing it stays possible.
	brouterProfileProtected = "build_profile_protected"
	// brouterNoticeSegmentsOutdated is the upload's notice when it changed a
	// profile the segment build reads: every segment built here now counts
	// as outdated and is built again by the next run that rebuilds outdated
	// cells.
	brouterNoticeSegmentsOutdated = "built_segments_outdated"
)

// HandleUploadBrouterProfile uploads a .brf profile file to the BRouter profiles directory.
// Replacing a profile the segment build reads (geodata.SegmentBuildProfile)
// with other content answers with notice built_segments_outdated.
// POST /admin/routing/brouter-profiles
func (h *Handler) HandleUploadBrouterProfile(w http.ResponseWriter, r *http.Request) {
	if !h.requireFeatureConfigured(w, r, capabilities.KeyBRouterSegmentBuild) {
		return
	}
	if err := r.ParseMultipartForm(4 << 20); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "failed to parse multipart form", r.URL.Path)
		return
	}

	file, fh, err := r.FormFile("file")
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "file field required", r.URL.Path)
		return
	}
	defer file.Close()

	if !strings.HasSuffix(strings.ToLower(fh.Filename), ".brf") {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "only .brf files are supported", r.URL.Path)
		return
	}

	// Sanitise filename — reject path traversal
	base := filepath.Base(fh.Filename)
	if base == "." || base == "/" || strings.ContainsAny(base, "/\\") {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid filename", r.URL.Path)
		return
	}
	profileName := strings.TrimSuffix(base, filepath.Ext(base))
	if !isSafeBRouterProfileName(profileName) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid profile name", r.URL.Path)
		return
	}

	brouterDir := h.Config.BRouterProfilesDir
	if err := os.MkdirAll(brouterDir, 0o755); err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to create profiles directory", r.URL.Path)
		return
	}

	data, err := io.ReadAll(io.LimitReader(file, 4<<20))
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to read file", r.URL.Path)
		return
	}

	dest := filepath.Join(brouterDir, base)
	buildProfile := geodata.SegmentBuildProfile(profileName)
	changed := true
	if buildProfile {
		if old, err := os.ReadFile(dest); err == nil && bytes.Equal(old, data) {
			changed = false
		}
	}
	if err := os.WriteFile(dest, data, 0o644); err != nil {
		slog.Error("HandleUploadBrouterProfile: write failed", "dest", dest, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to write profile file", r.URL.Path)
		return
	}

	slog.Info("BRouter profile uploaded", "filename", base, "bytes", len(data))
	resp := map[string]any{"name": profileName, "filename": base, "build_profile": buildProfile}
	if buildProfile && changed {
		resp["notice"] = brouterNoticeSegmentsOutdated
	}
	httputil.WriteJSON(w, http.StatusCreated, resp)
}

// HandleDeleteBrouterProfile deletes a .brf profile file from the BRouter profiles directory.
// A profile the segment build reads is refused with 409
// build_profile_protected: without it no segment can be built, and the
// segment mode can switch to build at any time.
// DELETE /admin/routing/brouter-profiles/{name}
func (h *Handler) HandleDeleteBrouterProfile(w http.ResponseWriter, r *http.Request) {
	if !h.requireFeatureConfigured(w, r, capabilities.KeyBRouterSegmentBuild) {
		return
	}
	name := chi.URLParam(r, "name")

	// Reject path traversal
	if name == "" || strings.ContainsAny(name, "/\\") || name == "." || name == ".." {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid profile name", r.URL.Path)
		return
	}
	if geodata.SegmentBuildProfile(name) {
		httputil.WriteMachineError(w, http.StatusConflict, brouterProfileProtected,
			"the segment build reads this profile; it can be replaced but not deleted",
			map[string]any{"name": name, "build_profiles": geodata.SegmentBuildProfiles()})
		return
	}

	brouterDir := h.Config.BRouterProfilesDir
	root, err := os.OpenRoot(brouterDir)
	if err != nil {
		if os.IsNotExist(err) {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "BRouter profile not found", r.URL.Path)
			return
		}
		slog.Error("HandleDeleteBrouterProfile: open profiles dir failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to delete profile file", r.URL.Path)
		return
	}
	defer root.Close()

	filename := name + ".brf"
	if err := root.Remove(filename); err != nil {
		if os.IsNotExist(err) {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "BRouter profile not found", r.URL.Path)
			return
		}
		slog.Error("HandleDeleteBrouterProfile: remove failed", "filename", filename, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Server Error", "failed to delete profile file", r.URL.Path)
		return
	}

	slog.Info("BRouter profile deleted", "name", name)
	w.WriteHeader(http.StatusNoContent)
}

// SeedProfiles scans dir for *.json profile files and upserts them into the
// database as global profiles with the given source (SourceSystem or SourceFilesystem).
// Missing dir or no files is a no-op (returns 0, nil).
func SeedProfiles(ctx context.Context, dir string, db *database.DB, source string) (int, error) {
	profiles, err := routing.LoadProfilesFromDir(dir)
	if err != nil {
		slog.Warn("SeedProfiles: some files failed to load", "dir", dir, "error", err)
	}
	if len(profiles) == 0 {
		return 0, nil
	}

	count := 0
	for name, cfg := range profiles {
		if err := routing.ValidateBuiltinCompleteness(cfg); err != nil {
			slog.Warn("SeedProfiles: incomplete", "name", name, "error", err)
			continue
		}

		configBytes, err := json.Marshal(cfg)
		if err != nil {
			slog.Warn("SeedProfiles: marshal failed", "name", name, "error", err)
			continue
		}

		if _, err := db.UpsertGlobalProfile(ctx, cfg.Name, cfg.Profile, cfg.Predicates, cfg.ModifierFilters, configBytes, source); err != nil {
			slog.Warn("SeedProfiles: upsert failed", "name", name, "error", err)
			continue
		}

		count++
	}

	return count, nil
}
