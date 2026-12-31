package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
)

// runGeodataAdoptCLI implements "api geodata-adopt --dry-run": it computes
// the adoption of the existing installation into geodata areas and prints
// the sources, areas, features, cells and pending work, without writing
// anything. It reads only osm_import_regions, the OSM tables and the data
// directories inside a read-only transaction, so it runs before the
// geodata tables exist. The real adoption is done by the task worker.
//
// Exit codes: 0 the adoption is clean; 1 a problem the adoption rules must
// not produce (pending work, an invalid bbox, a skipped region); 2 usage or
// connection errors.
func runGeodataAdoptCLI(args []string) int {
	fs := flag.NewFlagSet("geodata-adopt", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage: api geodata-adopt --dry-run")
		fmt.Fprintln(fs.Output(), "Prints what adopting the existing map data into geodata areas would write. Read-only.")
		fs.PrintDefaults()
	}
	dryRun := fs.Bool("dry-run", false, "Compute and print the adoption without writing anything (required)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if !*dryRun {
		fs.Usage()
		fmt.Fprintln(os.Stderr, "geodata-adopt: only --dry-run is supported; the adoption itself runs in the task worker")
		return 2
	}
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "geodata-adopt: config load failed: %v\n", err)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	ad, err := prepareAdoptionReadOnly(ctx, cfg.Database.Setup, geodata.AdoptEnv{
		Dirs:       geodata.DirsFromVolumes(taskVolumeDirs(cfg)),
		Configured: capabilityConfiguredFunc(cfg),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "geodata-adopt: %v\n", err)
		return 2
	}
	if problems := writeAdoptionReport(os.Stdout, ad); problems > 0 {
		return 1
	}
	return 0
}

// prepareAdoptionReadOnly runs PrepareAdoption on one connection whose
// session and transaction are read-only.
func prepareAdoptionReadOnly(ctx context.Context, url string, env geodata.AdoptEnv) (geodata.Adoption, error) {
	if url == "" {
		return geodata.Adoption{}, database.ErrNoSetupLogin
	}
	connCfg, err := pgx.ParseConfig(url)
	if err != nil {
		return geodata.Adoption{}, fmt.Errorf("database url: %w", err)
	}
	connCfg.RuntimeParams["default_transaction_read_only"] = "on"
	connCfg.RuntimeParams["application_name"] = "skadia-geodata-adopt-dry-run"
	conn, err := pgx.ConnectConfig(ctx, connCfg)
	if err != nil {
		return geodata.Adoption{}, fmt.Errorf("database connect: %w", err)
	}
	defer conn.Close(context.Background())
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return geodata.Adoption{}, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	return geodata.PrepareAdoption(ctx, tx, env)
}

func fmtBytes(n *int64) string {
	if n == nil {
		return "-"
	}
	return fmt.Sprintf("%.1f MB", float64(*n)/(1<<20))
}

func fmtTime(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return t.UTC().Format("2006-01-02 15:04")
}

func fmtInt(n *int64) string {
	if n == nil {
		return "-"
	}
	return fmt.Sprint(*n)
}

// writeAdoptionReport prints the adoption and returns the number of
// problems: areas with pending work, invalid bboxes or broken requirements,
// and skipped regions.
func writeAdoptionReport(w io.Writer, ad geodata.Adoption) int {
	problems := 0
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)

	fmt.Fprintf(tw, "SOURCES (%d)\n", len(ad.Sources))
	fmt.Fprintln(tw, "id\tstate\tsize\tsequence\tsource timestamp\tpatched at")
	for _, s := range ad.Sources {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", s.ID, s.State, fmtBytes(s.SizeBytes), fmtInt(s.Sequence),
			fmtTime(s.SourceTimestamp), fmtTime(s.PatchedAt))
	}
	_ = tw.Flush()

	fmt.Fprintf(tw, "\nAREAS (%d)\n", len(ad.Areas))
	fmt.Fprintln(tw, "id\tlabel\tbbox\tcategories\tosm gen\tlast error\tpending")
	for _, a := range ad.Areas {
		cats := "all"
		if len(a.Categories) > 0 {
			cats = fmt.Sprintf("%d of %d", len(a.Categories), len(geodata.AllCategories()))
		}
		lastErr := "-"
		if a.LastError != nil {
			lastErr = a.LastError.Code
		}
		pending := "none"
		if a.Pending() {
			pending = fmt.Sprintf("rev %d>%d refresh=%v", a.DesiredRev, a.AppliedRev, a.RefreshRequestedAt != nil)
			problems++
		}
		bbox := fmt.Sprintf("%.2f,%.2f,%.2f,%.2f", a.BBox.MinLon, a.BBox.MinLat, a.BBox.MaxLon, a.BBox.MaxLat)
		if err := a.BBox.Validate(); err != nil {
			bbox += " INVALID: " + err.Error()
			problems++
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d/%d\t%s\t%s\n", a.ID, a.Label, bbox, cats, a.OSMGeneration,
			a.EnrichedGeneration, lastErr, pending)
	}
	_ = tw.Flush()

	fmt.Fprintln(tw, "\nFEATURES (cells present/desired)")
	fmt.Fprintln(tw, "id\tfeatures\televation\tsegments\ttiles\tcoverage")
	for _, a := range ad.Areas {
		if err := geodata.CheckRequirements(a.Features); err != nil {
			problems++
		}
		c := ad.Cells[a.ID]
		cell := func(k geodata.CellKind) string {
			return fmt.Sprintf("%d/%d", c[k].Present, c[k].Total)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", a.ID, strings.Join(geodata.FeatureStrings(a.Features), ","),
			cell(geodata.KindDEMCell), cell(geodata.KindBRouterSegment), cell(geodata.KindRoutingTile),
			cell(geodata.KindCoverageTile))
	}
	_ = tw.Flush()

	fmt.Fprintln(tw, "\nCELLS ON DISK (recorded with origin adopted)")
	for _, k := range geodata.AllCellKinds {
		if !slices.Contains(ad.Inventory.Kinds, k) {
			continue
		}
		var bytes int64
		for _, c := range ad.Inventory.Cells[k] {
			bytes += c.SizeBytes
		}
		fmt.Fprintf(tw, "%s\t%d\t%s\n", k, len(ad.Inventory.Cells[k]), fmtBytes(&bytes))
	}
	_ = tw.Flush()

	if len(ad.Skipped) > 0 {
		fmt.Fprintln(w, "\nSKIPPED REGIONS")
		for _, s := range ad.Skipped {
			fmt.Fprintf(w, "  %s: %s\n", s.RegionID, s.Reason)
			problems++
		}
	}
	if len(ad.Dropped) > 0 {
		fmt.Fprintln(w, "\nFEATURES NOT OFFERED ON THIS SERVER")
		for _, d := range ad.Dropped {
			fmt.Fprintf(w, "  %s: %s\n", d.AreaID, d.Feature)
		}
	}
	pending := 0
	for _, a := range ad.Areas {
		if a.Pending() {
			pending++
		}
	}
	fmt.Fprintf(w, "\nPENDING WORK: %d areas; PROBLEMS: %d\n", pending, problems)
	return problems
}
