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

// policyWriters counts references to Set, including those that select a
// policy at runtime. Keep existing explicit NoStore calls covered too.
var policyWriters = map[string]allowance{
	"cmd/api/frontend_static.go":                         {2, "notices and versioned assets"},
	"internal/auth/handler_data_export_download.go":      {2, "account export downloads"},
	"internal/handler/activity_photos.go":                {1, "stored files with an optional validator"},
	"internal/handler/admin_encryption.go":               {1, "encryption status"},
	"internal/handler/admin_system_status.go":            {2, "system status and its download"},
	"internal/handler/area_map.go":                       {1, "maps of an area"},
	"internal/handler/chat.go":                           {1, "chat events"},
	"internal/handler/coverage_tiles.go":                 {1, "coverage rasters"},
	"internal/handler/custom_maps.go":                    {1, "marker images"},
	"internal/handler/elevation_relief.go":               {1, "terrain pictures"},
	"internal/handler/gear.go":                           {1, "gear redirect"},
	"internal/handler/gear_documents.go":                 {1, "gear documents"},
	"internal/handler/gear_schema.go":                    {1, "gear schema validator"},
	"internal/handler/geo_notices.go":                    {1, "notice tiles"},
	"internal/handler/handler_activity_track_summary.go": {2, "track summary validator and errors"},
	"internal/handler/import_queue.go":                   {2, "import previews"},
	"internal/handler/jobs_stream.go":                    {1, "job events"},
	"internal/handler/llm_eval.go":                       {1, "evaluation stream"},
	"internal/handler/map_layer_tiles.go":                {3, "layer tile responses and errors"},
	"internal/handler/map_search.go":                     {1, "private outing search results and errors"},
	"internal/handler/map_viewport.go":                   {1, "map preferences"},
	"internal/handler/offline_basemap.go":                {4, "basemap revisions and tiles"},
	"internal/handler/route_photos.go":                   {1, "route photos"},
	"internal/handler/shared_map.go":                     {2, "what others see of an account's map: counts and tiles"},
	"internal/handler/summits.go":                        {1, "summit tile version"},
	"internal/handler/tile_proxy.go":                     {3, "map tiles, catalog, TileJSON and errors"},
	"internal/handler/workshop.go":                       {1, "workshop answers"},
	"internal/httputil/httputil.go":                      {1, "explicit no-store JSON responses"},
}

// lifetimeUsers lists the files that may let a browser or another cache
// reuse an answer without asking the server, with the number of places. An
// answer that belongs to an account, or that an account can lose access to,
// does not belong here: it uses NoStore, or PrivateRevalidate with a
// validator.
var lifetimeUsers = map[string]allowance{
	"cmd/api/frontend_static.go":           {1, "files of the web application, the same for everyone, under versioned addresses"},
	"internal/handler/area_map.go":         {1, "maps of an area from public geodata, the same for every account, a day"},
	"internal/handler/offline_basemap.go":  {1, "basemap tiles, the same for every account; the address changes with each revision"},
	"internal/handler/coverage_tiles.go":   {1, "coverage rasters built from public geodata, the same for every account"},
	"internal/handler/elevation_relief.go": {1, "terrain pictures from a public elevation model, the same for every account, a day"},
	"internal/handler/geo_notices.go":      {1, "notices about places, the same for every account; the address changes with their content"},
	"internal/mapproxy/cache.go":           {1, "map tiles of other servers, for as long as that server states and at most a day; the tiles of an account's own layers vary by its credentials"},
	"internal/handler/tile_proxy.go":       {1, "map tiles drawn per account, an hour; they vary by its credentials"},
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
// It checks that the router uses DefaultNoStore and that policyWriters
// accounts for every explicit policy writer.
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
	if got := seen["cmd/api/router.go"].defaults; got != 1 {
		t.Errorf("cmd/api/router.go: expected one DefaultNoStore middleware, found %d", got)
	}
	for _, check := range []struct {
		list  map[string]allowance
		count func(cacheUse) int
		what  string
		hint  string
	}{
		{policyWriters, func(u cacheUse) int { return u.writers }, "references to httpcache.Set",
			"rely on the router default or list the explicit policy in policyWriters with the reason"},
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
		{"named policy", `httpcache.Set(w.Header(), httpcache.NoStore)`, cacheUse{writers: 1}},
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
		{"lifetime", `httpcache.Set(h, httpcache.PrivateMaxAge(60))`, cacheUse{writers: 1, lifetimes: 1}},
		{"immutable", `httpcache.Set(h, httpcache.PrivateImmutable); httpcache.Set(h, httpcache.PublicImmutable)`, cacheUse{writers: 2, lifetimes: 2}},
		{"earlier wordings", `httpcache.Set(h, httpcache.PrivateNoStore); httpcache.Set(h, httpcache.PrivateMustRevalidate)`, cacheUse{writers: 2, earlierWordings: 2}},
		{"file serving", `http.ServeFile(w, r, value); http.ServeContent(w, r, value, time.Time{}, nil); _ = http.FileServer(nil)`, cacheUse{fileServers: 3}},
		{"file serving from a file system", `http.ServeFileFS(w, r, nil, value); _ = http.FileServerFS(nil)`, cacheUse{fileServers: 2}},
	} {
		got, err := scanCacheUse("sample.go", []byte(head+tc.body+"\n}\n"))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if len(got.findings) != len(tc.want.findings) || got.lifetimes != tc.want.lifetimes ||
			got.writers != tc.want.writers || got.fileServers != tc.want.fileServers || got.earlierWordings != tc.want.earlierWordings {
			t.Errorf("%s: got %+v, want %d findings, %d writers, %d lifetimes, %d file servers, %d earlier wordings", tc.name, got,
				len(tc.want.findings), tc.want.writers, tc.want.lifetimes, tc.want.fileServers, tc.want.earlierWordings)
		}
	}
}

// cacheUse is what a source file does that decides how its answers are
// cached.
type cacheUse struct {
	// findings are the places that word a caching header themselves or
	// change a policy of this package.
	findings []string
	writers  int
	defaults int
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
	cachePkg := "httpcache"
	for _, imp := range file.Imports {
		if path, err := strconv.Unquote(imp.Path.Value); err == nil && strings.HasSuffix(path, "/internal/httpcache") && imp.Name != nil {
			if imp.Name.Name == "." {
				report(imp.Pos(), "imports httpcache without a qualifier")
			}
			cachePkg = imp.Name.Name
		}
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
				if _, ok := selectorOf(lhs, cachePkg); ok {
					report(node.Pos(), "changes a policy of httpcache")
				}
			}
		case *ast.SelectorExpr:
			if policy, ok := selectorOf(node, cachePkg); ok {
				switch policy {
				case "DefaultNoStore":
					use.defaults++
				case "Set":
					use.writers++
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
