package importutil

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// ErrFatalImport marks a module error that must abort the remaining import
// modules and fail the import job rather than completing with partial errors.
var ErrFatalImport = errors.New("fatal import error")

// FatalError wraps err with ErrFatalImport so ImportRegistry.RunModules aborts
// immediately and fails the enclosing import job.
func FatalError(err error) error {
	if err == nil {
		return nil
	}
	return fatalError{err}
}

type fatalError struct{ cause error }

func (e fatalError) Error() string     { return SafeErrorReason(e.cause) }
func (e fatalError) Unwrap() error     { return e.cause }
func (e fatalError) Is(err error) bool { return err == ErrFatalImport }

// DataImporter is the interface for a single import module.
type DataImporter[S any] interface {
	Name() string
	Description() string
	Priority() int // lower = runs first
	Detect(src S) (available bool, itemCount int, err error)
	Import(ctx context.Context, p ImportParams[S]) (*ImportResult, error)
}

// ImportParams bundles everything an importer needs.
type ImportParams[S any] struct {
	Source           S
	UserID           string
	DB               *database.DB
	ShadowFS         shadowfs.ShadowFS // nil when not configured
	ImportService    *importer.Service
	JobID            string
	OnProgress       func(current, total int, msg string)
	OnModuleComplete func(completed, total int, moduleName string)
	Options          importer.ImportOptions

	// SkipRecordingProfile applies only when a detected profile was deselected.
	SkipRecordingProfile bool
}

// KindCounter is implemented by modules that import several kinds of items.
type KindCounter[S any] interface {
	// CountKinds counts the items of the source per kind.
	CountKinds(src S) []KindCount
}

// KindCount is the number of items of one kind in a source.
type KindCount struct {
	Kind  string `json:"kind"`
	Found int    `json:"found"`
}

// ImportResult summarises the outcome of a single module run.
type ImportResult struct {
	Imported int
	Updated  int
	Skipped  int
	// Open counts the items the account has to decide on.
	Open int
	// Errors are diagnostics in the vocabulary of importdiag: an item without
	// its name or content, and a known reason. Fail records them together with
	// what the account is told.
	Errors []string
	// Failures counts the errors by reason.
	Failures []ReviewNote
	// Review names what the account has to check.
	Review []ReviewNote
	// Kinds splits the counts if the module imports several kinds of items.
	Kinds []KindResult
}

// ActivitySaveFailure distinguishes the original file from the activity
// entry. An error after saving is reported separately as FailedProcessing.
func ActivitySaveFailure(err error) string {
	if importer.OriginalStorageError(err) != nil {
		return FailedFileNotStored
	}
	return FailedEntryNotSaved
}

// ReportActivity records a successful single-file import in the activity
// counts and the import history. An enrichment can complete without adding
// an activity.
func (r *ImportResult) ReportActivity(ctx context.Context, tracker *database.ImportTracker, a *importer.ActivityResult, warning error) {
	if a.Status == "skipped" {
		r.Skipped++
		tracker.Skipped(ctx, "duplicate", &a.ActivityID)
		return
	}
	tracker.CompletedWithWarning(ctx, a.ActivityID, warning)
	switch {
	case a.RecordingReplaced:
		r.Updated++
	case a.ResumeStorage || a.Status == "created":
		r.Imported++
	default:
		r.Skipped++
	}
}

// SkipDeleted records a recording that is left out because its activity was
// deleted, and reports whether err says so. name returns what identifies it.
func (r *ImportResult) SkipDeleted(ctx context.Context, tracker *database.ImportTracker, err error, name func() string) bool {
	reason := ReviewDeleted
	switch {
	case errors.Is(err, importer.ErrLegsKept):
		reason = ReviewLegsKept
	case !errors.Is(err, importer.ErrDeletedRecording):
		return false
	}
	r.LeaveOut(ctx, tracker, reason, name())
	return true
}

// LeaveOut records an item that is left out because of what the account
// deleted, for one of the Review reasons. name identifies it.
func (r *ImportResult) LeaveOut(ctx context.Context, tracker *database.ImportTracker, reason, name string) {
	r.Skipped++
	skipped := "deleted"
	if reason == ReviewSharedDeleted {
		skipped = reason
	}
	tracker.Skipped(ctx, skipped, nil)
	AddReview(&r.Review, reason, name)
}

// CountReplacedLegs runs once per file, even if several source rows
// describe it. An older recording stored unsplit has just one activity.
func (r *ImportResult) CountReplacedLegs(m *importer.MultisportResult) {
	if m.RecordingReplaced {
		r.Updated += max(1, len(m.Children))
	}
}

// ReportMultisport counts activities for a source with one entry per file.
// The history keeps its one entry for the whole recording.
func (r *ImportResult) ReportMultisport(ctx context.Context, tracker *database.ImportTracker, m *importer.MultisportResult) {
	if m.Status == "skipped" {
		r.Skipped += max(1, len(m.DeletedLegs))
		tracker.Skipped(ctx, "duplicate", &m.ParentID)
		return
	}
	tracker.Completed(ctx, m.ParentID)
	r.Skipped += len(m.DeletedLegs)
	if m.RecordingReplaced {
		r.CountReplacedLegs(m)
		return
	}
	for _, child := range m.Children {
		if child.Status == "created" {
			r.Imported++
		} else {
			r.Skipped++
		}
	}
}

// KindResult counts the items of one kind by what became of them.
type KindResult struct {
	Kind    string `json:"kind"`
	Created int    `json:"created"`
	Updated int    `json:"updated"`
	Skipped int    `json:"skipped"`
	Open    int    `json:"open"`
	Failed  int    `json:"failed"`
	// Failures splits Failed by reason.
	Failures []ReviewNote `json:"failures,omitempty"`
	Review   []ReviewNote `json:"review,omitempty"`
}

// Fail records an error with its diagnostic and, by one of the Failed reasons,
// for the account. name is the file or item it concerns; it is shown to the
// account only and must not be part of the diagnostic.
func (r *ImportResult) Fail(reason, name, diagnostic string) {
	r.Errors = append(r.Errors, diagnostic)
	addNote(&r.Failures, reason, name, 1)
}

// Fail counts items of the kind that failed for the same reason. The caller
// adds the diagnostic to the result.
func (k *KindResult) Fail(items int, reason, name string) {
	k.Failed += items
	addNote(&k.Failures, reason, name, items)
}

// AddKind adds the counts of one kind to the result.
func (r *ImportResult) AddKind(k KindResult) {
	r.Imported += k.Created
	r.Updated += k.Updated
	r.Skipped += k.Skipped
	r.Open += k.Open
	r.Kinds = append(r.Kinds, k)
}

// Reasons why an account has to check imported items.
const (
	ReviewGearMatch     = "gear_match"          // several records or a converted one match the gear
	ReviewGearType      = "gear_type"           // the gear type is unknown, the gear was created as "other"
	ReviewPurchaseDate  = "purchase_date"       // the purchase date is unreadable and was left out
	ReviewPartGear      = "part_gear"           // the part names gear that is unknown or not unique
	ReviewPartType      = "part_type"           // the part type is unknown
	ReviewPartPlace     = "part_place"          // the export does not say when the part was mounted
	ReviewActivityGear  = "activity_gear"       // the gear of the activity is unknown or not unique
	ReviewNewActivity   = "new_activity_gear"   // the gear of a new activity is proposed
	ReviewKnownActivity = "known_activity_gear" // the gear of an activity that was already there is proposed
	ReviewInactiveGear  = "inactive_gear"       // the gear was stored or retired at the time of the activity
	ReviewSimilar       = "similar"             // a new item resembles one that no item of the export stands for
	ReviewRouteSport    = "route_sport"         // the sport of the route is unknown
	ReviewEditsKept     = "edits_kept"          // the activity is trimmed or split, so another recording did not replace its own
	ReviewNotTrimmed    = "not_trimmed"         // the period the service lists does not fit the recording, which was stored as a whole
	ReviewSameRecording = "shared_recording"    // the activity shares its recording with one just created and was not created itself
	ReviewDeleted       = "deleted"             // the activity was deleted in Skadia and not created again
	ReviewRouteDeleted  = "route_deleted"       // the route was deleted in Skadia and not created again
	ReviewSharedDeleted = "recording_deleted"   // the activity belongs to a recording whose other activity was deleted, and was not created
	ReviewMediaDeleted  = "media_deleted"       // the photo or video belongs to a deleted activity and fits no other one
	ReviewLegsKept      = "legs_kept"           // the multisport activity was deleted but not its legs, so it was not created again
	ReviewIDTaken       = "id_taken"            // another activity already has the ID the service gave this one
	ReviewProfileFTP    = "profile_ftp"         // the FTP of the profile was kept and may not be that for cycling
)

// Reasons why items were not imported.
const (
	FailedFileDownload   = "file_download_failed"  // a file could not be downloaded
	FailedFileUnreadable = "file_unreadable"       // a file of the export cannot be read
	FailedFileNotStored  = "file_not_stored"       // the original file could not be stored
	FailedEntryInvalid   = "entry_invalid"         // the entry holds an unreadable value
	FailedEntryNotSaved  = "entry_not_saved"       // the entry could not be saved
	FailedProcessing     = "processing_incomplete" // the entry was saved, its evaluation failed
	FailedModule         = "module_aborted"        // the module ended early
)

// maxReviewNames limits the names a note lists; Count holds the full number.
const maxReviewNames = 20

// ReviewNote names the items to check for one reason.
type ReviewNote struct {
	Reason string   `json:"reason"`
	Count  int      `json:"count"`
	Names  []string `json:"names"`
}

// AddReview adds an item to the note of its reason. A name several items
// share is listed once.
func AddReview(notes *[]ReviewNote, reason, name string) {
	addNote(notes, reason, name, 1)
}

// mailAddress matches an e-mail address inside the name of an exported file,
// where the export separates it from the rest by an underscore.
var mailAddress = regexp.MustCompile(`[^\s/@]+@[^\s/@_]+\.[^\s/@_.]{2,}_?`)

// addNote leaves out e-mail addresses. Some exports put that of the account in
// front of every file name, and results are shown in screenshots and reports.
func addNote(notes *[]ReviewNote, reason, name string, count int) {
	name = mailAddress.ReplaceAllString(name, "")
	i := slices.IndexFunc(*notes, func(n ReviewNote) bool { return n.Reason == reason })
	if i < 0 {
		i = len(*notes)
		*notes = append(*notes, ReviewNote{Reason: reason, Names: []string{}})
	}
	n := &(*notes)[i]
	n.Count += count
	if name != "" && len(n.Names) < maxReviewNames && !slices.Contains(n.Names, name) {
		n.Names = append(n.Names, name)
	}
}

// DetectedModule is returned by ImportRegistry.Detect.
type DetectedModule struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Available   bool   `json:"available"`
	ItemCount   int    `json:"item_count"`
	// Unreadable says that a part of the module's data cannot be read, so
	// ItemCount may be too low.
	Unreadable bool `json:"unreadable,omitempty"`
	// Kinds splits the count if the module imports several kinds of items.
	Kinds []KindCount `json:"kinds,omitempty"`
}

// ImportRegistry holds all registered importers and dispatches them.
type ImportRegistry[S any] struct {
	importers []DataImporter[S]
}

// NewRegistry creates an empty registry.
func NewRegistry[S any]() *ImportRegistry[S] { return &ImportRegistry[S]{} }

// Register adds an importer and keeps the list sorted by Priority.
func (r *ImportRegistry[S]) Register(imp DataImporter[S]) {
	r.importers = append(r.importers, imp)
	slices.SortFunc(r.importers, func(a, b DataImporter[S]) int {
		return a.Priority() - b.Priority()
	})
}

// detect probes one importer. A module that cannot be checked completely is
// offered as well, so that the account learns about it instead of finding
// nothing.
func detect[S any](imp DataImporter[S], src S) (available bool, count int, err error) {
	available, count, err = imp.Detect(src)
	if err != nil {
		slog.Warn("import: module cannot be checked completely", "module", importdiag.Module(imp.Name()), "reason", LogReason(err))
	}
	return available || err != nil, count, err
}

// Detect probes all importers against the given source.
func (r *ImportRegistry[S]) Detect(src S) []DetectedModule {
	var modules []DetectedModule
	for _, imp := range r.importers {
		available, count, err := detect(imp, src)
		module := DetectedModule{
			Name:        imp.Name(),
			Description: imp.Description(),
			Available:   available,
			ItemCount:   count,
			Unreadable:  err != nil,
		}
		if counter, ok := imp.(KindCounter[S]); ok && available {
			module.Kinds = counter.CountKinds(src)
		}
		modules = append(modules, module)
	}
	return modules
}

// RunReport is the outcome of an import run.
type RunReport struct {
	// Kinds lists the counts of every kind of item the run handled.
	Kinds []KindResult
	// Errors are the diagnostics of all modules.
	Errors []string
}

// Failed reports whether the run met errors and achieved nothing else.
func (r RunReport) Failed() bool {
	return len(r.Errors) > 0 && !slices.ContainsFunc(r.Kinds, func(k KindResult) bool {
		return k.Created+k.Updated+k.Skipped+k.Open > 0
	})
}

// AddModule includes the counts and any failure of one import module.
func (r *RunReport) AddModule(module string, result *ImportResult, err error) {
	if result == nil {
		result = &ImportResult{}
	}
	kinds := result.Kinds
	if len(kinds) == 0 {
		kinds = []KindResult{{Kind: module, Created: result.Imported, Updated: result.Updated, Skipped: result.Skipped,
			Open: result.Open, Failed: len(result.Errors), Failures: result.Failures, Review: result.Review}}
	}
	for _, e := range result.Errors {
		r.Errors = append(r.Errors, importdiag.ModuleError(module, e))
	}
	if err != nil {
		kinds[len(kinds)-1].Fail(1, FailedModule, "")
		r.Errors = append(r.Errors, importdiag.ModuleError(module, SafeErrorReason(err)))
	}
	r.Kinds = append(r.Kinds, kinds...)
}

// sourceChecker is implemented by importers that can tell beforehand whether
// they can read their part of the source. An error marked as fatal means that
// the source as a whole is unreadable.
type sourceChecker[S any] interface{ CheckSource(src S) error }

// CheckSource asks the requested modules (or all of them when modules is empty)
// whether the source as a whole is readable and names the first one that
// denies it. A module that only cannot read its own part fails when it runs.
func (r *ImportRegistry[S]) CheckSource(src S, modules []string) (module string, err error) {
	for _, imp := range r.importers {
		check, ok := imp.(sourceChecker[S])
		if !ok || (len(modules) > 0 && !slices.Contains(modules, imp.Name())) {
			continue
		}
		if err := check.CheckSource(src); errors.Is(err, ErrFatalImport) {
			return imp.Name(), err
		}
	}
	return "", nil
}

// runModule imports nothing when the module cannot read its part of the source.
func runModule[S any](ctx context.Context, imp DataImporter[S], params ImportParams[S]) (*ImportResult, error) {
	if check, ok := imp.(sourceChecker[S]); ok {
		if err := check.CheckSource(params.Source); errors.Is(err, ErrFatalImport) {
			return nil, err
		} else if err != nil {
			result := &ImportResult{}
			result.Fail(FailedFileUnreadable, "", SafeErrorReason(err))
			return result, nil
		}
	}
	return imp.Import(ctx, params)
}

// RunModules executes the requested modules (or all available ones when modules is empty).
// A failing module is part of the report and does not stop the others. The
// error is set if the run was cancelled or a module met a fatal error; the
// report then holds what happened until there.
func (r *ImportRegistry[S]) RunModules(ctx context.Context, modules []string, params ImportParams[S]) (RunReport, error) {
	var report RunReport
	// An export that cannot be read stops before any module has imported
	// something.
	if module, err := r.CheckSource(params.Source, modules); err != nil {
		module = importdiag.Module(module)
		report.AddModule(module, nil, err)
		return report, fmt.Errorf("%s: %w", module, FatalError(err))
	}

	var toRun []DataImporter[S]
	unreadable := map[string]error{}
	for _, imp := range r.importers {
		// A module may have to validate its input for another selected module
		// even when the user has opted out of importing the data itself.
		var available bool
		if guard, ok := imp.(interface {
			DetectForRun(S, []string) (bool, error)
		}); ok {
			var err error
			available, err = guard.DetectForRun(params.Source, modules)
			if err != nil {
				module := importdiag.Module(imp.Name())
				report.AddModule(module, nil, err)
				return report, fmt.Errorf("%s: %w", module, FatalError(err))
			}
		} else {
			if len(modules) > 0 && !slices.Contains(modules, imp.Name()) {
				params.checkSkippedProfile(imp, modules)
				continue
			}
			if len(modules) > 0 {
				available = true
			} else {
				var err error
				available, _, err = detect(imp, params.Source)
				unreadable[imp.Name()] = err
			}
		}
		if available {
			toRun = append(toRun, imp)
		}
	}

	for i, imp := range toRun {
		if ctx.Err() != nil {
			report.Errors = append(report.Errors, SafeErrorReason(ctx.Err()))
			return report, ctx.Err()
		}
		module := importdiag.Module(imp.Name())
		if params.OnProgress != nil {
			params.OnProgress(0, 0, module)
		}
		result, err := runModule(ctx, imp, params)
		if ctxErr := ctx.Err(); ctxErr != nil && !errors.Is(err, ErrFatalImport) {
			report.AddModule(module, result, ctxErr)
			return report, ctxErr
		}
		report.AddModule(module, result, err)
		// A module that does not report what detection could not read must not
		// pass as complete.
		if detectErr := unreadable[imp.Name()]; detectErr != nil && err == nil && (result == nil || len(result.Errors) == 0) {
			report.Kinds[len(report.Kinds)-1].Fail(1, FailedFileUnreadable, "")
			report.Errors = append(report.Errors, importdiag.ModuleError(module, SafeErrorReason(detectErr)))
		}
		if errors.Is(err, ErrFatalImport) {
			return report, fmt.Errorf("%s: %w", module, FatalError(err))
		}
		if params.OnModuleComplete != nil {
			params.OnModuleComplete(i+1, len(toRun), module)
		}
	}
	return report, nil
}
