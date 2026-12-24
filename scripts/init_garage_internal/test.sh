#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"

fail() {
    echo "FAIL: $*" >&2
    exit 1
}

assert_contains() {
    local needle="$1"
    local file="$2"
    grep -Fq -- "$needle" "$file" || fail "missing command: $needle"
}

assert_env_matches() {
    local file="$1"
    local key="$2"
    local pattern="$3"
    local got
    got="$(grep "^${key}=" "$file" 2>/dev/null | head -1 | cut -d= -f2- || true)"
    [[ "$got" =~ $pattern ]] || fail "${key}=${got}, want pattern ${pattern}"
}

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

mkdir -p "$tmp/scripts/lib" "$tmp/bin"
cp "$ROOT/scripts/init-garage.sh" "$tmp/scripts/init-garage.sh"
cp "$ROOT/scripts/lib/secure_temp.sh" "$tmp/scripts/lib/secure_temp.sh"
cp "$ROOT/scripts/lib/secure_env.sh" "$tmp/scripts/lib/secure_env.sh"
cp "$ROOT/scripts/lib/runtime.sh" "$tmp/scripts/lib/runtime.sh"
cp "$ROOT/scripts/lib/secret_gen.sh" "$tmp/scripts/lib/secret_gen.sh"
cp "$ROOT/scripts/lib/storage_config.sh" "$tmp/scripts/lib/storage_config.sh"
chmod +x "$tmp/scripts/init-garage.sh" "$tmp/scripts/lib/secure_temp.sh" "$tmp/scripts/lib/secure_env.sh"

cat > "$tmp/.env" <<'ENV'
S3_BUCKET=skadia-library
S3_BUCKET_EXPORTS=custom-exports
S3_BUCKET_IMPORTS=custom-imports
S3_BUCKET_OFFLINE_MAP=custom-offline-map
S3_BUCKET_ACTIVITY=skadia-activities
S3_BUCKET_MEDIA=skadia-media
S3_ACCESS_KEY=custom-key
S3_SECRET_KEY=custom-secret
SKADIA_STORAGE_MODE=s3-local-garage
STORAGE_BACKEND=s3
SKADIA_S3_PROVIDER=local-garage
ENV
chmod 0600 "$tmp/.env"

cat > "$tmp/bin/podman" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf '%q ' "$@" >> "$SKADIA_TEST_COMMAND_LOG"
printf '\n' >> "$SKADIA_TEST_COMMAND_LOG"
case "$*" in
    "compose version"*)
        echo "2.30.0"
        ;;
    "compose --profile s3 up -d garage"*)
        ;;
    "compose exec -T garage /garage status"*)
        echo "Node ID: 0123456789abcdef"
        ;;
    "compose exec -T garage /garage layout show"*)
        # Mimics Garage v2 layout output: .version holds the applied layout
        # version, .assigned marks a staged role change waiting for apply.
        version="$(cat "$SKADIA_TEST_COMMAND_LOG.version" 2>/dev/null || echo 0)"
        if [ "$version" = "0" ]; then
            printf '==== CURRENT CLUSTER LAYOUT ====\nNo nodes currently have a role in the cluster.\n\nCurrent cluster layout version: 0\n'
        else
            printf '==== CURRENT CLUSTER LAYOUT ====\n0123456789abcdef  []  dc1  1000.0 MB\n\nCurrent cluster layout version: %s\n' "$version"
        fi
        if [ -f "$SKADIA_TEST_COMMAND_LOG.assigned" ]; then
            printf '\n==== STAGED ROLE CHANGES ====\n0123456789abcdef  []  dc1  1000.0 MB\n'
            if [ "${SKADIA_TEST_GARAGE_NO_APPLY_HINT:-}" != "1" ]; then
                printf '\nTo enact the staged role changes, type:\n\n    garage layout apply --version %s\n' "$((version + 1))"
            fi
        fi
        ;;
    "compose exec -T garage /garage layout assign"*)
        : > "$SKADIA_TEST_COMMAND_LOG.assigned"
        ;;
    "compose exec -T garage /garage layout apply"*)
        version="$(cat "$SKADIA_TEST_COMMAND_LOG.version" 2>/dev/null || echo 0)"
        rm -f "$SKADIA_TEST_COMMAND_LOG.assigned"
        printf '%s\n' "$((version + 1))" > "$SKADIA_TEST_COMMAND_LOG.version"
        ;;
    *)
        ;;
esac
SH
chmod +x "$tmp/bin/podman"
cp "$tmp/bin/podman" "$tmp/bin/docker"

export PATH="$tmp/bin:$PATH"
export SKADIA_TEST_COMMAND_LOG="$tmp/commands.log"

(cd "$tmp" && ./scripts/init-garage.sh --start >"$tmp/test.out")

assert_contains "compose --profile s3 up -d garage" "$SKADIA_TEST_COMMAND_LOG"
assert_contains "compose exec -T garage /garage layout assign -z dc1 -c 1G 0123456789abcdef" "$SKADIA_TEST_COMMAND_LOG"
assert_contains "compose exec -T garage /garage layout apply --version 1" "$SKADIA_TEST_COMMAND_LOG"

# Re-running on an initialized node must neither re-assign nor re-apply the layout.
(cd "$tmp" && ./scripts/init-garage.sh --start >"$tmp/rerun.out")
[ "$(grep -c 'layout assign' "$SKADIA_TEST_COMMAND_LOG")" = "1" ] || fail "init-garage re-assigned layout on re-run"
[ "$(grep -c 'layout apply' "$SKADIA_TEST_COMMAND_LOG")" = "1" ] || fail "init-garage re-applied layout on re-run"
grep -Fq "No staged Garage layout changes" "$tmp/rerun.out" || fail "missing re-run layout message"
assert_contains "compose exec -T garage /garage key import --yes -n skadia-dev-key custom-key custom-secret" "$SKADIA_TEST_COMMAND_LOG"

# --force-layout re-stages the role and applies the next layout version.
(cd "$tmp" && ./scripts/init-garage.sh --start --force-layout >"$tmp/force.out")
[ "$(grep -c 'layout assign' "$SKADIA_TEST_COMMAND_LOG")" = "2" ] || fail "--force-layout did not re-assign the layout"
assert_contains "compose exec -T garage /garage layout apply --version 2" "$SKADIA_TEST_COMMAND_LOG"

# A run aborted after "layout assign" leaves a staged change: the next run
# applies it without assigning again, also when the apply hint is missing.
printf '3\n' > "$SKADIA_TEST_COMMAND_LOG.version"
: > "$SKADIA_TEST_COMMAND_LOG.assigned"
(cd "$tmp" && SKADIA_TEST_GARAGE_NO_APPLY_HINT=1 ./scripts/init-garage.sh --start >"$tmp/staged.out")
[ "$(grep -c 'layout assign' "$SKADIA_TEST_COMMAND_LOG")" = "2" ] || fail "init-garage re-assigned a staged layout"
assert_contains "compose exec -T garage /garage layout apply --version 4" "$SKADIA_TEST_COMMAND_LOG"

for bucket in skadia-library custom-exports custom-imports custom-offline-map skadia-activities skadia-media; do
    assert_contains "compose exec -T garage /garage bucket create $bucket" "$SKADIA_TEST_COMMAND_LOG"
    assert_contains "compose exec -T garage /garage bucket allow $bucket --read --write --key custom-key" "$SKADIA_TEST_COMMAND_LOG"
done

fresh="$(mktemp -d)"
mkdir -p "$fresh/scripts/lib" "$fresh/bin"
cp "$ROOT/scripts/init-garage.sh" "$fresh/scripts/init-garage.sh"
cp "$ROOT/scripts/lib/secure_temp.sh" "$fresh/scripts/lib/secure_temp.sh"
cp "$ROOT/scripts/lib/secure_env.sh" "$fresh/scripts/lib/secure_env.sh"
cp "$ROOT/scripts/lib/runtime.sh" "$fresh/scripts/lib/runtime.sh"
cp "$ROOT/scripts/lib/secret_gen.sh" "$fresh/scripts/lib/secret_gen.sh"
cp "$ROOT/scripts/lib/storage_config.sh" "$fresh/scripts/lib/storage_config.sh"
chmod +x "$fresh/scripts/init-garage.sh" "$fresh/scripts/lib/secure_temp.sh" "$fresh/scripts/lib/secure_env.sh"
cp "$tmp/bin/podman" "$fresh/bin/podman"
cp "$tmp/bin/docker" "$fresh/bin/docker"

export PATH="$fresh/bin:$PATH"
export SKADIA_TEST_COMMAND_LOG="$fresh/commands.log"
cat > "$fresh/.env" <<'ENV'
SKADIA_STORAGE_MODE=s3-local-garage
STORAGE_BACKEND=s3
SKADIA_S3_PROVIDER=local-garage
ENV
chmod 0600 "$fresh/.env"

(cd "$fresh" && ./scripts/init-garage.sh --start >"$tmp/fresh-test.out")

assert_env_matches "$fresh/.env" "S3_ACCESS_KEY" '^GK[0-9a-f]{24}$'
assert_env_matches "$fresh/.env" "S3_SECRET_KEY" '^[0-9a-f]{64}$'
assert_contains "compose exec -T garage /garage bucket allow skadia-exports --read --write --key GK" "$fresh/commands.log"
assert_contains "compose exec -T garage /garage bucket create skadia-offline-map" "$fresh/commands.log"
assert_contains "compose exec -T garage /garage bucket allow skadia-offline-map --read --write --key GK" "$fresh/commands.log"
rm -rf "$fresh"

file_secrets="$(mktemp -d)"
mkdir -p "$file_secrets/scripts/lib" "$file_secrets/bin" "$file_secrets/secrets"
cp "$ROOT/scripts/init-garage.sh" "$file_secrets/scripts/init-garage.sh"
cp "$ROOT/scripts/lib/secure_temp.sh" "$file_secrets/scripts/lib/secure_temp.sh"
cp "$ROOT/scripts/lib/secure_env.sh" "$file_secrets/scripts/lib/secure_env.sh"
cp "$ROOT/scripts/lib/runtime.sh" "$file_secrets/scripts/lib/runtime.sh"
cp "$ROOT/scripts/lib/secret_gen.sh" "$file_secrets/scripts/lib/secret_gen.sh"
cp "$ROOT/scripts/lib/storage_config.sh" "$file_secrets/scripts/lib/storage_config.sh"
chmod +x "$file_secrets/scripts/init-garage.sh" "$file_secrets/scripts/lib/secure_temp.sh" "$file_secrets/scripts/lib/secure_env.sh"
cp "$tmp/bin/podman" "$file_secrets/bin/podman"
cp "$tmp/bin/docker" "$file_secrets/bin/docker"
printf 'file-key\n' > "$file_secrets/secrets/s3_access_key"
printf 'file-secret\n' > "$file_secrets/secrets/s3_secret_key"
cat > "$file_secrets/.env" <<ENV
S3_ACCESS_KEY_FILE=$file_secrets/secrets/s3_access_key
S3_SECRET_KEY_FILE=$file_secrets/secrets/s3_secret_key
SKADIA_STORAGE_MODE=s3-local-garage
STORAGE_BACKEND=s3
SKADIA_S3_PROVIDER=local-garage
ENV
chmod 0600 "$file_secrets/.env"

export PATH="$file_secrets/bin:$PATH"
export SKADIA_TEST_COMMAND_LOG="$file_secrets/commands.log"

(cd "$file_secrets" && ./scripts/init-garage.sh --start >"$tmp/file-secret-test.out")

assert_contains "compose exec -T garage /garage key import --yes -n skadia-dev-key file-key file-secret" "$file_secrets/commands.log"
if grep -Eq '^(S3_ACCESS_KEY|S3_SECRET_KEY|GARAGE_ACCESS_KEY|GARAGE_SECRET_KEY)=' "$file_secrets/.env"; then
    fail "init-garage converted _FILE secrets into inline .env secrets"
fi
rm -rf "$file_secrets"

legacy="$(mktemp -d)"
mkdir -p "$legacy/scripts/lib" "$legacy/bin"
cp "$ROOT/scripts/init-garage.sh" "$legacy/scripts/init-garage.sh"
cp "$ROOT/scripts/lib/secure_temp.sh" "$legacy/scripts/lib/secure_temp.sh"
cp "$ROOT/scripts/lib/secure_env.sh" "$legacy/scripts/lib/secure_env.sh"
cp "$ROOT/scripts/lib/runtime.sh" "$legacy/scripts/lib/runtime.sh"
cp "$ROOT/scripts/lib/secret_gen.sh" "$legacy/scripts/lib/secret_gen.sh"
cp "$ROOT/scripts/lib/storage_config.sh" "$legacy/scripts/lib/storage_config.sh"
chmod +x "$legacy/scripts/init-garage.sh" "$legacy/scripts/lib/secure_temp.sh" "$legacy/scripts/lib/secure_env.sh"
cp "$tmp/bin/podman" "$legacy/bin/podman"
cp "$tmp/bin/docker" "$legacy/bin/docker"
cat > "$legacy/.env" <<'ENV'
S3_ACCESS_KEY=skadia-dev-key
S3_SECRET_KEY=skadia-dev-secret
GARAGE_ACCESS_KEY=skadia-dev-key
GARAGE_SECRET_KEY=skadia-dev-secret
SKADIA_STORAGE_MODE=s3-local-garage
STORAGE_BACKEND=s3
SKADIA_S3_PROVIDER=local-garage
ENV
chmod 0600 "$legacy/.env"

export PATH="$legacy/bin:$PATH"
export SKADIA_TEST_COMMAND_LOG="$legacy/commands.log"

(cd "$legacy" && ./scripts/init-garage.sh --start >"$tmp/legacy-test.out")

assert_env_matches "$legacy/.env" "S3_ACCESS_KEY" '^GK[0-9a-f]{24}$'
assert_env_matches "$legacy/.env" "S3_SECRET_KEY" '^[0-9a-f]{64}$'
assert_contains "compose exec -T garage /garage bucket allow skadia-exports --read --write --key GK" "$legacy/commands.log"
rm -rf "$legacy"

metachar="$(mktemp -d)"
mkdir -p "$metachar/scripts/lib" "$metachar/bin"
cp "$ROOT/scripts/init-garage.sh" "$metachar/scripts/init-garage.sh"
cp "$ROOT/scripts/lib/secure_temp.sh" "$metachar/scripts/lib/secure_temp.sh"
cp "$ROOT/scripts/lib/secure_env.sh" "$metachar/scripts/lib/secure_env.sh"
cp "$ROOT/scripts/lib/runtime.sh" "$metachar/scripts/lib/runtime.sh"
cp "$ROOT/scripts/lib/secret_gen.sh" "$metachar/scripts/lib/secret_gen.sh"
cp "$ROOT/scripts/lib/storage_config.sh" "$metachar/scripts/lib/storage_config.sh"
chmod +x "$metachar/scripts/init-garage.sh" "$metachar/scripts/lib/secure_temp.sh" "$metachar/scripts/lib/secure_env.sh"
cp "$tmp/bin/podman" "$metachar/bin/podman"
cp "$tmp/bin/docker" "$metachar/bin/docker"
cat > "$metachar/.env" <<'ENV'
S3_ACCESS_KEY="custom-key"
# S3_SECRET_KEY=
GARAGE_SECRET_KEY='abc&$HOME|ghi\jkl'
SKADIA_STORAGE_MODE='s3-local-garage'
STORAGE_BACKEND=s3
SKADIA_S3_PROVIDER=local-garage  # compatibility hint
ENV
chmod 0600 "$metachar/.env"

export PATH="$metachar/bin:$PATH"
export SKADIA_TEST_COMMAND_LOG="$metachar/commands.log"

(cd "$metachar" && ./scripts/init-garage.sh --start >"$tmp/metachar-test.out")

grep -Fxq "S3_SECRET_KEY='abc&\$HOME|ghi\\jkl'" "$metachar/.env" || fail "S3_SECRET_KEY metacharacters were not preserved"
grep -Fxq 'GARAGE_ACCESS_KEY="custom-key"' "$metachar/.env" || fail "GARAGE_ACCESS_KEY was not copied as written"
assert_contains "garage key import --yes -n skadia-dev-key custom-key " "$metachar/commands.log"
rm -rf "$metachar"

external="$(mktemp -d)"
mkdir -p "$external/scripts/lib" "$external/bin"
cp "$ROOT/scripts/init-garage.sh" "$external/scripts/init-garage.sh"
cp "$ROOT/scripts/lib/secure_temp.sh" "$external/scripts/lib/secure_temp.sh"
cp "$ROOT/scripts/lib/secure_env.sh" "$external/scripts/lib/secure_env.sh"
cp "$ROOT/scripts/lib/runtime.sh" "$external/scripts/lib/runtime.sh"
cp "$ROOT/scripts/lib/secret_gen.sh" "$external/scripts/lib/secret_gen.sh"
cp "$ROOT/scripts/lib/storage_config.sh" "$external/scripts/lib/storage_config.sh"
chmod +x "$external/scripts/init-garage.sh" "$external/scripts/lib/secure_temp.sh" "$external/scripts/lib/secure_env.sh"
cp "$tmp/bin/podman" "$external/bin/podman"
cp "$tmp/bin/docker" "$external/bin/docker"
cat > "$external/.env" <<'ENV'
SKADIA_STORAGE_MODE=s3-external
STORAGE_BACKEND=s3
SKADIA_S3_PROVIDER=external
S3_ENDPOINT=https://s3.example.invalid
ENV
chmod 0600 "$external/.env"

export PATH="$external/bin:$PATH"
export SKADIA_TEST_COMMAND_LOG="$external/commands.log"

if (cd "$external" && ./scripts/init-garage.sh --start >"$external/out" 2>&1); then
    fail "init-garage accepted external S3 mode"
fi
grep -Fq "Garage initialization requires SKADIA_STORAGE_MODE=s3-local-garage" "$external/out" || fail "missing external S3 rejection"
if [ -f "$external/commands.log" ] && grep -Fq "compose --profile s3 up -d garage" "$external/commands.log"; then
    fail "init-garage started Garage for external S3"
fi
rm -rf "$external"

local_storage="$(mktemp -d)"
mkdir -p "$local_storage/scripts/lib" "$local_storage/bin"
cp "$ROOT/scripts/init-garage.sh" "$local_storage/scripts/init-garage.sh"
cp "$ROOT/scripts/lib/secure_temp.sh" "$local_storage/scripts/lib/secure_temp.sh"
cp "$ROOT/scripts/lib/secure_env.sh" "$local_storage/scripts/lib/secure_env.sh"
cp "$ROOT/scripts/lib/runtime.sh" "$local_storage/scripts/lib/runtime.sh"
cp "$ROOT/scripts/lib/secret_gen.sh" "$local_storage/scripts/lib/secret_gen.sh"
cp "$ROOT/scripts/lib/storage_config.sh" "$local_storage/scripts/lib/storage_config.sh"
chmod +x "$local_storage/scripts/init-garage.sh" "$local_storage/scripts/lib/secure_temp.sh" "$local_storage/scripts/lib/secure_env.sh"
cp "$tmp/bin/podman" "$local_storage/bin/podman"
cp "$tmp/bin/docker" "$local_storage/bin/docker"
cat > "$local_storage/.env" <<'ENV'
SKADIA_STORAGE_MODE=local
STORAGE_BACKEND=local
ENV
chmod 0600 "$local_storage/.env"

export PATH="$local_storage/bin:$PATH"
export SKADIA_TEST_COMMAND_LOG="$local_storage/commands.log"

if (cd "$local_storage" && ./scripts/init-garage.sh --start >"$local_storage/out" 2>&1); then
    fail "init-garage accepted local storage mode"
fi
grep -Fq "Garage initialization requires S3 storage" "$local_storage/out" || fail "missing local storage rejection"
if [ -f "$local_storage/commands.log" ] && grep -Fq "compose --profile s3 up -d garage" "$local_storage/commands.log"; then
    fail "init-garage started Garage for local storage"
fi
rm -rf "$local_storage"

provider_only="$(mktemp -d)"
mkdir -p "$provider_only/scripts/lib" "$provider_only/bin"
cp "$ROOT/scripts/init-garage.sh" "$provider_only/scripts/init-garage.sh"
cp "$ROOT/scripts/lib/secure_temp.sh" "$provider_only/scripts/lib/secure_temp.sh"
cp "$ROOT/scripts/lib/secure_env.sh" "$provider_only/scripts/lib/secure_env.sh"
cp "$ROOT/scripts/lib/runtime.sh" "$provider_only/scripts/lib/runtime.sh"
cp "$ROOT/scripts/lib/secret_gen.sh" "$provider_only/scripts/lib/secret_gen.sh"
cp "$ROOT/scripts/lib/storage_config.sh" "$provider_only/scripts/lib/storage_config.sh"
chmod +x "$provider_only/scripts/init-garage.sh" "$provider_only/scripts/lib/secure_temp.sh" "$provider_only/scripts/lib/secure_env.sh"
cp "$tmp/bin/podman" "$provider_only/bin/podman"
cp "$tmp/bin/docker" "$provider_only/bin/docker"
cat > "$provider_only/.env" <<'ENV'
SKADIA_S3_PROVIDER=local-garage
ENV
chmod 0600 "$provider_only/.env"

export PATH="$provider_only/bin:$PATH"
export SKADIA_TEST_COMMAND_LOG="$provider_only/commands.log"

if (cd "$provider_only" && ./scripts/init-garage.sh --start >"$provider_only/out" 2>&1); then
    fail "init-garage accepted provider-only local Garage config"
fi
grep -Fq "Garage initialization requires STORAGE_BACKEND=s3" "$provider_only/out" || fail "missing provider-only storage backend rejection"
if [ -f "$provider_only/commands.log" ] && grep -Fq "compose --profile s3 up -d garage" "$provider_only/commands.log"; then
    fail "init-garage started Garage for provider-only config"
fi
rm -rf "$provider_only"

ambiguous="$(mktemp -d)"
mkdir -p "$ambiguous/scripts/lib" "$ambiguous/bin"
cp "$ROOT/scripts/init-garage.sh" "$ambiguous/scripts/init-garage.sh"
cp "$ROOT/scripts/lib/secure_temp.sh" "$ambiguous/scripts/lib/secure_temp.sh"
cp "$ROOT/scripts/lib/secure_env.sh" "$ambiguous/scripts/lib/secure_env.sh"
cp "$ROOT/scripts/lib/runtime.sh" "$ambiguous/scripts/lib/runtime.sh"
cp "$ROOT/scripts/lib/secret_gen.sh" "$ambiguous/scripts/lib/secret_gen.sh"
cp "$ROOT/scripts/lib/storage_config.sh" "$ambiguous/scripts/lib/storage_config.sh"
chmod +x "$ambiguous/scripts/init-garage.sh" "$ambiguous/scripts/lib/secure_temp.sh" "$ambiguous/scripts/lib/secure_env.sh"
cp "$tmp/bin/podman" "$ambiguous/bin/podman"
cp "$tmp/bin/docker" "$ambiguous/bin/docker"

export PATH="$ambiguous/bin:$PATH"
export SKADIA_TEST_COMMAND_LOG="$ambiguous/commands.log"

if (cd "$ambiguous" && ./scripts/init-garage.sh --start >"$ambiguous/out" 2>&1); then
    fail "init-garage accepted ambiguous storage mode"
fi
grep -Fq "Garage initialization requires SKADIA_STORAGE_MODE=s3-local-garage" "$ambiguous/out" || fail "missing ambiguous storage rejection"
if [ -f "$ambiguous/commands.log" ] && grep -Fq "compose --profile s3 up -d garage" "$ambiguous/commands.log"; then
    fail "init-garage started Garage for ambiguous storage"
fi
rm -rf "$ambiguous"

garage_endpoint_external="$(mktemp -d)"
mkdir -p "$garage_endpoint_external/scripts/lib" "$garage_endpoint_external/bin"
cp "$ROOT/scripts/init-garage.sh" "$garage_endpoint_external/scripts/init-garage.sh"
cp "$ROOT/scripts/lib/secure_temp.sh" "$garage_endpoint_external/scripts/lib/secure_temp.sh"
cp "$ROOT/scripts/lib/secure_env.sh" "$garage_endpoint_external/scripts/lib/secure_env.sh"
cp "$ROOT/scripts/lib/runtime.sh" "$garage_endpoint_external/scripts/lib/runtime.sh"
cp "$ROOT/scripts/lib/secret_gen.sh" "$garage_endpoint_external/scripts/lib/secret_gen.sh"
cp "$ROOT/scripts/lib/storage_config.sh" "$garage_endpoint_external/scripts/lib/storage_config.sh"
chmod +x "$garage_endpoint_external/scripts/init-garage.sh" "$garage_endpoint_external/scripts/lib/secure_temp.sh" "$garage_endpoint_external/scripts/lib/secure_env.sh"
cp "$tmp/bin/podman" "$garage_endpoint_external/bin/podman"
cp "$tmp/bin/docker" "$garage_endpoint_external/bin/docker"
cat > "$garage_endpoint_external/.env" <<'ENV'
SKADIA_STORAGE_MODE=s3-local-garage
STORAGE_BACKEND=s3
SKADIA_S3_PROVIDER=local-garage
GARAGE_ENDPOINT=https://s3.example.invalid
ENV
chmod 0600 "$garage_endpoint_external/.env"

export PATH="$garage_endpoint_external/bin:$PATH"
export SKADIA_TEST_COMMAND_LOG="$garage_endpoint_external/commands.log"

if (cd "$garage_endpoint_external" && ./scripts/init-garage.sh --start >"$garage_endpoint_external/out" 2>&1); then
    fail "init-garage accepted external GARAGE_ENDPOINT for local Garage mode"
fi
grep -Fq "Garage initialization cannot run with external GARAGE_ENDPOINT=https://s3.example.invalid" "$garage_endpoint_external/out" || fail "missing external GARAGE_ENDPOINT rejection"
if [ -f "$garage_endpoint_external/commands.log" ] && grep -Fq "compose --profile s3 up -d garage" "$garage_endpoint_external/commands.log"; then
    fail "init-garage started Garage with external GARAGE_ENDPOINT"
fi

printf '%s\n' SKADIA_STORAGE_MODE=s3-local-garage STORAGE_BACKEND=s3 SKADIA_S3_PROVIDER=local-garage 'S3_ACCESS_KEY="skadia-dev-key"' GARAGE_ACCESS_KEY=real-key S3_SECRET_KEY=real-secret > "$garage_endpoint_external/.env"
(cd "$garage_endpoint_external" && ./scripts/init-garage.sh --start >"$garage_endpoint_external/out" 2>&1) || fail "init-garage failed with a placeholder next to the real key"
assert_env_matches "$garage_endpoint_external/.env" S3_ACCESS_KEY '^real-key$'
assert_env_matches "$garage_endpoint_external/.env" GARAGE_ACCESS_KEY '^real-key$'

# Endpoints in any spelling the API accepts; a referenced file stays a file.
printf 'garage-file-key\n' > "$garage_endpoint_external/key"
printf '%s\n' SKADIA_STORAGE_MODE=s3-local-garage STORAGE_BACKEND=s3 S3_ENDPOINT=HTTP://Garage:3900// GARAGE_ENDPOINT=http://LOCALHOST:3900// \
    "GARAGE_ACCESS_KEY_FILE=$garage_endpoint_external/key" GARAGE_SECRET_KEY=real-secret > "$garage_endpoint_external/.env"
(cd "$garage_endpoint_external" && ./scripts/init-garage.sh --start >"$garage_endpoint_external/out" 2>&1) || fail "init-garage refused the bundled endpoint: $(< "$garage_endpoint_external/out")"
assert_contains "key import --yes -n skadia-dev-key garage-file-key real-secret" "$garage_endpoint_external/commands.log"
assert_contains "S3_ACCESS_KEY_FILE=$garage_endpoint_external/key" "$garage_endpoint_external/.env"
if grep -q '^S3_ACCESS_KEY=\|^GARAGE_ACCESS_KEY=' "$garage_endpoint_external/.env"; then
    fail "init-garage copied the content of a secret file into .env"
fi

# An empty secret file must not lead to a new key.
printf '\n' > "$garage_endpoint_external/key"
cp "$garage_endpoint_external/.env" "$garage_endpoint_external/before"
if (cd "$garage_endpoint_external" && ./scripts/init-garage.sh --start >"$garage_endpoint_external/out" 2>&1); then
    fail "init-garage accepted an empty secret file"
fi
assert_contains "S3_ACCESS_KEY_FILE points to a file that is empty or holds a placeholder" "$garage_endpoint_external/out"
cmp "$garage_endpoint_external/before" "$garage_endpoint_external/.env" || fail "init-garage changed .env despite an empty secret file"

printf 'SKADIA_STORAGE_MODE=s3-local-garage\nS3_SECRET_KEY=""\nS3_SECRET_KEY=original\n' > "$garage_endpoint_external/.env"
cp "$garage_endpoint_external/.env" "$garage_endpoint_external/before"
if (cd "$garage_endpoint_external" && ./scripts/init-garage.sh --start >"$garage_endpoint_external/out" 2>&1); then
    fail "init-garage accepted two values for one key"
fi
assert_contains "more than once in different ways: S3_SECRET_KEY" "$garage_endpoint_external/out"
cmp "$garage_endpoint_external/before" "$garage_endpoint_external/.env" || fail "init-garage changed an ambiguous .env"
rm -rf "$garage_endpoint_external"

echo "init-garage internal tests passed"
