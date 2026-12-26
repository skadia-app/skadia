package migrations_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

const notificationRequestTopic = "notification_request_reads"

func notificationMigrationTx(t *testing.T) pgx.Tx {
	t.Helper()
	tx, err := testdb.OpenOwn(t).Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func notificationMigrationExec(t *testing.T, tx pgx.Tx, sql string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func notificationMigrationTrue(t *testing.T, tx pgx.Tx, sql string, args ...any) {
	t.Helper()
	var ok bool
	if err := tx.QueryRow(t.Context(), sql, args...).Scan(&ok); err != nil || !ok {
		t.Fatalf("notification migration assertion failed: %v (%v)", ok, err)
	}
}

// Normalize ACL representation, retaining owner, flags, policy definitions,
// comments and the shared request rollback state, but not recreated policy OIDs.
func notificationMigrationState(t *testing.T, tx pgx.Tx) string {
	t.Helper()
	var state string
	if err := tx.QueryRow(t.Context(), `SELECT jsonb_build_object(
		'owner', pg_get_userbyid(c.relowner),
		'rls', c.relrowsecurity, 'force', c.relforcerowsecurity,
		'comment', obj_description(c.oid,'pg_class'),
		'acl', (SELECT jsonb_agg(to_jsonb(g) ORDER BY g.grantee,g.grantor,g.privilege_type)
			FROM aclexplode(COALESCE(c.relacl,acldefault('r',c.relowner))) g),
		'columns', (SELECT jsonb_agg(jsonb_build_array(a.attname,
			(SELECT jsonb_agg(to_jsonb(g) ORDER BY g.grantee,g.grantor,g.privilege_type)
				FROM aclexplode(a.attacl) g)) ORDER BY a.attnum)
			FROM pg_attribute a WHERE a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped),
		'policies', (SELECT jsonb_agg(jsonb_build_object(
			'name',p.polname,'command',p.polcmd,'permissive',p.polpermissive,
			'roles',p.polroles,'using',pg_get_expr(p.polqual,p.polrelid),
			'check',pg_get_expr(p.polwithcheck,p.polrelid),'comment',obj_description(p.oid,'pg_policy'))
			ORDER BY p.polname) FROM pg_policy p WHERE p.polrelid=c.oid),
		'request_state', (SELECT jsonb_agg(to_jsonb(s) ORDER BY s.relation_name)
			FROM public.skadia_previous_request_rls s)
		)::text FROM pg_class c WHERE c.oid='public.notifications'::regclass`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

// Exactly the eight direct read grants belong to this topic. Checking only
// has_table_privilege(SELECT) would miss unrelated rights such as TRUNCATE.
func notificationMigrationReadGrants(t *testing.T, tx pgx.Tx, priorIDGrantOption bool, unrelatedBefore string) {
	t.Helper()
	notificationMigrationTrue(t, tx, `WITH request_role AS (
		SELECT public.skadia_db_role('skadia_request')::regrole::oid AS oid
	), actual AS (
		SELECT a.attname::text AS col, g.privilege_type, g.is_grantable
		FROM pg_attribute a CROSS JOIN LATERAL aclexplode(a.attacl) g
		WHERE a.attrelid='public.notifications'::regclass
			AND a.attnum>0 AND NOT a.attisdropped
			AND g.grantee=(SELECT oid FROM request_role)
	), expected AS (
		SELECT col, 'SELECT'::text AS privilege_type, col='id' AND $1::boolean AS is_grantable
		FROM unnest(ARRAY['id','user_id','category','title','body','data','read','created_at']) col
	)
	SELECT NOT EXISTS (
		SELECT FROM pg_class c CROSS JOIN LATERAL aclexplode(c.relacl) g
		WHERE c.oid='public.notifications'::regclass
			AND g.grantee=(SELECT oid FROM request_role)
	) AND NOT EXISTS (
		(SELECT * FROM actual EXCEPT ALL SELECT * FROM expected)
		UNION ALL
		(SELECT * FROM expected EXCEPT ALL SELECT * FROM actual)
	)`, priorIDGrantOption)
	if after := notificationMigrationUnrelatedGrants(t, tx); after != unrelatedBefore {
		t.Fatal("notification migration changed another role's permissions")
	}
}

func notificationMigrationUnrelatedGrants(t *testing.T, tx pgx.Tx) string {
	t.Helper()
	var state string
	if err := tx.QueryRow(t.Context(), `SELECT jsonb_build_object(
		'table', (SELECT jsonb_agg(to_jsonb(g) ORDER BY g.grantee,g.grantor,g.privilege_type)
			FROM aclexplode(COALESCE(c.relacl,acldefault('r',c.relowner))) g),
		'columns', (SELECT jsonb_agg(jsonb_build_array(a.attname,
			(SELECT jsonb_agg(to_jsonb(g) ORDER BY g.grantee,g.grantor,g.privilege_type)
				FROM aclexplode(a.attacl) g
				WHERE g.grantee<>public.skadia_db_role('skadia_request')::regrole::oid))
			ORDER BY a.attnum) FROM pg_attribute a
			WHERE a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped)
		)::text FROM pg_class c WHERE c.oid='public.notifications'::regclass`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func notificationMigrationRows(t *testing.T, tx pgx.Tx, ids []string) string {
	t.Helper()
	var rows string
	if err := tx.QueryRow(t.Context(), `SELECT COALESCE(jsonb_agg(to_jsonb(n) ORDER BY n.id),'[]'::jsonb)::text
		FROM public.notifications n WHERE n.id=ANY($1::uuid[])`, ids).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func notificationMigrationFixture(t *testing.T, tx pgx.Tx) (first, second string, ids []string) {
	t.Helper()
	first, second = uuid.NewString(), uuid.NewString()
	for _, account := range []string{first, second} {
		notificationMigrationExec(t, tx, `INSERT INTO public.users(id,username,registration_source)
			VALUES($1,$1::uuid::text,'test')`, account)
	}
	for i, row := range [][3]string{
		{first, "allowed", "visible"},
		{first, "allowed", "hidden"},
		{first, "other", "visible"},
		{second, "allowed", "visible"},
	} {
		id := uuid.NewString()
		ids = append(ids, id)
		notificationMigrationExec(t, tx, `INSERT INTO public.notifications
			(id,user_id,category,title,body,data,read,created_at)
			VALUES($1,$2,$3,$4,'synthetic body','{"synthetic":true}'::jsonb,false,
				TIMESTAMPTZ '2026-01-02 03:04:00+00' + $5::integer * INTERVAL '1 second')`,
			id, row[0], row[1], row[2], i)
	}
	return first, second, ids
}

// No redundant user_id predicate: this must exercise the installed row policy,
// not hide a missing boundary behind the test's own WHERE clause.
func notificationMigrationVisible(t *testing.T, tx pgx.Tx, account string, want ...string) {
	t.Helper()
	scope, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer scope.Rollback(t.Context())
	testdb.SetRequestAccount(t, scope, account)
	var got string
	if err := scope.QueryRow(t.Context(), `SELECT COALESCE(string_agg(id::text,',' ORDER BY id),'')
		FROM public.notifications`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	want = slices.Clone(want)
	slices.Sort(want)
	if got != strings.Join(want, ",") {
		t.Fatalf("visible notification IDs = %q, want %q", got, strings.Join(want, ","))
	}
}

// Keep the actual standard login unchanged, as NewForWorker does. Invoke
// the keyed producer and admin failure producer twice to exercise the real
// deduplication SELECT and INSERT. This is not a new network-login test.
func notificationMigrationProducer(t *testing.T, tx pgx.Tx, admin, user string) {
	t.Helper()
	scope, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer scope.Rollback(t.Context())
	notificationMigrationExec(t, scope, "UPDATE public.users SET is_admin=true WHERE id=$1", admin)
	notificationMigrationTrue(t, scope, `SELECT current_user=session_user
		AND current_user=pg_get_userbyid(relowner)
		AND COALESCE(current_setting('app.current_user_id',true),'')=''
		FROM pg_class WHERE oid='public.notifications'::regclass`)
	key := "synthetic_notification_" + uuid.NewString()
	if err := database.NotifyUserKeyed(t.Context(), scope, user, "job", "Synthetic", "", key, nil); err != nil {
		t.Fatalf("existing keyed producer: %v", err)
	}
	for range 2 {
		if err := database.NotifyAdminsOfSystemJobFailure(t.Context(), scope, key, nil, "synthetic failure"); err != nil {
			t.Fatalf("existing admin producer: %v", err)
		}
	}
	notificationMigrationTrue(t, scope, `SELECT count(*)=1 FROM public.notifications
		WHERE user_id=$1 AND data->'params'->>'jobType'=$2 AND data->'params'->'system'='true'::jsonb`, admin, key)
	notificationMigrationTrue(t, scope, `SELECT count(*)=1 FROM public.notifications
		WHERE user_id=$1 AND data->>'key'=$2`, user, key)
	tag, err := scope.Exec(t.Context(), `UPDATE public.notifications SET read=true
		WHERE user_id=$1 AND data->>'key'=$2`, user, key)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("existing mark-read rights: %v (%v)", tag, err)
	}
	tag, err = scope.Exec(t.Context(), `DELETE FROM public.notifications
		WHERE user_id=$1 AND data->>'key'=$2`, user, key)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("existing deletion rights: %v (%v)", tag, err)
	}
}

func notificationMigrationRefusal(t *testing.T, tx pgx.Tx, sql string) {
	t.Helper()
	before := notificationMigrationState(t, tx)
	attempt, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, failure := attempt.Exec(t.Context(), sql)
	if err := attempt.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	var pgErr *pgconn.PgError
	if !errors.As(failure, &pgErr) || pgErr.Code != "P0001" ||
		!strings.Contains(strings.ToLower(pgErr.Message), "notification") {
		t.Fatalf("expected a notification-specific deliberate refusal, got %v", failure)
	}
	if after := notificationMigrationState(t, tx); after != before {
		t.Fatal("refused migration changed notification security or saved prior state")
	}
}

func TestMigration_NotificationRequestReads_RoundTripAndProducers(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, notificationRequestTopic)
	tx := notificationMigrationTx(t)
	notificationMigrationExec(t, tx, down)
	notificationMigrationTrue(t, tx, `SELECT NOT relrowsecurity AND NOT relforcerowsecurity
		AND NOT EXISTS(SELECT FROM pg_policy WHERE polrelid='public.notifications'::regclass)
		FROM pg_class WHERE oid='public.notifications'::regclass`)
	first, second, ids := notificationMigrationFixture(t, tx)
	before, rows := notificationMigrationState(t, tx), notificationMigrationRows(t, tx, ids)
	unrelatedBefore := notificationMigrationUnrelatedGrants(t, tx)
	notificationMigrationProducer(t, tx, first, second)
	notificationMigrationExec(t, tx, up)
	installed := notificationMigrationState(t, tx)
	notificationMigrationReadGrants(t, tx, false, unrelatedBefore)
	notificationMigrationTrue(t, tx, `SELECT relrowsecurity AND NOT relforcerowsecurity
		FROM pg_class WHERE oid='public.notifications'::regclass`)
	// The fresh bootstrap adds exactly one permissive and one restrictive
	// SELECT policy for Request only, never PUBLIC or a write/ALL policy.
	notificationMigrationTrue(t, tx, `SELECT count(*)=2
		AND count(*) FILTER(WHERE polcmd='r' AND
			polroles=ARRAY[public.skadia_db_role('skadia_request')::regrole::oid])=2
		AND count(*) FILTER(WHERE polpermissive)=1
		AND count(*) FILTER(WHERE NOT polpermissive)=1
		FROM pg_policy WHERE polrelid='public.notifications'::regclass`)
	notificationMigrationVisible(t, tx, first, ids[:3]...)
	notificationMigrationVisible(t, tx, second, ids[3])
	notificationMigrationVisible(t, tx, first, ids[:3]...)
	notificationMigrationVisible(t, tx, "")
	notificationMigrationProducer(t, tx, first, second)
	notificationMigrationExec(t, tx, down)
	if after := notificationMigrationState(t, tx); after != before {
		t.Fatal("downgrade did not restore original notification permissions")
	}
	if notificationMigrationRows(t, tx, ids) != rows {
		t.Fatal("migration changed existing notification rows")
	}
	notificationMigrationProducer(t, tx, first, second)
	notificationMigrationExec(t, tx, up)
	if after := notificationMigrationState(t, tx); after != installed {
		t.Fatal("second upgrade changed the installed notification security shape")
	}
	notificationMigrationVisible(t, tx, first, ids[:3]...)
}

func TestMigration_NotificationRequestReads_PreservesProtectedConfigurations(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, notificationRequestTopic)
	for _, kind := range []string{"narrower", "restrictive only", "no policy", "unrelated policy"} {
		t.Run(kind, func(t *testing.T) {
			tx := notificationMigrationTx(t)
			notificationMigrationExec(t, tx, down)
			first, second, ids := notificationMigrationFixture(t, tx)
			notificationMigrationExec(t, tx, "ALTER TABLE public.notifications ENABLE ROW LEVEL SECURITY")
			var role string
			if err := tx.QueryRow(t.Context(), "SELECT public.skadia_db_role('skadia_request')").Scan(&role); err != nil {
				t.Fatal(err)
			}
			// Existing permissions, including grant option, are not owned by this migration.
			notificationMigrationExec(t, tx, "GRANT SELECT(id) ON public.notifications TO "+
				pgx.Identifier{role}.Sanitize()+" WITH GRANT OPTION")
			if kind == "narrower" || kind == "restrictive only" {
				notificationMigrationExec(t, tx, `CREATE POLICY synthetic_notification_restrictive
					ON public.notifications AS RESTRICTIVE FOR SELECT TO PUBLIC USING(title <> 'hidden')`)
			}
			if kind == "narrower" {
				notificationMigrationExec(t, tx, `CREATE POLICY synthetic_notification_permissive
					ON public.notifications FOR SELECT TO PUBLIC USING(category = 'allowed')`)
			}
			if kind == "unrelated policy" {
				var other string
				if err := tx.QueryRow(t.Context(), "SELECT public.skadia_db_role('skadia_sql_agent')").Scan(&other); err != nil {
					t.Fatal(err)
				}
				notificationMigrationTrue(t, tx, `SELECT NOT pg_has_role($1::name,$2::name,'USAGE')`, role, other)
				notificationMigrationExec(t, tx, "CREATE POLICY synthetic_notification_unrelated ON public.notifications "+
					"FOR SELECT TO "+pgx.Identifier{other}.Sanitize()+" USING(true)")
			}
			var permissiveBefore int
			if err := tx.QueryRow(t.Context(), `SELECT count(*) FROM pg_policy
				WHERE polrelid='public.notifications'::regclass AND polpermissive`).Scan(&permissiveBefore); err != nil {
				t.Fatal(err)
			}
			before, rows := notificationMigrationState(t, tx), notificationMigrationRows(t, tx, ids)
			unrelatedBefore := notificationMigrationUnrelatedGrants(t, tx)
			notificationMigrationExec(t, tx, up)
			// The pre-existing id grant option must remain while these reads are active;
			// every added column is SELECT-only and not grantable.
			notificationMigrationReadGrants(t, tx, true, unrelatedBefore)
			// No new permissive policy may open an already-protected table.
			notificationMigrationTrue(t, tx, `SELECT count(*)=$1 FROM pg_policy
				WHERE polrelid='public.notifications'::regclass AND polpermissive`, permissiveBefore)
			if kind == "narrower" {
				notificationMigrationVisible(t, tx, first, ids[0])
				notificationMigrationVisible(t, tx, second, ids[3])
			} else {
				notificationMigrationVisible(t, tx, first)
				notificationMigrationVisible(t, tx, second)
			}
			notificationMigrationVisible(t, tx, "")
			notificationMigrationProducer(t, tx, first, second)
			notificationMigrationExec(t, tx, down)
			if notificationMigrationState(t, tx) != before || notificationMigrationRows(t, tx, ids) != rows {
				t.Fatal("downgrade lost protected notification policy, grant or rows")
			}
			notificationMigrationExec(t, tx, up)
		})
	}
}

func TestMigration_NotificationRequestReads_RefusesDormantConfiguration(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, notificationRequestTopic)
	for _, kind := range []string{"policy", "table select", "column select", "insert", "force"} {
		t.Run(kind, func(t *testing.T) {
			tx := notificationMigrationTx(t)
			notificationMigrationExec(t, tx, down)
			notificationMigrationTrue(t, tx, `SELECT NOT relrowsecurity AND NOT relforcerowsecurity
				FROM pg_class WHERE oid='public.notifications'::regclass`)
			var legacy string
			if err := tx.QueryRow(t.Context(), "SELECT public.skadia_db_role('skadia_readonly')").Scan(&legacy); err != nil {
				t.Fatal(err)
			}
			role := pgx.Identifier{legacy}.Sanitize()
			change := map[string]string{
				"policy":        `CREATE POLICY synthetic_notification_dormant ON public.notifications FOR SELECT TO PUBLIC USING(false)`,
				"table select":  "GRANT SELECT ON public.notifications TO " + role,
				"column select": "GRANT SELECT(id) ON public.notifications TO " + role,
				"insert":        "GRANT INSERT ON public.notifications TO " + role,
				"force":         "ALTER TABLE public.notifications FORCE ROW LEVEL SECURITY",
			}[kind]
			notificationMigrationExec(t, tx, change)
			notificationMigrationRefusal(t, tx, up)
		})
	}
}

func TestMigration_NotificationRequestReads_RefusesOwnedDrift(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, notificationRequestTopic)
	for _, protected := range []bool{false, true} {
		for _, kind := range []string{"grant option", "owned policy", "force", "later policy", "later grant"} {
			// Disabling RLS after these independent additions would change
			// access. On an already-protected table, preserving them may be safe.
			if protected && (kind == "later policy" || kind == "later grant") {
				continue
			}
			t.Run(map[bool]string{false: "unprotected", true: "protected"}[protected]+"/"+kind, func(t *testing.T) {
				tx := notificationMigrationTx(t)
				notificationMigrationExec(t, tx, down)
				if protected {
					notificationMigrationExec(t, tx, "ALTER TABLE public.notifications ENABLE ROW LEVEL SECURITY")
					notificationMigrationExec(t, tx, `CREATE POLICY synthetic_notification_existing
						ON public.notifications FOR SELECT TO PUBLIC USING(true)`)
				}
				var names []string
				if err := tx.QueryRow(t.Context(), `SELECT COALESCE(array_agg(polname::text),ARRAY[]::text[])
					FROM pg_policy WHERE polrelid='public.notifications'::regclass`).Scan(&names); err != nil {
					t.Fatal(err)
				}
				notificationMigrationExec(t, tx, up)
				var role string
				if err := tx.QueryRow(t.Context(), "SELECT public.skadia_db_role('skadia_request')").Scan(&role); err != nil {
					t.Fatal(err)
				}
				switch kind {
				case "grant option":
					notificationMigrationExec(t, tx, "GRANT SELECT(title) ON public.notifications TO "+
						pgx.Identifier{role}.Sanitize()+" WITH GRANT OPTION")
				case "owned policy":
					var added []string
					if err := tx.QueryRow(t.Context(), `SELECT COALESCE(array_agg(polname::text),ARRAY[]::text[])
						FROM pg_policy WHERE polrelid='public.notifications'::regclass
						AND polname::text<>ALL($1::text[]) AND NOT polpermissive AND polcmd='r'
						AND polroles=ARRAY[$2::name::regrole::oid]`, names, role).Scan(&added); err != nil {
						t.Fatal(err)
					}
					if len(added) != 1 {
						t.Fatalf("expected one new account restriction, found %v", added)
					}
					notificationMigrationExec(t, tx, "ALTER POLICY "+pgx.Identifier{added[0]}.Sanitize()+
						" ON public.notifications USING(false)")
				case "force":
					notificationMigrationExec(t, tx, "ALTER TABLE public.notifications FORCE ROW LEVEL SECURITY")
				case "later policy":
					notificationMigrationExec(t, tx, `CREATE POLICY synthetic_notification_later
						ON public.notifications AS RESTRICTIVE FOR SELECT TO PUBLIC USING(false)`)
				case "later grant":
					var other string
					if err := tx.QueryRow(t.Context(), "SELECT public.skadia_db_role('skadia_readonly')").Scan(&other); err != nil {
						t.Fatal(err)
					}
					notificationMigrationExec(t, tx, "GRANT SELECT ON public.notifications TO "+
						pgx.Identifier{other}.Sanitize())
				}
				notificationMigrationRefusal(t, tx, down)
			})
		}
	}
}

// A forced non-bypass owner may inherit Request while its own permissive
// policy permits producer reads and WHERE-based writes without an account GUC.
// This fixture uses SET ROLE deliberately; the stock producer test above still
// verifies the unchanged real owner login without forcing an identity.
func TestMigration_NotificationRequestReads_RefusesForcedInheritedOwnerReads(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, notificationRequestTopic)
	tx := notificationMigrationTx(t)
	notificationMigrationExec(t, tx, down)
	first, _, ids := notificationMigrationFixture(t, tx)
	var request string
	if err := tx.QueryRow(t.Context(), "SELECT public.skadia_db_role('skadia_request')").Scan(&request); err != nil {
		t.Fatal(err)
	}
	ownerName := "skadia_test_notif_owner_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	owner := pgx.Identifier{ownerName}.Sanitize()
	notificationMigrationExec(t, tx, "CREATE ROLE "+owner+" NOLOGIN NOSUPERUSER NOBYPASSRLS INHERIT")
	notificationMigrationExec(t, tx, "GRANT USAGE,CREATE ON SCHEMA public TO "+owner)
	notificationMigrationExec(t, tx, "GRANT "+pgx.Identifier{request}.Sanitize()+" TO "+owner+" WITH INHERIT TRUE")
	notificationMigrationExec(t, tx, "ALTER TABLE public.notifications OWNER TO "+owner)
	notificationMigrationExec(t, tx, "ALTER TABLE public.notifications ENABLE ROW LEVEL SECURITY")
	notificationMigrationExec(t, tx, "ALTER TABLE public.notifications FORCE ROW LEVEL SECURITY")
	notificationMigrationExec(t, tx, "CREATE POLICY synthetic_notification_owner ON public.notifications "+
		"FOR ALL TO "+owner+" USING(true) WITH CHECK(true)")
	notificationMigrationTrue(t, tx, `SELECT c.relrowsecurity AND c.relforcerowsecurity
		AND NOT (r.rolsuper OR r.rolbypassrls) AND r.rolname=$1
		AND pg_has_role(r.oid,$2::name::regrole,'USAGE')
		FROM pg_class c JOIN pg_roles r ON r.oid=c.relowner
		WHERE c.oid='public.notifications'::regclass`, ownerName, request)

	checkOwner := func() {
		t.Helper()
		producer, err := tx.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer producer.Rollback(context.Background())
		notificationMigrationExec(t, producer, "SET LOCAL ROLE "+owner)
		notificationMigrationTrue(t, producer, `SELECT current_user=$1
			AND COALESCE(current_setting('app.current_user_id',true),'')=''`, ownerName)
		notificationMigrationTrue(t, producer, `SELECT count(*)=4
			FROM public.notifications WHERE id=ANY($1::uuid[])`, ids)
		// Exact SQL shape of MarkRead and DeleteNotification: SELECT policy
		// coverage is required for the ownership predicates, not just UPDATE/DELETE.
		tag, err := producer.Exec(t.Context(),
			"UPDATE notifications SET read = true WHERE id = $1 AND user_id = $2", ids[0], first)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("forced owner mark-read before/after refusal: %v (%v)", tag, err)
		}
		tag, err = producer.Exec(t.Context(),
			"DELETE FROM notifications WHERE id = $1 AND user_id = $2", ids[0], first)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("forced owner delete before/after refusal: %v (%v)", tag, err)
		}
	}
	checkOwner()
	before, rows := notificationMigrationState(t, tx), notificationMigrationRows(t, tx, ids)
	attempt, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, failure := attempt.Exec(t.Context(), up)
	if err := attempt.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	var pgErr *pgconn.PgError
	if !errors.As(failure, &pgErr) || pgErr.Code != "P0001" ||
		pgErr.Message != "Cannot scope notification reads: forced owner inherits the request role and has a read policy" {
		t.Fatalf("expected the forced inherited-owner read refusal, got %v", failure)
	}
	if notificationMigrationState(t, tx) != before || notificationMigrationRows(t, tx, ids) != rows {
		t.Fatal("forced-owner refusal changed notification security or rows")
	}
	checkOwner()
}

// Existing non-owner producers are distinct from both the ordinary bypassing
// owner and Request itself. Inheriting Request must not silently filter their
// existing read policies; roles that do not inherit it and pure INSERT remain
// supported. All role/catalog changes are contained in the fixture transaction.
func TestMigration_NotificationRequestReads_NonOwnerProducerTopology(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, notificationRequestTopic)
	for _, kind := range []string{"inherited reads", "independent reads", "non-inherited reads", "inherited insert only"} {
		t.Run(kind, func(t *testing.T) {
			tx := notificationMigrationTx(t)
			notificationMigrationExec(t, tx, down)
			first, _, ids := notificationMigrationFixture(t, tx)
			var request string
			if err := tx.QueryRow(t.Context(), "SELECT public.skadia_db_role('skadia_request')").Scan(&request); err != nil {
				t.Fatal(err)
			}
			roleName := "skadia_test_notif_producer_" + strings.ReplaceAll(uuid.NewString(), "-", "")
			role := pgx.Identifier{roleName}.Sanitize()
			notificationMigrationExec(t, tx, "CREATE ROLE "+role+" NOLOGIN NOSUPERUSER NOBYPASSRLS INHERIT")
			notificationMigrationExec(t, tx, "GRANT USAGE ON SCHEMA public TO "+role)
			if kind != "independent reads" {
				inherit := "TRUE"
				if kind == "non-inherited reads" {
					inherit = "FALSE"
				}
				notificationMigrationExec(t, tx, "GRANT "+pgx.Identifier{request}.Sanitize()+" TO "+role+" WITH INHERIT "+inherit)
			}
			notificationMigrationExec(t, tx, "ALTER TABLE public.notifications ENABLE ROW LEVEL SECURITY")
			insertOnly := kind == "inherited insert only"
			if insertOnly {
				notificationMigrationExec(t, tx, "GRANT INSERT ON public.notifications TO "+role)
				notificationMigrationExec(t, tx, "CREATE POLICY synthetic_notification_producer ON public.notifications FOR INSERT TO "+role+" WITH CHECK(true)")
			} else {
				notificationMigrationExec(t, tx, "GRANT SELECT,INSERT,UPDATE,DELETE ON public.notifications TO "+role)
				notificationMigrationExec(t, tx, "CREATE POLICY synthetic_notification_producer ON public.notifications FOR ALL TO "+role+" USING(true) WITH CHECK(true)")
			}
			notificationMigrationTrue(t, tx, `SELECT c.relrowsecurity AND NOT c.relforcerowsecurity
				AND c.relowner<>r.oid AND NOT (r.rolsuper OR r.rolbypassrls)
				AND pg_has_role(r.oid,$2::name::regrole,'USAGE')=$3
				FROM pg_class c JOIN pg_roles r ON r.rolname=$1
				WHERE c.oid='public.notifications'::regclass`, roleName, request,
				kind == "inherited reads" || insertOnly)

			checkProducer := func() {
				t.Helper()
				producer, err := tx.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer producer.Rollback(context.Background())
				notificationMigrationExec(t, producer, "SET LOCAL ROLE "+role)
				notificationMigrationTrue(t, producer, `SELECT current_user=$1
					AND COALESCE(current_setting('app.current_user_id',true),'')=''`, roleName)
				key := "synthetic_notification_" + uuid.NewString()
				if err := database.NotifyUserKeyed(t.Context(), producer, first, "job", "Synthetic", "", key, nil); err != nil {
					t.Fatalf("non-owner keyed producer: %v", err)
				}
				if !insertOnly {
					notificationMigrationTrue(t, producer, `SELECT count(*)=4
						FROM public.notifications WHERE id=ANY($1::uuid[])`, ids)
					notificationMigrationTrue(t, producer, `SELECT EXISTS(
						SELECT FROM public.notifications WHERE user_id=$1 AND data->>'key'=$2)`, first, key)
					tag, err := producer.Exec(t.Context(), "UPDATE notifications SET read=true WHERE id=$1 AND user_id=$2", ids[0], first)
					if err != nil || tag.RowsAffected() != 1 {
						t.Fatalf("non-owner mark-read: %v (%v)", tag, err)
					}
					tag, err = producer.Exec(t.Context(), "DELETE FROM notifications WHERE id=$1 AND user_id=$2", ids[0], first)
					if err != nil || tag.RowsAffected() != 1 {
						t.Fatalf("non-owner deletion: %v (%v)", tag, err)
					}
				}
				// RESET ROLE checks actual insertion through the fixture owner;
				// INSERT-only callers need no extra read grant for this assertion.
				notificationMigrationExec(t, producer, "RESET ROLE")
				notificationMigrationTrue(t, producer, `SELECT count(*)=1 FROM public.notifications
					WHERE user_id=$1 AND data->>'key'=$2`, first, key)
			}
			checkProducer()
			before, rows := notificationMigrationState(t, tx), notificationMigrationRows(t, tx, ids)
			if kind == "inherited reads" {
				notificationMigrationRefusal(t, tx, up)
			} else {
				notificationMigrationExec(t, tx, up)
				checkProducer()
				notificationMigrationExec(t, tx, down)
			}
			if notificationMigrationState(t, tx) != before || notificationMigrationRows(t, tx, ids) != rows {
				t.Fatal("notification producer topology changed security or existing rows")
			}
			checkProducer()
		})
	}
}
