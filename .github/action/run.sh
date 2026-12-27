#!/usr/bin/env bash
set -euo pipefail

# Testable endpoint overrides (default to official repository)
MIGRATOR_ACTION_REPO="${MIGRATOR_ACTION_REPO:-lukaszbudnik/migrator}"
MIGRATOR_ACTION_API_URL="${MIGRATOR_ACTION_API_URL:-https://api.github.com}"
MIGRATOR_ACTION_DOWNLOAD_URL="${MIGRATOR_ACTION_DOWNLOAD_URL:-https://github.com}"
MIGRATOR_ACTION_EDGE_IMAGE="${MIGRATOR_ACTION_EDGE_IMAGE:-ghcr.io/lukaszbudnik/migrator:edge}"

# Normalize inputs
cmd="$(printf '%s' "${INPUT_COMMAND:-apply}" | tr '[:upper:]' '[:lower:]')"
config_file="${INPUT_CONFIG:-migrator.yaml}"
version_name="${INPUT_VERSION_NAME:-}"
tenant="${INPUT_TENANT:-}"
strict="$(printf '%s' "${INPUT_STRICT:-false}" | tr '[:upper:]' '[:lower:]')"
dry_run="$(printf '%s' "${INPUT_DRY_RUN:-false}" | tr '[:upper:]' '[:lower:]')"
target_version="${INPUT_TARGET_VERSION:-}"
continue_on_error="$(printf '%s' "${INPUT_CONTINUE_ON_ERROR:-false}" | tr '[:upper:]' '[:lower:]')"
sync_flag="$(printf '%s' "${INPUT_SYNC:-false}" | tr '[:upper:]' '[:lower:]')"
source_dir="${INPUT_SOURCE_DIR:-}"
migration_type="${INPUT_MIGRATION_TYPE:-}"
timeout_val="${INPUT_TIMEOUT:-}"
output_fmt="$(printf '%s' "${INPUT_OUTPUT:-json}" | tr '[:upper:]' '[:lower:]')"
termination_log="${INPUT_TERMINATION_LOG:-}"
version_spec="${INPUT_VERSION:-latest}"
binary_path="${INPUT_BINARY_PATH:-}"
write_summary="$(printf '%s' "${INPUT_SUMMARY:-true}" | tr '[:upper:]' '[:lower:]')"
work_dir="${INPUT_WORKING_DIRECTORY:-.}"

semver_re='^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$'

escape_annotation() {
  local s="$1"
  s="${s//'%'/%25}"
  s="${s//$'\r'/%0D}"
  s="${s//$'\n'/%0A}"
  printf '%s' "${s}"
}

escape_md_cell() {
  local s="$1"
  s="${s//$'\r'/ }"
  s="${s//$'\n'/ }"
  s="${s//|/\\|}"
  s="${s//\`/\\\`}"
  printf '%s' "${s}"
}

fail() {
  local msg="$1"
  echo "::error title=migrator action error::$(escape_annotation "${msg}")"
  echo "ERROR: ${msg}" >&2
  exit 2
}

validate_bool() {
  local name="$1"
  local val="$2"
  case "${val}" in
    true|false) ;;
    *) fail "Invalid boolean value '${val}' for input '${name}' (expected 'true' or 'false')." ;;
  esac
}

is_exact_origin() {
  local url="$1"
  local origin="$2"
  [[ "${url}" == "${origin}" || "${url}" == "${origin}/"* ]]
}

sha256_file() {
  local path="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "${path}" | awk '{print tolower($1)}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "${path}" | awk '{print tolower($1)}'
  else
    fail "Neither 'sha256sum' nor 'shasum' is available to verify release checksums."
  fi
}

require_cmd() {
  local c="$1"
  if ! command -v "${c}" >/dev/null 2>&1; then
    fail "Required tool '${c}' is not installed on this runner."
  fi
}

detect_platform() {
  local raw_os raw_arch
  raw_os="$(uname -s)"
  raw_arch="$(uname -m)"

  case "${raw_os}" in
    Linux*) os_name="linux" ;;
    Darwin*) os_name="darwin" ;;
    MINGW*|MSYS*|CYGWIN*) os_name="windows" ;;
    *) fail "Unsupported runner OS '${raw_os}'." ;;
  esac

  case "${raw_arch}" in
    x86_64|amd64) arch_name="amd64" ;;
    aarch64|arm64) arch_name="arm64" ;;
    *) fail "Unsupported runner architecture '${raw_arch}'." ;;
  esac

  if [[ "${os_name}" == "windows" ]]; then
    archive_ext="zip"
    bin_name="migrator.exe"
  else
    archive_ext="tar.gz"
    bin_name="migrator"
  fi
}

abs_path() {
  local p="$1"
  if [[ "${p}" = /* ]]; then
    printf '%s' "${p}"
  elif [[ "${p}" =~ ^[A-Za-z]:[/\\] || "${p}" =~ ^\\\\ ]]; then
    if command -v cygpath >/dev/null 2>&1; then
      cygpath -u "${p}"
    else
      printf '%s' "${p}"
    fi
  else
    printf '%s/%s' "${PWD}" "${p}"
  fi
}

# Validate command allowlist (explicitly reject serve)
case "${cmd}" in
  serve)
    fail "Command 'serve' is not supported in the one-shot GitHub Action. Run the Docker image directly for HTTP/GraphQL server mode."
    ;;
  version|validate|pending|status|apply|sync|repair|undo|create-tenant|health) ;;
  *)
    fail "Unsupported command '${cmd}'. Expected one of: version, validate, pending, status, apply, sync, repair, undo, create-tenant, health."
    ;;
esac

validate_bool "strict" "${strict}"
validate_bool "dry-run" "${dry_run}"
validate_bool "continue-on-error" "${continue_on_error}"
validate_bool "sync" "${sync_flag}"
validate_bool "summary" "${write_summary}"

case "${output_fmt}" in
  json|text) ;;
  *) fail "Invalid output format '${output_fmt}' (expected 'json' or 'text')." ;;
esac

if [[ -n "${target_version}" ]] && ! [[ "${target_version}" =~ ^[0-9]+$ ]]; then
  fail "Invalid target-version '${target_version}' (expected a non-negative integer)."
fi

if [[ "${cmd}" == "create-tenant" && -z "${tenant}" ]]; then
  fail "Input 'tenant' is required when command is 'create-tenant'."
fi

case "${version_spec}" in
  local|edge|latest) ;;
  *)
    if ! [[ "${version_spec}" =~ ${semver_re} ]]; then
      fail "Invalid version '${version_spec}'. Expected 'latest', 'edge', 'local', or a semver tag like 'v5.0.0'."
    fi
    ;;
esac

if [[ "${version_spec}" == "local" ]]; then
  if [[ -z "${binary_path}" ]]; then
    fail "Input 'binary-path' is required when version is 'local'."
  fi
  binary_path="$(abs_path "${binary_path}")"
  if [[ ! -f "${binary_path}" || ! -x "${binary_path}" ]]; then
    fail "Local binary '${binary_path}' does not exist or is not executable."
  fi
fi

# Switch to requested working directory after normalizing host-level paths
if [[ ! -d "${work_dir}" ]]; then
  fail "Working directory '${work_dir}' does not exist."
fi

orig_pwd="${PWD}"
if [[ -n "${GITHUB_OUTPUT:-}" ]]; then
  GITHUB_OUTPUT="$(abs_path "${GITHUB_OUTPUT}")"
fi
if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
  GITHUB_STEP_SUMMARY="$(abs_path "${GITHUB_STEP_SUMMARY}")"
fi
if [[ -n "${RUNNER_TOOL_CACHE:-}" ]]; then
  RUNNER_TOOL_CACHE="$(abs_path "${RUNNER_TOOL_CACHE}")"
fi
cd "${work_dir}"

tmp_dir="$(mktemp -d)"
staged_cache_tmp=""
docker_env_file=""
cleanup() {
  if [[ -n "${docker_env_file}" ]]; then
    rm -f "${docker_env_file}"
  fi
  if [[ -n "${staged_cache_tmp}" ]]; then
    rm -f "${staged_cache_tmp}"
  fi
  rm -rf "${tmp_dir}"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

detect_platform

run_mode="binary"
resolved_bin=""
resolved_tag="${version_spec}"

download_and_verify() {
  local tag="$1"
  local cache_root="${RUNNER_TOOL_CACHE:-${tmp_dir}/cache}"
  local cache_dir="${cache_root}/migrator/${tag}/${os_name}-${arch_name}"
  local cached_bin="${cache_dir}/${bin_name}"

  if [[ -f "${cached_bin}" && -x "${cached_bin}" ]]; then
    resolved_bin="${cached_bin}"
    return 0
  fi

  require_cmd curl
  local archive_name="migrator_${tag}_${os_name}_${arch_name}.${archive_ext}"
  local base_url="${MIGRATOR_ACTION_DOWNLOAD_URL%/}/${MIGRATOR_ACTION_REPO}/releases/download/${tag}"
  local archive_path="${tmp_dir}/${archive_name}"
  local checksums_path="${tmp_dir}/checksums.txt"

  local curl_args=(-fsSL --connect-timeout 15 --max-time 120 --retry 3 --retry-delay 2)
  local token="${GH_TOKEN:-${GITHUB_TOKEN:-}}"
  if [[ -n "${token}" ]] && is_exact_origin "${MIGRATOR_ACTION_DOWNLOAD_URL}" "https://github.com"; then
    curl_args+=(-H "Authorization: Bearer ${token}")
  fi

  # Fetch and validate checksums.txt first to fail fast on invalid tags or unsupported artifacts.
  curl "${curl_args[@]}" -o "${checksums_path}" "${base_url}/checksums.txt" \
    || fail "Failed to download ${base_url}/checksums.txt"

  local expected actual
  expected="$(awk -v f="${archive_name}" '
    {
      name = $2
      sub(/^\*/, "", name)
      if (name == f) {
        print tolower($1)
        exit
      }
    }
  ' "${checksums_path}")"

  if [[ -z "${expected}" ]]; then
    fail "Checksum entry for '${archive_name}' not found in checksums.txt."
  fi

  curl "${curl_args[@]}" -o "${archive_path}" "${base_url}/${archive_name}" \
    || fail "Failed to download ${base_url}/${archive_name}"

  actual="$(sha256_file "${archive_path}")"
  if [[ "${actual}" != "${expected}" ]]; then
    fail "Checksum mismatch for '${archive_name}': expected ${expected}, got ${actual}."
  fi

  local extract_dir="${tmp_dir}/extract"
  mkdir -p "${extract_dir}"
  if [[ "${archive_ext}" == "zip" ]]; then
    require_cmd unzip
    unzip -q "${archive_path}" -d "${extract_dir}"
  else
    require_cmd tar
    tar -xzf "${archive_path}" -C "${extract_dir}"
  fi

  if [[ ! -f "${extract_dir}/${bin_name}" ]]; then
    fail "Extracted archive '${archive_name}' did not contain '${bin_name}'."
  fi

  # Stage inside cache_dir so mv -f is an atomic same-filesystem rename.
  mkdir -p "${cache_dir}"
  staged_cache_tmp="$(mktemp "${cache_dir}/.migrator.tmp.XXXXXX")"
  cp "${extract_dir}/${bin_name}" "${staged_cache_tmp}"
  chmod +x "${staged_cache_tmp}"
  if ! mv -f "${staged_cache_tmp}" "${cached_bin}"; then
    rm -f "${staged_cache_tmp}"
    staged_cache_tmp=""
    fail "Failed to install verified binary into cache '${cached_bin}'."
  fi
  staged_cache_tmp=""
  resolved_bin="${cached_bin}"
}

resolve_latest_release() {
  require_cmd curl
  require_cmd jq

  local api_url="${MIGRATOR_ACTION_API_URL%/}/repos/${MIGRATOR_ACTION_REPO}/releases/latest"
  local release_json="${tmp_dir}/latest-release.json"
  local curl_args=(-fsSL --connect-timeout 15 --max-time 120 --retry 3 --retry-delay 2 -H "Accept: application/vnd.github+json")
  local token="${GH_TOKEN:-${GITHUB_TOKEN:-}}"
  if [[ -n "${token}" ]] && is_exact_origin "${MIGRATOR_ACTION_API_URL}" "https://api.github.com"; then
    curl_args+=(-H "Authorization: Bearer ${token}")
  fi

  curl "${curl_args[@]}" -o "${release_json}" "${api_url}" \
    || fail "Failed to resolve latest release from ${api_url}."

  local tag has_checksums
  tag="$(jq -r '.tag_name // empty' "${release_json}")"
  if [[ -z "${tag}" ]]; then
    fail "Latest release response from ${api_url} did not contain tag_name."
  fi
  if ! [[ "${tag}" =~ ${semver_re} ]]; then
    fail "Resolved latest release tag '${tag}' is not a valid semver tag."
  fi

  has_checksums="$(jq -r '[.assets[]?.name] | index("checksums.txt") != null' "${release_json}")"
  if [[ "${has_checksums}" != "true" ]]; then
    if [[ "${os_name}" == "linux" ]] && command -v docker >/dev/null 2>&1; then
      echo "::warning title=migrator fallback::Latest release ${tag} does not include static release binaries (pre-v5 release). Falling back to ${MIGRATOR_ACTION_EDGE_IMAGE}."
      run_mode="docker"
      resolved_tag="edge"
      return 0
    fi
    fail "Latest release '${tag}' does not publish checksums.txt or static binaries. Specify version: edge (Linux) or a v5+ release tag."
  fi

  resolved_tag="${tag}"
  download_and_verify "${tag}"
}

case "${version_spec}" in
  local)
    resolved_bin="${binary_path}"
    ;;
  edge)
    if [[ "${os_name}" != "linux" ]]; then
      fail "version 'edge' uses Docker host networking and is supported only on Linux runners. Use a release tag or 'local' on ${os_name}."
    fi
    require_cmd docker
    run_mode="docker"
    ;;
  latest)
    resolve_latest_release
    ;;
  *)
    download_and_verify "${version_spec}"
    ;;
esac

# Build migrator CLI arguments
cli_args=("${cmd}")
if [[ "${cmd}" != "version" ]]; then
  cli_args+=("--config-file" "${config_file}")
fi
cli_args+=("--output" "${output_fmt}")

if [[ -n "${timeout_val}" ]]; then
  cli_args+=("--timeout" "${timeout_val}")
fi
if [[ -n "${termination_log}" ]]; then
  cli_args+=("--termination-log" "${termination_log}")
fi

effective_version_name=""
case "${cmd}" in
  apply|sync|repair|undo)
    effective_version_name="${version_name:-${GITHUB_SHA:-}}"
    if [[ -n "${effective_version_name}" ]]; then
      cli_args+=("--version-name" "${effective_version_name}")
    fi
    if [[ "${cmd}" == "undo" ]]; then
      if [[ -n "${target_version}" ]]; then
        cli_args+=("--target-version" "${target_version}")
      fi
      if [[ "${continue_on_error}" == "true" ]]; then
        cli_args+=("--continue-on-error")
      fi
    fi
    if [[ "${dry_run}" == "true" ]]; then
      cli_args+=("--dry-run")
    fi
    ;;
  create-tenant)
    effective_version_name="${version_name}"
    cli_args+=("${tenant}")
    if [[ -n "${effective_version_name}" ]]; then
      cli_args+=("--version-name" "${effective_version_name}")
    fi
    if [[ "${sync_flag}" == "true" ]]; then
      cli_args+=("--sync")
    fi
    if [[ "${dry_run}" == "true" ]]; then
      cli_args+=("--dry-run")
    fi
    ;;
  status)
    if [[ -n "${tenant}" ]]; then
      cli_args+=("--tenant" "${tenant}")
    fi
    if [[ "${strict}" == "true" ]]; then
      cli_args+=("--strict")
    fi
    ;;
  pending)
    if [[ -n "${tenant}" ]]; then
      cli_args+=("--tenant" "${tenant}")
    fi
    if [[ -n "${source_dir}" ]]; then
      cli_args+=("--source-dir" "${source_dir}")
    fi
    if [[ -n "${migration_type}" ]]; then
      cli_args+=("--type" "${migration_type}")
    fi
    ;;
esac

stdout_file="${tmp_dir}/stdout.log"
stderr_file="${tmp_dir}/stderr.log"

run_docker() {
  docker_env_file="${tmp_dir}/docker.env"
  : > "${docker_env_file}"
  chmod 600 "${docker_env_file}"

  # Forward non-system single-line environment variables for ${ENV} substitution in migrator.yaml
  while IFS= read -r -d '' entry; do
    if [[ "${entry}" == *$'\n'* || "${entry}" == *$'\r'* ]]; then
      continue
    fi
    local var_name="${entry%%=*}"
    case "${var_name}" in
      ""|PATH|HOME|PWD|OLDPWD|SHLVL|_|TERM|HOSTNAME|SHELL|USER|LOGNAME|TMPDIR|IFS) continue ;;
      GITHUB_OUTPUT|GITHUB_STEP_SUMMARY|GITHUB_ENV|GITHUB_PATH|GITHUB_STATE|GITHUB_ACTION_PATH) continue ;;
      INPUT_*|RUNNER_*|MIGRATOR_ACTION_*) continue ;;
    esac
    printf '%s\n' "${entry}"
  done < <(env -0) > "${docker_env_file}"

  # run_mode="docker" is Linux-only (enforced during version resolution).
  local docker_args=(run --rm --env-file "${docker_env_file}" --network host)

  local -a mounted_dirs=()
  add_mount() {
    local dir="$1"
    if [[ -z "${dir}" || ! -d "${dir}" ]]; then
      return 0
    fi
    dir="$(cd "${dir}" && pwd -P)"
    case "${dir}" in
      /|/dev|/dev/*|/proc|/proc/*|/sys|/sys/*) return 0 ;;
    esac
    local existing
    for existing in "${mounted_dirs[@]:-}"; do
      if [[ -z "${existing}" ]]; then
        continue
      fi
      if [[ "${dir}" == "${existing}" || "${dir}" == "${existing}/"* ]]; then
        return 0
      fi
    done
    mounted_dirs+=("${dir}")
    docker_args+=(-v "${dir}:${dir}")
  }

  local ws="${GITHUB_WORKSPACE:-${orig_pwd}}"
  add_mount "${ws}"
  add_mount "${PWD}"
  if [[ -n "${TMPDIR:-}" ]]; then
    add_mount "$(abs_path "${TMPDIR}")"
  fi
  if [[ -n "${RUNNER_TEMP:-}" ]]; then
    add_mount "$(abs_path "${RUNNER_TEMP}")"
  fi
  if [[ "${cmd}" != "version" ]]; then
    local abs_cfg cfg_dir
    abs_cfg="$(abs_path "${config_file}")"
    cfg_dir="$(dirname "${abs_cfg}")"
    add_mount "${cfg_dir}"
  fi
  if [[ -n "${termination_log}" ]]; then
    local abs_tlog tlog_dir
    abs_tlog="$(abs_path "${termination_log}")"
    tlog_dir="$(dirname "${abs_tlog}")"
    add_mount "${tlog_dir}"
  fi

  docker_args+=(-w "${PWD}" "${MIGRATOR_ACTION_EDGE_IMAGE}")
  local drc=0
  docker "${docker_args[@]}" "${cli_args[@]}" > "${stdout_file}" 2> "${stderr_file}" || drc=$?
  rm -f "${docker_env_file}"
  docker_env_file=""
  return "${drc}"
}

set +e
if [[ "${run_mode}" == "docker" ]]; then
  run_docker
else
  "${resolved_bin}" "${cli_args[@]}" > "${stdout_file}" 2> "${stderr_file}"
fi
rc=$?
set -e

# Replay logs to GitHub Actions console
cat "${stdout_file}"
if [[ -s "${stderr_file}" ]]; then
  cat "${stderr_file}" >&2
fi

out_ok="false"
if [[ "${rc}" -eq 0 ]]; then
  out_ok="true"
fi
out_exit_code="${rc}"
out_error_code=""
out_error=""
out_version_id=""
out_version_status=""
out_migrations_applied=""
out_scripts_applied=""
out_failed_tenants=""
out_failed_migrations=""
out_json=""

if [[ "${output_fmt}" == "json" ]] && command -v jq >/dev/null 2>&1; then
  jq_fields_file="${tmp_dir}/jq-fields.bin"
  if jq -j '
    if type == "object" then
      [
        (if .ok == true then "true" else "false" end),
        (if .exitCode != null then (.exitCode | tostring) else "" end),
        (.errorCode // ""),
        (.error // ""),
        (if .summary.versionId != null then (.summary.versionId | tostring) elif .status.lastVersionId != null then (.status.lastVersionId | tostring) else "" end),
        (.summary.status // .status.lastVersionStatus // .health.status // ""),
        (if .summary.migrationsGrandTotal != null then (.summary.migrationsGrandTotal | tostring) else "" end),
        (if .summary.scriptsGrandTotal != null then (.summary.scriptsGrandTotal | tostring) else "" end),
        (if .summary.failedTenants != null then (.summary.failedTenants | tostring) elif .status.failedTenants != null then (.status.failedTenants | tostring) else "" end),
        (if .summary.failedMigrations != null then (.summary.failedMigrations | tostring) else "" end)
      ] | map(tostring + "\u0000") | add
    else
      error("expected JSON object")
    end
  ' "${stdout_file}" > "${jq_fields_file}" 2>/dev/null; then
    jq_fields=()
    while IFS= read -r -d '' field; do
      jq_fields+=("${field}")
    done < "${jq_fields_file}"
    if [[ "${#jq_fields[@]}" -eq 10 ]]; then
      out_ok="${jq_fields[0]}"
      if [[ -n "${jq_fields[1]}" ]]; then
        out_exit_code="${jq_fields[1]}"
      fi
      out_error_code="${jq_fields[2]}"
      out_error="${jq_fields[3]}"
      out_version_id="${jq_fields[4]}"
      out_version_status="${jq_fields[5]}"
      out_migrations_applied="${jq_fields[6]}"
      out_scripts_applied="${jq_fields[7]}"
      out_failed_tenants="${jq_fields[8]}"
      out_failed_migrations="${jq_fields[9]}"
      out_json="$(cat "${stdout_file}")"
    fi
  fi
fi

if [[ -z "${out_error}" && "${rc}" -ne 0 && -s "${stderr_file}" ]]; then
  out_error="$(head -n 1 "${stderr_file}")"
fi

if [[ -n "${GITHUB_OUTPUT:-}" ]]; then
  delim="EOF_$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')"
  {
    printf 'ok<<%s\n%s\n%s\n' "${delim}" "${out_ok}" "${delim}"
    printf 'exit-code<<%s\n%s\n%s\n' "${delim}" "${out_exit_code}" "${delim}"
    printf 'error-code<<%s\n%s\n%s\n' "${delim}" "${out_error_code}" "${delim}"
    printf 'error<<%s\n%s\n%s\n' "${delim}" "${out_error}" "${delim}"
    printf 'version-id<<%s\n%s\n%s\n' "${delim}" "${out_version_id}" "${delim}"
    printf 'version-status<<%s\n%s\n%s\n' "${delim}" "${out_version_status}" "${delim}"
    printf 'migrations-applied<<%s\n%s\n%s\n' "${delim}" "${out_migrations_applied}" "${delim}"
    printf 'scripts-applied<<%s\n%s\n%s\n' "${delim}" "${out_scripts_applied}" "${delim}"
    printf 'failed-tenants<<%s\n%s\n%s\n' "${delim}" "${out_failed_tenants}" "${delim}"
    printf 'failed-migrations<<%s\n%s\n%s\n' "${delim}" "${out_failed_migrations}" "${delim}"
    printf 'json<<%s\n%s\n%s\n' "${delim}" "${out_json}" "${delim}"
  } >> "${GITHUB_OUTPUT}"
fi

if [[ "${rc}" -ne 0 ]]; then
  err_msg="${out_error:-migrator ${cmd} exited with code ${rc}}"
  echo "::error title=migrator ${cmd} failed (exit ${rc})::$(escape_annotation "${err_msg}")"
fi

if [[ "${write_summary}" == "true" && -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
  result_badge="✅ Success"
  if [[ "${rc}" -ne 0 ]]; then
    result_badge="❌ Failed"
  fi
  {
    printf '### migrator `%s` — %s\n\n' "${cmd}" "${result_badge}"
    printf '| Field | Value |\n'
    printf '| --- | --- |\n'
    printf '| Command | `%s` |\n' "${cmd}"
    printf '| Version | `%s` |\n' "${resolved_tag}"
    printf '| Exit code | `%s` |\n' "${out_exit_code}"
    if [[ -n "${effective_version_name}" ]]; then
      printf '| Version name | %s |\n' "$(escape_md_cell "${effective_version_name}")"
    fi
    if [[ -n "${out_version_id}" ]]; then
      printf '| Version ID | `%s` |\n' "${out_version_id}"
    fi
    if [[ -n "${out_version_status}" ]]; then
      printf '| Status | `%s` |\n' "${out_version_status}"
    fi
    if [[ -n "${out_migrations_applied}" ]]; then
      printf '| Migrations applied | `%s` |\n' "${out_migrations_applied}"
    fi
    if [[ -n "${out_scripts_applied}" ]]; then
      printf '| Scripts applied | `%s` |\n' "${out_scripts_applied}"
    fi
    if [[ -n "${out_failed_tenants}" ]]; then
      printf '| Failed tenants | `%s` |\n' "${out_failed_tenants}"
    fi
    if [[ -n "${out_failed_migrations}" ]]; then
      printf '| Failed migrations | `%s` |\n' "${out_failed_migrations}"
    fi
    if [[ -n "${out_error_code}" ]]; then
      printf '| Error code | `%s` |\n' "${out_error_code}"
    fi
    if [[ -n "${out_error}" ]]; then
      printf '| Error | %s |\n' "$(escape_md_cell "${out_error}")"
    fi
    printf '\n'
  } >> "${GITHUB_STEP_SUMMARY}"
fi

exit "${rc}"
