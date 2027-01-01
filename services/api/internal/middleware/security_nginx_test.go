package middleware

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
)

// The standalone frontend image (frontend/Dockerfile) serves the web
// interface with nginx instead of through the API. These tests keep its
// security headers equal to the ones SecurityHeaders sends.

const (
	frontendDir          = "../../../../frontend"
	nginxHeadersSnippet  = frontendDir + "/nginx-security-headers.conf"
	nginxSiteConf        = frontendDir + "/nginx.conf"
	frontendDockerfile   = frontendDir + "/Dockerfile"
	nginxHeadersInImage  = "/etc/nginx/snippets/security-headers.conf"
	nginxIncludeHeaders  = "include " + nginxHeadersInImage + ";"
	nginxAddHeaderPrefix = "add_header "
)

// add_header Name "value" always;
var nginxAddHeader = regexp.MustCompile(`^add_header\s+([A-Za-z0-9-]+)\s+"([^"]*)"\s+always;$`)

func readRepoFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(raw)
}

// nginxDirectives returns the non-comment lines of an nginx file, trimmed.
func nginxDirectives(src string) []string {
	var out []string
	for line := range strings.SplitSeq(src, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out = append(out, line)
	}
	return out
}

func TestNginxSecurityHeadersMatchAPI(t *testing.T) {
	rec := httptest.NewRecorder()
	SecurityHeaders(appServedOverHTTPS(false))(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).
		ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	want := map[string]string{}
	for name := range rec.Header() {
		want[name] = rec.Header().Get(name)
	}
	if len(want) == 0 {
		t.Fatal("SecurityHeaders set no headers")
	}

	got := map[string]string{}
	for _, line := range nginxDirectives(readRepoFile(t, nginxHeadersSnippet)) {
		m := nginxAddHeader.FindStringSubmatch(line)
		if m == nil {
			t.Errorf("%s: unexpected line (want add_header Name \"value\" always;): %s", nginxHeadersSnippet, line)
			continue
		}
		name := http.CanonicalHeaderKey(m[1])
		if _, dup := got[name]; dup {
			t.Errorf("%s: %s set twice", nginxHeadersSnippet, name)
		}
		got[name] = m[2]
	}

	for name, value := range want {
		if got[name] != value {
			t.Errorf("%s: %s = %q, the API sends %q", nginxHeadersSnippet, name, got[name], value)
		}
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			t.Errorf("%s: %s is not sent by the API over plain http", nginxHeadersSnippet, name)
		}
	}
	// The API sends HSTS only over https; the image serves plain http.
	if _, ok := got["Strict-Transport-Security"]; ok {
		t.Errorf("%s must not send Strict-Transport-Security", nginxHeadersSnippet)
	}
}

// nginxSiteConfProblems checks a site configuration: nginx drops the
// server's add_header directives in a block that has its own, so the server
// block and every block with add_header must include the headers snippet.
// The check reads one directive or block brace per line; a one-line block
// or an include of any other file (which may set add_header) is reported
// too, since the check could not see into it.
func nginxSiteConfProblems(src string) []string {
	type block struct {
		name       string
		addHeader  bool
		hasInclude bool
	}
	var problems []string
	var stack []*block
	var blocks []*block
	for _, line := range nginxDirectives(src) {
		opens := strings.Count(line, "{")
		closes := strings.Count(line, "}")
		switch {
		case opens == 1 && closes == 0 && strings.HasSuffix(line, "{"):
			b := &block{name: strings.TrimSpace(strings.TrimSuffix(line, "{"))}
			stack = append(stack, b)
			blocks = append(blocks, b)
			continue
		case line == "}":
			if len(stack) == 0 {
				return append(problems, "unbalanced braces")
			}
			stack = stack[:len(stack)-1]
			continue
		case opens > 0 || closes > 0:
			problems = append(problems, fmt.Sprintf("put block braces on lines of their own: %s", line))
			continue
		}
		if strings.HasPrefix(line, "include ") && line != nginxIncludeHeaders {
			problems = append(problems, fmt.Sprintf("includes another file, which may set add_header: %s", line))
		}
		if len(stack) == 0 {
			problems = append(problems, fmt.Sprintf("directive outside a block: %s", line))
			continue
		}
		cur := stack[len(stack)-1]
		if strings.HasPrefix(line, nginxAddHeaderPrefix) {
			cur.addHeader = true
		}
		if line == nginxIncludeHeaders {
			cur.hasInclude = true
		}
	}
	if len(stack) != 0 {
		return append(problems, "unbalanced braces")
	}
	servers := 0
	for _, b := range blocks {
		if b.name == "server" {
			servers++
			if !b.hasInclude {
				problems = append(problems, fmt.Sprintf("server block lacks %q", nginxIncludeHeaders))
			}
			continue
		}
		if b.addHeader && !b.hasInclude {
			problems = append(problems, fmt.Sprintf("%q has its own add_header but lacks %q", b.name, nginxIncludeHeaders))
		}
	}
	if servers == 0 {
		problems = append(problems, "no server block")
	}
	return problems
}

// The image ships the snippet where nginx.conf includes it, and nginx.conf
// includes it wherever it is needed.
func TestNginxConfIncludesSecurityHeaders(t *testing.T) {
	for _, p := range nginxSiteConfProblems(readRepoFile(t, nginxSiteConf)) {
		t.Errorf("%s: %s", nginxSiteConf, p)
	}
	copyLine := "COPY nginx-security-headers.conf " + nginxHeadersInImage
	if !strings.Contains(readRepoFile(t, frontendDockerfile), copyLine) {
		t.Errorf("%s lacks %q", frontendDockerfile, copyLine)
	}
}

// A program that looks for a description of the server must not get the
// application shell, which the image serves for every unknown path.
func TestNginxHasNoWellKnownShell(t *testing.T) {
	conf := strings.Join(nginxDirectives(readRepoFile(t, nginxSiteConf)), "\n")
	if !strings.Contains(conf, "location ^~ /.well-known/ {\ntry_files $uri =404;\n}") {
		t.Errorf("%s answers /.well-known/ with the application shell", nginxSiteConf)
	}
}

func TestNginxSiteConfProblems(t *testing.T) {
	inc := "    " + nginxIncludeHeaders + "\n"
	cases := map[string]struct {
		conf string
		want string
	}{
		"complete": {
			conf: "server {\n" + inc + "    location / {\n        try_files $uri /index.html;\n    }\n" +
				"    location /assets/ {\n        add_header Cache-Control \"public\" always;\n" + inc + "    }\n}\n",
		},
		"location without the include": {
			conf: "server {\n" + inc + "    location /assets/ {\n        add_header Cache-Control \"public\" always;\n    }\n}\n",
			want: "has its own add_header",
		},
		"server without the include": {
			conf: "server {\n    listen 80;\n}\n",
			want: "server block lacks",
		},
		"one-line block": {
			conf: "server {\n" + inc + "    location /a/ { add_header X-Test \"1\" always; }\n}\n",
			want: "lines of their own",
		},
		"brace after a directive": {
			conf: "server {\n" + inc + "    location /a/ {\n        add_header X-Test \"1\" always; }\n}\n",
			want: "lines of their own",
		},
		"other include": {
			conf: "server {\n" + inc + "    location /a/ {\n        include /etc/nginx/snippets/cache.conf;\n    }\n}\n",
			want: "includes another file",
		},
		"no server": {
			conf: "location / {\n}\n",
			want: "no server block",
		},
	}
	for name, c := range cases {
		problems := strings.Join(nginxSiteConfProblems(c.conf), "\n")
		if c.want == "" && problems != "" {
			t.Errorf("%s: unexpected problems: %s", name, problems)
		}
		if c.want != "" && !strings.Contains(problems, c.want) {
			t.Errorf("%s: problems %q, want one containing %q", name, problems, c.want)
		}
	}
}
