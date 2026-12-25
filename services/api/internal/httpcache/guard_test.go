package httpcache

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// allowance is how often a file may do something the guard counts, and why.
type allowance struct {
	uses   int
	reason string
}

// lifetimeUsers lists the files that may let a browser or another cache
// reuse an answer without asking the server, with the number of places. An
// answer that belongs to an account, or that an account can lose access to,
// does not belong here: it uses NoStore, or PrivateRevalidate with a
// validator.
var lifetimeUsers = map[string]allowance{
	"cmd/api/frontend_static.go":          {1, "files of the web application, the same for everyone, under versioned addresses"},
	"internal/handler/offline_basemap.go": {1, "basemap tiles, the same for every account; the address changes with each revision"},
	"internal/handler/coverage_tiles.go":  {1, "coverage rasters built from public geodata, the same for every account"},
	"internal/mapproxy/cache.go":          {1, "map tiles of other servers, for as long as that server states and at most a day; the tiles of an account's own layers vary by its credentials"},
	"internal/handler/tile_proxy.go":      {1, "map tiles drawn per account, an hour; they vary by its credentials"},
	"internal/handler/activity_photos.go": {1, "stored files of an account, a day"},
	"internal/handler/gear_documents.go":  {1, "gear documents, a day"},
	"internal/handler/route_photos.go":    {1, "route photos, a day"},
	"internal/handler/import_queue.go":    {3, "previews of queued imports, an hour"},
}

// fileServers lists the files that hand a file to net/http, which adds
// Last-Modified. Each of these places sets a policy first: without one the
// browser would choose a lifetime itself.
var fileServers = map[string]allowance{
	"cmd/api/frontend_static.go":                    {1, "files of the web application"},
	"internal/auth/handler_data_export_download.go": {1, "archive of an account export"},
	"internal/handler/activity_photos.go":           {1, "stored files of an account (serveResolvedFile)"},
}

// earlierWordings lists the files that send PrivateNoStore or
// PrivateMustRevalidate. Both have the effect of a shorter policy and stay
// where tests pin the value sent; no new place uses them.
var earlierWordings = map[string]allowance{
	"internal/handler/gear.go":                           {1, "gear list export"},
	"internal/handler/workshop.go":                       {1, "workshop answers"},
	"internal/mapproxy/cache.go":                         {1, "tiles their server marks no-store"},
	"internal/handler/gear_schema.go":                    {1, "gear schema"},
	"internal/handler/handler_activity_track_summary.go": {1, "track summary"},
}

// TestCacheControlIsSetThroughHTTPCache reads every Go file of the API that
// is not a test: none words a caching header itself or changes a policy of
// this package, and policies with a lifetime, file serving by net/http and
// the earlier wordings appear only at the listed places.
func TestCacheControlIsSetThroughHTTPCache(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("module root not found: %v", err)
	}
	seen := map[string]cacheUse{}
	files := 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); name == "vendor" || name == "testdata" || (name != "." && strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel := filepath.ToSlash(strings.TrimPrefix(path, root+string(filepath.Separator)))
		if strings.HasPrefix(rel, "internal/httpcache/") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files++
		use, err := scanCacheUse(rel, src)
		if err != nil {
			return err
		}
		for _, finding := range use.findings {
			t.Error(finding)
		}
		seen[rel] = use
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files < 500 {
		t.Fatalf("read only %d files; the walk does not cover the API", files)
	}
	for _, check := range []struct {
		list  map[string]allowance
		count func(cacheUse) int
		what  string
		hint  string
	}{
		{lifetimeUsers, func(u cacheUse) int { return u.lifetimes }, "policies with a lifetime",
			"an answer of an account uses NoStore, or PrivateRevalidate with a validator; content that is the same for every account is listed in lifetimeUsers with the reason"},
		{fileServers, func(u cacheUse) int { return u.fileServers }, "calls that let net/http serve a file",
			"set a policy before the call and list the place in fileServers"},
		{earlierWordings, func(u cacheUse) int { return u.earlierWordings }, "uses of PrivateNoStore or PrivateMustRevalidate",
			"use NoStore or PrivateRevalidate"},
	} {
		for _, rel := range slices.Sorted(maps.Keys(seen)) {
			if got, want := check.count(seen[rel]), check.list[rel].uses; got != want {
				t.Errorf("%s: %d %s, %d listed; %s", rel, got, check.what, want, check.hint)
			}
		}
		for _, rel := range slices.Sorted(maps.Keys(check.list)) {
			if _, read := seen[rel]; !read {
				t.Errorf("%s: listed for %s, but there is no such file; remove the entry", rel, check.what)
			}
			if strings.TrimSpace(check.list[rel].reason) == "" {
				t.Errorf("%s: listed for %s without a reason", rel, check.what)
			}
		}
	}
}

func TestScanCacheUse(t *testing.T) {
	const head = "package p\nimport \"net/http\"\nfunc f(w http.ResponseWriter, r *http.Request, h http.Header, value string) {\n"
	for _, tc := range []struct {
		name string
		body string
		want cacheUse
	}{
		{"named policy", `httpcache.Set(w.Header(), httpcache.NoStore)`, cacheUse{}},
		{"reading a header", `_ = h.Get("Cache-Control"); _ = h.Values("Expires")`, cacheUse{}},
		{"other header", `w.Header().Set("Content-Type", "text/plain")`, cacheUse{}},
		{"Pragma can only forbid reuse", `h.Set("Pragma", "no-cache")`, cacheUse{}},
		{"literal Set", `w.Header().Set("Cache-Control", "private, max-age=60")`, cacheUse{findings: []string{""}}},
		{"literal Add", `h.Add("cache-control", value)`, cacheUse{findings: []string{""}}},
		{"Expires", `h.Set("Expires", value)`, cacheUse{findings: []string{""}}},
		{"removing the header", `h.Del("Cache-Control")`, cacheUse{findings: []string{""}}},
		{"map entry", `h["Cache-Control"] = []string{value}`, cacheUse{findings: []string{""}}},
		{"header literal", `_ = http.Header{"Cache-Control": {value}}`, cacheUse{findings: []string{""}}},
		{"header name as a constant", `const name = "Cache-Control"; h.Set(name, value)`, cacheUse{findings: []string{""}}},
		{"changed policy", `httpcache.NoStore = httpcache.PublicImmutable`, cacheUse{findings: []string{""}, lifetimes: 1}},
		{"lifetime", `httpcache.Set(h, httpcache.PrivateMaxAge(60))`, cacheUse{lifetimes: 1}},
		{"immutable", `httpcache.Set(h, httpcache.PrivateImmutable); httpcache.Set(h, httpcache.PublicImmutable)`, cacheUse{lifetimes: 2}},
		{"earlier wordings", `httpcache.Set(h, httpcache.PrivateNoStore); httpcache.Set(h, httpcache.PrivateMustRevalidate)`, cacheUse{earlierWordings: 2}},
		{"file serving", `http.ServeFile(w, r, value); http.ServeContent(w, r, value, time.Time{}, nil); _ = http.FileServer(nil)`, cacheUse{fileServers: 3}},
		{"file serving from a file system", `http.ServeFileFS(w, r, nil, value); _ = http.FileServerFS(nil)`, cacheUse{fileServers: 2}},
	} {
		got, err := scanCacheUse("sample.go", []byte(head+tc.body+"\n}\n"))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if len(got.findings) != len(tc.want.findings) || got.lifetimes != tc.want.lifetimes ||
			got.fileServers != tc.want.fileServers || got.earlierWordings != tc.want.earlierWordings {
			t.Errorf("%s: got %+v, want %d findings, %d lifetimes, %d file servers, %d earlier wordings", tc.name, got,
				len(tc.want.findings), tc.want.lifetimes, tc.want.fileServers, tc.want.earlierWordings)
		}
	}
}

// cacheUse is what a source file does that decides how its answers are
// cached.
type cacheUse struct {
	// findings are the places that word a caching header themselves or
	// change a policy of this package.
	findings []string
	// lifetimes counts the uses of a policy with a lifetime.
	lifetimes int
	// fileServers counts the calls that let net/http serve a file.
	fileServers int
	// earlierWordings counts the uses of PrivateNoStore and
	// PrivateMustRevalidate.
	earlierWordings int
}

// scanCacheUse reads one source file. A Policy cannot be built outside this
// package, so what is left to find is the header name itself: it may only be
// read (Get, Values), and every other mention is a finding.
func scanCacheUse(name string, src []byte) (cacheUse, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
	if err != nil {
		return cacheUse{}, err
	}
	var use cacheUse
	report := func(pos token.Pos, text string) {
		use.findings = append(use.findings, name+":"+strconv.Itoa(fset.Position(pos).Line)+": "+text)
	}
	cachingHeader := func(expr ast.Expr) bool {
		lit, ok := expr.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return false
		}
		value, err := strconv.Unquote(lit.Value)
		if err != nil {
			return false
		}
		switch http.CanonicalHeaderKey(value) {
		case "Cache-Control", "Expires":
			return true
		}
		return false
	}
	selectorOf := func(expr ast.Expr, pkg string) (string, bool) {
		sel, ok := expr.(*ast.SelectorExpr)
		if !ok {
			return "", false
		}
		x, ok := sel.X.(*ast.Ident)
		return sel.Sel.Name, ok && x.Name == pkg
	}
	read := map[ast.Expr]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CallExpr:
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok && len(node.Args) > 0 && (sel.Sel.Name == "Get" || sel.Sel.Name == "Values") {
				read[node.Args[0]] = true
			}
		case *ast.BasicLit:
			if cachingHeader(node) && !read[node] {
				report(node.Pos(), "names a caching header outside a read; use httpcache.Set with a named policy")
			}
		case *ast.AssignStmt:
			for _, lhs := range node.Lhs {
				if _, ok := selectorOf(lhs, "httpcache"); ok {
					report(node.Pos(), "changes a policy of httpcache")
				}
			}
		case *ast.SelectorExpr:
			if policy, ok := selectorOf(node, "httpcache"); ok {
				switch policy {
				case "PrivateMaxAge", "PrivateImmutable", "PublicImmutable":
					use.lifetimes++
				case "PrivateNoStore", "PrivateMustRevalidate":
					use.earlierWordings++
				}
			}
			if fn, ok := selectorOf(node, "http"); ok {
				switch fn {
				case "ServeFile", "ServeContent", "ServeFileFS", "FileServer", "FileServerFS":
					use.fileServers++
				}
			}
		}
		return true
	})
	return use, nil
}
