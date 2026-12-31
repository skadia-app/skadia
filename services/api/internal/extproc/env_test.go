package extproc

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// toolEnvironment returns what a tool started as cmd finds in its
// environment, through a stand-in that prints it.
func toolEnvironment(t *testing.T, cmd *Cmd) []string {
	t.Helper()
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(out)), "\n")
}

func TestToolEnvironment(t *testing.T) {
	requireTool(t, "env")
	common := []string{
		"HOME=/synthetic/home", "TMPDIR=/tmp/synthetic", "TZ=Etc/GMT+3", "LANG=C.UTF-8", "LC_ALL=C.UTF-8",
		"HTTP_PROXY=http://proxy.invalid:3128", "https_proxy=http://proxy.invalid:3128", "NO_PROXY=localhost",
		"SSL_CERT_FILE=/etc/synthetic.pem", "SSL_CERT_DIR=/etc/synthetic", "LD_LIBRARY_PATH=/opt/synthetic",
		"GDAL_DATA=/usr/share/gdal", "GDAL_CACHEMAX=64", "PROJ_LIB=/usr/share/proj", "OSMIUM_POOL_THREADS=2", "OMP_NUM_THREADS=2",
		"JAVA_HOME=/opt/java", "JAVA_TOOL_OPTIONS=-Xmx64m", "JDK_JAVA_OPTIONS=-Xms8m", "LUA_PATH=/opt/lua",
		"LIBVA_DRIVER_NAME=synthetic", "FONTCONFIG_FILE=/etc/fonts.conf", "SKADIA_IMPORT_PEAKS=1", "OSM_DATA_DIR=/data/osm",
		"MALLOC_ARENA_MAX=2", "PUBLIC_URL=http://example.invalid/?a=b",
	}
	postgres := []string{
		"PGPASSWORD=synthetic", "PGPASSFILE=/etc/synthetic.pgpass", "PGHOST=db.invalid", "PGSSLMODE=require", "PGSSLKEY=/etc/synthetic.key",
		"PGOPTIONS=-c work_mem=7MB", "PGSERVICE=synthetic",
	}
	withheld := []string{
		"DATABASE_URL=x", "READONLY_DATABASE_URL=x", "TILES_DATABASE_URL=x", "MAPS_DATABASE_URL_FILE=x", "POSTGRES_PASSWORD=x",
		"JWT_SECRET=x", "JWT_SECRET_FILE=x", "ENCRYPTION_KEY=x", "ENCRYPTION_KEY_PREVIOUS=x", "ENCRYPTION_KEY_PREVIOUS_FILE=x",
		"S3_ACCESS_KEY=x", "GARAGE_SECRET_KEY=x", "NATS_URL=x",
	}
	for _, entry := range slices.Concat(common, postgres, withheld, []string{"PGAPPNAME=inherited"}) {
		name, value, _ := strings.Cut(entry, "=")
		t.Setenv(name, value)
	}

	for _, tc := range []struct {
		name string
		cmd  *Cmd
		want []string
		not  []string
	}{
		{"tool", Command(t.Context(), "env"), common, slices.Concat(withheld, postgres, []string{"PGAPPNAME=inherited"})},
		{"database tool", DatabaseCommand(t.Context(), "skadia-api:worker-1", "env"),
			slices.Concat(common, postgres, []string{"PGAPPNAME=skadia-api:worker-1"}), append(slices.Clone(withheld), "PGAPPNAME=inherited")},
		{"database tool of an unnamed pool", DatabaseCommand(t.Context(), "", "env"), slices.Concat(common, postgres, []string{"PGAPPNAME=inherited"}), withheld},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := toolEnvironment(t, tc.cmd)
			for _, entry := range append(tc.want, "PATH="+os.Getenv("PATH")) {
				if !slices.Contains(got, entry) {
					t.Errorf("%s does not reach the tool", entry)
				}
			}
			for _, entry := range tc.not {
				if slices.Contains(got, entry) {
					t.Errorf("%s reaches the tool", entry)
				}
			}
		})
	}
}

// noSecret lists the variables of the configuration that a tool may see. Name
// a new variable of config.go here only if its value is no secret.
const noSecret = `
APP_NAME APP_URL BACKGROUND_JOB_REPORT_RETENTION_DAYS BACKGROUND_JOB_RETENTION_DAYS BOOTSTRAP_ADMIN_EMAIL BOOTSTRAP_ADMIN_USER BROUTER_PROFILES_DIR
BROUTER_SEGMENTS_DIR BROUTER_URL DEM_DATA_DIR DEV_AUTH EXPORTS_BASE_PATH FRONTEND_STATIC_DIR FRONTEND_URL GARAGE_BUCKET GARAGE_ENDPOINT
GDPR_ARTIFACT_BACKEND GDPR_ARTIFACT_LOCAL_MIN_FREE_BYTES GDPR_ARTIFACT_LOCAL_QUOTA_BYTES GDPR_ARTIFACT_S3_QUOTA_BYTES GDPR_ARTIFACT_USER_ACTIVE_BYTES
GDPR_EXPORT_MULTIPART_THRESHOLD_BYTES GDPR_EXPORT_PART_TARGET_BYTES GDPR_EXPORT_PART_WARN_BYTES GDPR_IMPORT_STAGING_QUOTA_BYTES
GDPR_MULTIPART_MAX_PARTS GOOGLE_CLIENT_ID HOTFOLDER_ENABLED HOTFOLDER_MODE HOTFOLDER_PATH HOTFOLDER_USER_ID IMPORTS_BASE_PATH IMPORT_ALLOWED_DIRS
LIBRARY_BASE_PATH LIBRARY_SYNC_AUTO_IMPORT LIBRARY_SYNC_ENABLED LISTEN_ADDR LLM_ALLOWED_ENDPOINTS LLM_CONTEXT_WINDOW MAP_PROXY_ALLOWED_ENDPOINTS
MARTIN_URL MAX_UPLOAD_SIZE MAX_USER_STORAGE_BYTES ML_SERVICE_URL MOBILE_REDIRECT_URI OFFLINE_MAP_DIR OFFLINE_MAP_STORE OFFLINE_MAP_UPSTREAM_URL
OSM_DATA_DIR REGISTRATION_MODE ROUTING_GRAPH_PATH S3_BUCKET S3_BUCKET_ACTIVITY S3_BUCKET_EXPORTS S3_BUCKET_IMPORTS S3_BUCKET_MEDIA
S3_BUCKET_OFFLINE_MAP S3_ENDPOINT S3_EXPORTS_PREFIX S3_FORCE_PATH_STYLE S3_IMPORTS_PREFIX S3_REGION SHADOW_FS_BASE_PATH SKADIA_ACCOUNT_MODE SKADIA_ALLOW_STORAGE_MISMATCH
SKADIA_DEPLOYMENT_PROFILE SKADIA_GEOSEARCH_ONLINE_URL SKADIA_OSM_INDEX_MAINTENANCE SKADIA_REPLICA_COUNT SKADIA_S3_PROVIDER SKADIA_SHARED_STORAGE
SKADIA_STORAGE_MODE SKADIA_TASK_VOLUMES SKADIA_TASK_WORKER SMTP_FROM SMTP_HOST SMTP_PORT SMTP_TLS SMTP_USERNAME STORAGE_BACKEND STRAVA_CLIENT_ID
TILES_DIR TRUSTED_PROXY_CIDRS WEBHOOK_ALLOWED_ENDPOINTS
`

// Every variable the configuration reads is either withheld from the tools or
// known to hold no secret.
func TestConfiguredSecretsAreCredentials(t *testing.T) {
	open := map[string]bool{}
	for name := range strings.FieldsSeq(noSecret) {
		open[name] = false
	}
	for path, read := range map[string]*regexp.Regexp{
		// Any call with the name of a variable, whichever function reads it.
		"../config/config.go":    regexp.MustCompile(`(\w+)\("([A-Z][A-Z0-9_]+)"`),
		"../secretstore/ring.go": regexp.MustCompile(`(get)\("([A-Z0-9_]+)"\)`),
	} {
		source, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		found := read.FindAllStringSubmatch(string(source), -1)
		if len(found) < 2 {
			t.Fatalf("%s: found no variables", path)
		}
		for _, match := range found {
			reader, name := match[1], match[2]
			_, listed := open[name]
			secret := credential.MatchString(name) && credential.MatchString(name+"_FILE")
			if listed {
				open[name] = true
			}
			if secret == listed || listed && (reader == "getSecret" || reader == "get") {
				t.Errorf("%s: a secret must match credential, any other variable must be in noSecret", name)
			}
		}
	}
	for name, read := range open {
		if !read {
			t.Errorf("noSecret lists %s, which the configuration does not read", name)
		}
	}
}
