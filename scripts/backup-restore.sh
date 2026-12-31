#!/usr/bin/env bash
# Saves the database of a Skadia installation and restores it.
#
#   ./scripts/backup-restore.sh backup DIRECTORY
#   ./scripts/backup-restore.sh restore BACKUP
#
# "backup" creates a new directory below DIRECTORY, next to running services.
# The API image has to be the one that belongs to the database:
#   database.dump   the database, as a pg_dump archive
#   roles.sql       its database roles, without passwords
#   backup.info     the versions this backup needs
#
# "restore" needs a running postgres service in which the database is missing
# or empty, and the versions of backup.info. It refuses anything else before
# it changes something. To move to a newer version, restore first and update
# afterwards. The database keeps its name. The restore works on a database
# with a name of its own and renames it at the end, so an interrupted restore
# never looks like an installation: run the same command again. At last
# "api setup" sets the passwords of .env and completes logins and rights. The
# service api-setup sets those of the own logins of the services at the start.
#
# The backup holds private data and the password hashes of the accounts. Keep
# it in protected storage. What it does not hold is listed at the end.
# A restore runs the backup with all rights on the database server: restore
# only your own backups.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
umask 077

fail() {
    printf 'ERROR: %s\n' "$*" >&2
    exit 1
}

# The tools run in the container of the database: their version has to fit the
# server, and there they need no password.
postgres() {
    "$ROOT_DIR/scripts/compose.sh" exec -T postgres "$@"
}

# sql DATABASE [PSQL OPTION...] - runs the statements of the standard input.
sql() {
    local database="$1"
    shift
    postgres psql -X -q -A -t -v ON_ERROR_STOP=1 -U "$OWNER" -d "$database" "$@"
}

read_target() {
    # shellcheck disable=SC2016 # expanded in the container
    TARGET="$(postgres sh -c 'printf "%s\n" "$POSTGRES_USER" "$POSTGRES_DB"' < /dev/null)" ||
        fail "The database service does not answer. Start it with: ./scripts/compose.sh up -d postgres"
    { read -r OWNER && read -r DATABASE; } <<< "$TARGET"
}

# read_program OLDER - reads schema version and commit of the program in the
# API image. OLDER says what to do if the program does not know this query.
read_program() {
    local answer
    # Some older programs start the server on an unknown command. Without the
    # address of the database they stop instead.
    if ! answer="$("$ROOT_DIR/scripts/compose.sh" run --rm --no-deps -T -e DATABASE_URL= api /api setup -schema < /dev/null)"; then
        "$ROOT_DIR/scripts/compose.sh" run --rm --no-deps -T api true < /dev/null ||
            fail "The API image does not run. Build it with: ./scripts/compose.sh build api"
        fail "The program in the API image is too old for this script. $1"
    fi
    read -r PROGRAM_SCHEMA PROGRAM <<< "$answer"
}

show_missing_parts() {
    cat <<'TEXT'

Not part of this backup, save it separately:
  - The files of the accounts: "library", "exports" and "imports" below
    SKADIA_DATA_ROOT, or the S3 buckets. Without them original recordings,
    photos and documents are lost; the database only refers to them.
  - .env and the files its *_FILE settings name. Without ENCRYPTION_KEY and
    ENCRYPTION_KEY_PREVIOUS the passwords and keys stored in Skadia cannot be
    read any more and have to be entered again.
  - The files of maps, elevation and routing, which Skadia can load again.
    The tables made from them are part of the backup.
  - Settings that you made with ALTER DATABASE ... SET or
    ALTER ROLE ... IN DATABASE ... SET, and roles of your own.
TEXT
}

# The roles come from the comment that the migrations and the setup write on
# every role of this installation. Roles without it, such as those that an
# operator has added, are only listed.
ROLES="own AS (
    SELECT oid, rolname, rolcanlogin, rolinherit, rolconfig FROM pg_roles
     WHERE shobj_description(oid, 'pg_authid') = 'Skadia database role for ' || current_database()
), db AS (
    SELECT * FROM pg_database WHERE datname = current_database()
), added AS (
    SELECT DISTINCT r.oid, r.rolname FROM db, pg_shdepend d JOIN pg_roles r ON r.oid = d.refobjid
     WHERE d.refclassid = 'pg_authid'::regclass AND r.oid <> db.datdba AND r.oid NOT IN (SELECT oid FROM own)
       AND (d.dbid = db.oid OR d.dbid = 0 AND d.classid = 'pg_database'::regclass AND d.objid = db.oid)
)"

# :"database" is a variable of psql, so that the rights reach the database
# under the name it has during the restore.
write_roles() {
    sql "$DATABASE" <<SQL
WITH $ROLES, statements(step, name, statement) AS (
    SELECT 0, '', 'SET client_min_messages = warning;'
    UNION ALL
    SELECT 1, '', 'REVOKE CONNECT ON DATABASE :"database" FROM PUBLIC;'
    UNION ALL
    SELECT 2, rolname, format('DO \$\$ BEGIN CREATE ROLE %I; EXCEPTION WHEN duplicate_object THEN NULL; END \$\$;', rolname) FROM own
    UNION ALL
    SELECT 3, rolname, format('ALTER ROLE %I %s %s;', rolname, CASE WHEN rolcanlogin THEN 'LOGIN' ELSE 'NOLOGIN' END,
        CASE WHEN rolinherit THEN 'INHERIT' ELSE 'NOINHERIT' END) FROM own
    UNION ALL
    SELECT 3, rolname, format('COMMENT ON ROLE %I IS %L;', rolname, shobj_description(oid, 'pg_authid')) FROM own
    UNION ALL
    -- A search path is a list of names that are quoted where needed.
    SELECT 3, rolname, format(CASE WHEN c LIKE 'search_path=%' THEN 'ALTER ROLE %I SET %I = %s;' ELSE 'ALTER ROLE %I SET %I = %L;' END,
        rolname, split_part(c, '=', 1), substr(c, strpos(c, '=') + 1))
      FROM own, unnest(rolconfig) c
    UNION ALL
    SELECT 4, m.rolname, format('GRANT %I TO %I WITH INHERIT %s, SET %s, ADMIN %s;', g.rolname, m.rolname,
        a.inherit_option::text, a.set_option::text, a.admin_option::text)
      FROM pg_auth_members a JOIN own g ON g.oid = a.roleid JOIN own m ON m.oid = a.member
    UNION ALL
    -- PUBLIC cannot connect, so each login gets a right of its own.
    SELECT 5, r.rolname, format('GRANT %s ON DATABASE :"database" TO %I;', privilege, r.rolname)
      FROM db, (SELECT oid, rolname FROM own WHERE rolcanlogin UNION SELECT oid, rolname FROM added) r,
        unnest(ARRAY['CONNECT', 'CREATE']) privilege
     WHERE has_database_privilege(r.oid, db.oid, privilege)
)
SELECT statement FROM statements ORDER BY step, name, statement;
SQL
}

write_info() {
    local image
    # shellcheck disable=SC2016 # expanded in the container
    image="$(postgres sh -c '[ -r /.image_config ] && . /.image_config; echo "${RELEASE_URL:-unknown} ${BUILD_DATE:-}"' < /dev/null)"
    printf 'program=%s\nimage=%s\n' "$PROGRAM" "$image"
    sql "$DATABASE" <<SQL
WITH $ROLES
SELECT 'database=' || datname || E'\nowner=' || pg_get_userbyid(datdba) FROM db
UNION ALL SELECT 'postgres=' || current_setting('server_version_num')::int / 10000
UNION ALL SELECT 'schema=' || max(version) FROM schema_migrations HAVING NOT bool_or(dirty)
UNION ALL (SELECT 'extension=' || extname || ' ' || extversion || ' ' || extnamespace::regnamespace
    FROM pg_extension WHERE extname <> 'plpgsql' ORDER BY oid)
UNION ALL (SELECT 'role=' || rolname FROM added ORDER BY rolname);
SQL
}

backup() {
    local target="$1" partial schema
    read_target
    # A backup needs a program that can restore it.
    read_program "Update first (./scripts/compose.sh up -d --build), then save the database with this script. To save it before the update, use: ./scripts/compose.sh exec -T postgres pg_dump -U $OWNER -Fc $DATABASE > FILE"
    target="$target/skadia-$(date -u +%Y%m%dT%H%M%SZ)"
    partial="$target.partial"
    [ ! -e "$target" ] || fail "$target exists."
    mkdir -p "$(dirname "$target")"
    mkdir "$partial"
    # shellcheck disable=SC2064 # the name of this backup
    trap "rm -rf -- $(printf %q "$partial")" EXIT

    write_info > "$partial/backup.info"
    grep -q '^schema=' "$partial/backup.info" ||
        fail "The last schema migration has not finished, so this database cannot be restored. Start the API and solve the reported problem first."
    schema="$(sed -n 's/^schema=//p' "$partial/backup.info")"
    [ "$schema" = "$PROGRAM_SCHEMA" ] ||
        fail "The database has schema version $schema, the program in the API image has schema version $PROGRAM_SCHEMA. Only a program with the same version can restore a backup. If the image is newer, start it once (./scripts/compose.sh up -d); if it is older, build the version that the database belongs to."
    write_roles > "$partial/roles.sql"
    echo "Saving the database $DATABASE ..."
    postgres pg_dump -U "$OWNER" -d "$DATABASE" -Fc < /dev/null > "$partial/database.dump"
    [ "$(write_info)" = "$(cat "$partial/backup.info")" ] ||
        fail "The versions of the installation have changed during the backup. Start it again."
    mv "$partial" "$target"
    echo "Saved in $target"
    show_missing_parts
}

# info KEY - prints the values of KEY in the backup, one per line.
info() {
    sed -n "s/^$1=//p" "$BACKUP/backup.info"
}

check_versions() {
    local source found name version schema_name
    [ "$(info database)" = "$DATABASE" ] ||
        fail "This backup is from the database $(info database), this installation uses $DATABASE. A backup keeps the name of its database."
    [ "$(info owner)" = "$OWNER" ] ||
        fail "The database of this backup belongs to the login $(info owner), this installation uses $OWNER. Set up the database service with that login."
    found="$(sql postgres <<< "SELECT current_setting('server_version_num')::int / 10000")"
    [ "$(info postgres)" = "$found" ] ||
        fail "This backup needs PostgreSQL $(info postgres), the database service runs $found. Image of the backup: $(info image)"
    while read -r name version schema_name; do
        found="$(sql postgres -v name="$name" -v version="$version" \
            <<< "SELECT count(*) FROM pg_available_extension_versions WHERE name = :'name' AND version = :'version'")"
        [ "$found" = 1 ] ||
            fail "This backup needs version $version of the extension $name, which the database service does not have. Image of the backup: $(info image)"
    done < <(info extension)
    while read -r name; do
        found="$(sql postgres -v name="$name" <<< "SELECT count(*) FROM pg_roles WHERE rolname = :'name'")"
        [ "$found" = 1 ] ||
            fail "The database gives rights to the role $name, which is not part of Skadia and is missing here. Create it, then run this script again."
    done < <(info role)
    source="commit $(info program)"
    [ "$source" != "commit unknown" ] || source="a commit whose newest migration has this number"
    source="This backup needs a program with schema version $(info schema). Check out $source, build the image (./scripts/compose.sh build api), restore, and update afterwards."
    read_program "$source"
    [ "$(info schema)" = "$PROGRAM_SCHEMA" ] || fail "The program in the API image has schema version $PROGRAM_SCHEMA. $source"
}

require_empty_database() {
    local tables
    [ "$(sql postgres -v name="$DATABASE" <<< "SELECT count(*) FROM pg_database WHERE datname = :'name'")" = 1 ] || return 0
    tables="$(sql "$DATABASE" <<'SQL'
SELECT count(*) FROM pg_class c WHERE relnamespace = 'public'::regnamespace AND relkind IN ('r', 'p')
   AND NOT EXISTS (SELECT FROM pg_depend d WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e')
SQL
)"
    [ "$tables" = 0 ] || fail "The database $DATABASE is not empty, and a restore does not overwrite it.
If you do not need its content any more, stop the other services and delete it yourself:
  ./scripts/compose.sh exec postgres dropdb -U $OWNER --force $DATABASE"
}

restore() {
    local name version schema_name work
    BACKUP="${1%/}"
    for name in backup.info roles.sql database.dump; do
        [ -f "$BACKUP/$name" ] || fail "$BACKUP is not a complete backup: $name is missing."
    done
    [[ "$BACKUP" != *.partial ]] || fail "$BACKUP is not a complete backup: saving it was interrupted."
    read_target
    check_versions
    require_empty_database
    work="${DATABASE}_unfinished_restore"

    # Without a database of this name no server can start on it meanwhile.
    # Without FORCE a second restore fails instead of ending the first one.
    # shellcheck disable=SC2064 # the names of this installation
    trap "echo 'ERROR: The restore was not completed. Solve the reported problem, then run the same command again. To start with an empty database instead: ./scripts/compose.sh exec postgres createdb -U $OWNER $DATABASE' >&2" EXIT
    sql postgres -v database="$DATABASE" -v work="$work" <<'SQL'
SET client_min_messages = warning;
DROP DATABASE IF EXISTS :"work";
DROP DATABASE IF EXISTS :"database";
CREATE DATABASE :"work" TEMPLATE template0;
SQL
    # Rights first: from here on only the logins of the backup can connect.
    sql "$work" -v database="$work" < "$BACKUP/roles.sql"
    while read -r name version schema_name; do
        sql "$work" -v name="$name" -v version="$version" -v schema="$schema_name" \
            <<< 'CREATE EXTENSION :"name" WITH SCHEMA :"schema" VERSION :'"'version'"
    done < <(info extension)
    echo "Restoring the database $DATABASE ..."
    sql "$work" <<< 'SELECT timescaledb_pre_restore()' > /dev/null
    postgres pg_restore -U "$OWNER" -d "$work" --exit-on-error < "$BACKUP/database.dump"
    sql "$work" <<< 'SELECT timescaledb_post_restore(); ANALYZE' > /dev/null
    # The jobs of the database itself must not hold it open.
    sql postgres -v database="$DATABASE" -v work="$work" > /dev/null <<'SQL'
ALTER DATABASE :"work" ALLOW_CONNECTIONS false;
SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = :'work';
BEGIN;
ALTER DATABASE :"work" RENAME TO :"database";
ALTER DATABASE :"database" ALLOW_CONNECTIONS true;
COMMIT;
SQL
    trap - EXIT
    echo "The data is back. Setting up logins and rights ..."
    "$ROOT_DIR/scripts/compose.sh" run --rm --no-deps -T api /api setup < /dev/null ||
        fail "The data is restored, but the setup has failed. Solve the reported problem, then run: ./scripts/compose.sh run --rm --no-deps api /api setup"
    echo "Restored. Put the files and the keys of .env back before you start: ./scripts/compose.sh up -d"
    show_missing_parts
}

case "$#:${1:-}" in
    2:backup) backup "$2" ;;
    2:restore) restore "$2" ;;
    *)
        echo "Usage: $0 backup DIRECTORY | restore BACKUP" >&2
        exit 2
        ;;
esac
