package importutil

import (
	"context"
	"errors"
	"fmt"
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
}

// ImportResult summarises the outcome of a single module run.
type ImportResult struct {
	Imported int
	Updated  int
	Skipped  int
	// Open counts the items the account has to decide on.
	Open int
	// Errors are diagnostics in the vocabulary of importdiag: an item without
	// its name or content, and a known reason.
	Errors []string
	// Kinds splits the counts if the module imports several kinds of items.
	Kinds []KindResult
}

// KindResult counts the items of one kind by what became of them.
type KindResult struct {
	Kind    string `json:"kind"`
	Created int    `json:"created"`
	Updated int    `json:"updated"`
	Skipped int    `json:"skipped"`
	Open    int    `json:"open"`
	Failed  int    `json:"failed"`
}

// AddKind adds the counts of one kind to the result.
func (r *ImportResult) AddKind(k KindResult) {
	r.Imported += k.Created
	r.Updated += k.Updated
	r.Skipped += k.Skipped
	r.Open += k.Open
	r.Kinds = append(r.Kinds, k)
}

// DetectedModule is returned by ImportRegistry.Detect.
type DetectedModule struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Available   bool   `json:"available"`
	ItemCount   int    `json:"item_count"`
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

// Detect probes all importers against the given source.
func (r *ImportRegistry[S]) Detect(src S) []DetectedModule {
	var modules []DetectedModule
	for _, imp := range r.importers {
		// Detect errors are intentionally ignored — a failing detector means
		// the module is not available for this export, not a fatal error.
		available, count, _ := imp.Detect(src)
		modules = append(modules, DetectedModule{
			Name:        imp.Name(),
			Description: imp.Description(),
			Available:   available,
			ItemCount:   count,
		})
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

func (r *RunReport) add(module string, result *ImportResult, err error) {
	if result == nil {
		result = &ImportResult{}
	}
	kinds := result.Kinds
	if len(kinds) == 0 {
		kinds = []KindResult{{Kind: module, Created: result.Imported, Updated: result.Updated, Skipped: result.Skipped,
			Open: result.Open, Failed: len(result.Errors)}}
	}
	for _, e := range result.Errors {
		r.Errors = append(r.Errors, importdiag.ModuleError(module, e))
	}
	if err != nil {
		kinds[len(kinds)-1].Failed++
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
		if err := check.CheckSource(params.Source); err != nil {
			return nil, err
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
		report.add(module, nil, err)
		return report, fmt.Errorf("%s: %w", module, FatalError(err))
	}

	var toRun []DataImporter[S]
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
				report.add(module, nil, err)
				return report, fmt.Errorf("%s: %w", module, FatalError(err))
			}
		} else {
			if len(modules) > 0 && !slices.Contains(modules, imp.Name()) {
				continue
			}
			if len(modules) > 0 {
				available = true
			} else {
				available, _, _ = imp.Detect(params.Source)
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
			report.add(module, result, ctxErr)
			return report, ctxErr
		}
		report.add(module, result, err)
		if errors.Is(err, ErrFatalImport) {
			return report, fmt.Errorf("%s: %w", module, FatalError(err))
		}
		if params.OnModuleComplete != nil {
			params.OnModuleComplete(i+1, len(toRun), module)
		}
	}
	return report, nil
}
