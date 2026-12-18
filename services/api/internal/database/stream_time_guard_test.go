package database

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// streamTimeWriterKind says how a writer of activity_streams treats the
// stored stream time range (stream_time_range.go).
type streamTimeWriterKind int

const (
	// streamTimeWiden inserts rows and widens the range by their span
	// (bumpStreamsRevWidenTx), itself or in the named caller.
	streamTimeWiden streamTimeWriterKind = iota + 1
	// streamTimeKeep changes rows in place without inserting rows or
	// changing time / activity_id (bumpStreamsRevKeepTimesTx).
	streamTimeKeep
	// streamTimeAllDeleted deletes every row under the activity row lock.
	streamTimeAllDeleted
	// streamTimeExempt needs no range: the activity goes away with its rows.
	streamTimeExempt
)

type streamTimeWriterClass struct {
	kind streamTimeWriterKind
	// via names the function in the same file that carries the range for a
	// primitive without its own bump (copyStreams -> InsertStreamsTx).
	via string
}

// streamTimeWriters classifies every function that writes activity_streams
// (collectStreamWriteSites) by what it does to the stream time range.
var streamTimeWriters = map[string]streamTimeWriterClass{
	"internal/database/activity_streams.go:copyStreams":                  {kind: streamTimeWiden, via: "InsertStreamsTx"},
	"internal/handler/fusion_streams.go:finalizeStreamsMerge":            {kind: streamTimeWiden},
	"internal/database/activity_streams.go:UpdateStreamSpeeds":           {kind: streamTimeKeep},
	"internal/handler/activity_edit_ops.go:mergeStreamFieldsTx":          {kind: streamTimeKeep},
	"internal/handler/editor.go:applyGPSEditsToStreams":                  {kind: streamTimeKeep},
	"internal/handler/editor.go:applyHREditsToStreams":                   {kind: streamTimeKeep},
	"internal/database/activity_streams.go:deleteStreams":                {kind: streamTimeAllDeleted},
	"internal/database/gdpr_purge_table_cleanup.go:deleteUserDataPhase1": {kind: streamTimeExempt},
}

// streamTimeCarriers are the helpers that keep a range valid across a write,
// with the functions allowed to call them. A call elsewhere could vouch for
// rows the helper's rule does not cover.
var streamTimeCarriers = map[string][]string{
	"bumpStreamsRevWidenTx": {
		"internal/database/activity_streams.go:InsertStreamsTx",
		"internal/database/stream_time_range.go:BumpStreamsRevWidenTx",
	},
	"BumpStreamsRevWidenTx": {
		"internal/handler/fusion_streams.go:finalizeStreamsMerge",
	},
	"bumpStreamsRevKeepTimesTx": {
		"internal/database/activity_streams.go:UpdateStreamSpeeds",
		"internal/database/stream_time_range.go:BumpStreamsRevKeepTimesTx",
	},
	"BumpStreamsRevKeepTimesTx": {
		"internal/handler/activity_edit_ops.go:mergeStreamFieldsTx",
		"internal/handler/editor.go:applyGPSEditsToStreams",
		"internal/handler/editor.go:applyHREditsToStreams",
	},
	"bumpStreamsRevAllDeletedTx": {
		"internal/database/activity_streams.go:deleteStreams",
	},
	"markStreamTimeRangeEmptyTx": {
		"internal/database/activity_streams.go:deleteStreams",
		"internal/database/stream_time_range.go:InitNewActivityStreamTimeRangeTx",
	},
	// Each caller creates the activity in the same transaction.
	"InitNewActivityStreamTimeRangeTx": {
		"cmd/restore/main.go:restoreOne",
		"internal/handler/activity_edit_ops.go:splitActivityTx",
		"internal/handler/fusion_merge_metadata.go:createMergedActivity",
	},
}

// streamTimeSetColumn matches an assignment target in a SET list.
var streamTimeSetColumn = regexp.MustCompile(`(?:^|,)\s*(?:\w+\.)?(\w+)\s*=`)

// streamTimeChangesTime reports whether sql (lower-cased) is an UPDATE of
// activity_streams whose SET list assigns time or activity_id.
func streamTimeChangesTime(sql string) bool {
	i := strings.Index(sql, "update activity_streams")
	if i < 0 {
		return false
	}
	rest := sql[i:]
	_, after, ok := strings.Cut(rest, " set ")
	if !ok {
		return false
	}
	set := after
	for _, end := range []string{" from ", " where ", " returning "} {
		if k := strings.Index(set, end); k >= 0 {
			set = set[:k]
		}
	}
	// Drop parenthesized expressions so commas inside them do not split.
	var top []byte
	depth := 0
	for _, c := range []byte(set) {
		switch {
		case c == '(':
			depth++
		case c == ')':
			depth--
		case depth == 0:
			top = append(top, c)
		}
	}
	set = string(top)
	for _, m := range streamTimeSetColumn.FindAllStringSubmatch(set, -1) {
		if m[1] == "time" || m[1] == "activity_id" {
			return true
		}
	}
	return false
}

type streamTimeFuncFacts struct {
	pos      string
	calls    map[string]bool
	literals []string // lower-cased, whitespace-collapsed string literals
	copies   bool     // CopyFrom call
}

// TestStreamTimeRangeWriters requires every activity_streams writer to be
// classified by what it does to the stored stream time range, every helper
// that keeps a range valid to be called only where its rule holds, and the
// in-place writers that keep the range to leave row times alone.
func TestStreamTimeRangeWriters(t *testing.T) {
	const root = "../.."
	funcs := collectStreamTimeFuncFacts(t, root)
	sites := collectStreamWriteSites(t, root)
	if len(sites) == 0 {
		t.Fatal("scanner found no activity_streams writers; update the scanner")
	}

	var problems []string
	for where, site := range sites {
		c, ok := streamTimeWriters[where]
		if !ok {
			problems = append(problems, where+" ("+site.pos+"): unclassified activity_streams writer; classify it in stream_time_guard_test.go")
			continue
		}
		f := funcs[where]
		switch c.kind {
		case streamTimeWiden:
			carrier := where
			if c.via != "" {
				carrier = where[:strings.LastIndex(where, ":")+1] + c.via
			}
			if cf := funcs[carrier]; !cf.calls["bumpStreamsRevWidenTx"] && !cf.calls["BumpStreamsRevWidenTx"] {
				problems = append(problems, carrier+": inserts stream rows but does not widen the stream time range")
			}
		case streamTimeKeep:
			if !f.calls["bumpStreamsRevKeepTimesTx"] && !f.calls["BumpStreamsRevKeepTimesTx"] {
				problems = append(problems, where+": classified as keeping row times but does not call the keep-times bump")
			}
		case streamTimeAllDeleted:
			locks := false
			for _, l := range f.literals {
				locks = locks || strings.Contains(l, "from activities where id = $1 for no key update")
			}
			if !locks || !f.calls["bumpStreamsRevAllDeletedTx"] {
				problems = append(problems, where+": deletes every row but does not lock the activity row and record an empty range")
			}
		}
	}
	for where := range streamTimeWriters {
		if _, ok := sites[where]; !ok {
			problems = append(problems, where+": classified writer no longer exists")
		}
	}

	// Helpers that keep a range valid: only the listed callers, and the
	// keep-times callers must not insert or move rows.
	for where, f := range funcs {
		for helper, allowed := range streamTimeCarriers {
			if f.calls[helper] && !slices.Contains(allowed, where) {
				problems = append(problems, where+" ("+f.pos+"): calls "+helper+" without being listed for it in stream_time_guard_test.go")
			}
		}
	}
	for helper, allowed := range streamTimeCarriers {
		for _, where := range allowed {
			f, ok := funcs[where]
			if !ok || !f.calls[helper] {
				problems = append(problems, where+": listed for "+helper+" but does not call it")
				continue
			}
			if !strings.Contains(helper, "KeepTimes") || strings.HasPrefix(where, "internal/database/stream_time_range.go:") {
				continue
			}
			if f.copies {
				problems = append(problems, where+": keeps the stream time range but copies rows")
			}
			for _, l := range f.literals {
				if strings.Contains(l, "insert into activity_streams") || streamTimeChangesTime(l) {
					problems = append(problems, where+": keeps the stream time range but inserts rows or changes time / activity_id")
				}
			}
			for p := range demStreamWritePrimitives {
				if f.calls[p] {
					problems = append(problems, where+": keeps the stream time range but calls the write primitive "+p)
				}
			}
		}
	}
	for _, where := range streamTimeCarriers["InitNewActivityStreamTimeRangeTx"] {
		f := funcs[where]
		creates := f.calls["InsertActivityTx"]
		for _, l := range f.literals {
			creates = creates || strings.Contains(l, "insert into activities (")
		}
		if !creates {
			problems = append(problems, where+": marks a new activity's stream time range empty but does not create the activity")
		}
	}
	slices.Sort(problems)
	problems = slices.Compact(problems)
	if len(problems) > 0 {
		t.Errorf("activity_streams writers out of sync with the stream time range:\n  %s", strings.Join(problems, "\n  "))
	}
}

func TestStreamTimeChangesTimePattern(t *testing.T) {
	for _, c := range []struct {
		sql  string
		want bool
	}{
		{"update activity_streams set lat = $1, lng = $2 where activity_id = $3 and time = $4", false},
		{"update activity_streams t set heart_rate = s.heart_rate from (select distinct on (time) time from x) s where t.activity_id = $1 and t.time = s.time", false},
		{"update activity_streams set time = time + interval '1 second' where activity_id = $1", true},
		{"update activity_streams set lat = $1, activity_id = $2 where activity_id = $3", true},
		{"update activity_streams t set lat = coalesce(s.lat, t.lat), t.time = s.time from s where t.activity_id = $1", true},
		{"update activity_streams set speed_ms = v.speed from unnest($1::timestamptz[], $2::float8[]) as v(t, speed) where a.activity_id = $3 and a.time = v.t", false},
	} {
		if got := streamTimeChangesTime(c.sql); got != c.want {
			t.Errorf("%q: got %v, want %v", c.sql, got, c.want)
		}
	}
}

// collectStreamTimeFuncFacts returns, for every non-test function under root,
// the names it calls, its string literals and whether it calls CopyFrom.
func collectStreamTimeFuncFacts(t *testing.T, root string) map[string]streamTimeFuncFacts {
	t.Helper()
	out := map[string]streamTimeFuncFacts{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" || d.Name() == "node_modules" || isTestOnlyDir(root, path) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, src, 0)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		for _, decl := range file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			f := streamTimeFuncFacts{
				pos:   rel + ":" + strconv.Itoa(fset.Position(fd.Pos()).Line),
				calls: map[string]bool{},
			}
			ast.Inspect(fd, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.BasicLit:
					if x.Kind == token.STRING {
						if s, err := strconv.Unquote(x.Value); err == nil {
							f.literals = append(f.literals, strings.ToLower(strings.Join(strings.Fields(s), " ")))
						}
					}
				case *ast.CallExpr:
					var name string
					switch fn := x.Fun.(type) {
					case *ast.Ident:
						name = fn.Name
					case *ast.SelectorExpr:
						name = fn.Sel.Name
					}
					f.calls[name] = true
					f.copies = f.copies || name == "CopyFrom"
				}
				return true
			})
			out[rel+":"+fd.Name.Name] = f
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	return out
}
