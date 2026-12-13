#!/usr/bin/env bash
set -euo pipefail
if [[ ${1:-} == check ]]; then
  [[ ${FAILED:-} == 0 ]]
  exit
fi

die() { printf '%s\n' "$*" >&2; exit 1; }

panel=${GD_PANEL_URL%/}
if [[ ! $panel =~ ^https://[^/@?#]+(/[^?#]*)?$ && ! $panel =~ ^http://(localhost|127\.0\.0\.1|\[::1\])(:[0-9]+)?(/[^?#]*)?$ ]]; then
  die "Use an HTTPS panel URL, or HTTP on loopback."
fi
GD_AGENT_TOKEN=${GD_AGENT_TOKEN:-}
[[ $GD_AGENT_TOKEN != *$'\n'* && $GD_AGENT_TOKEN != *$'\r'* ]] || die "The agent token is malformed."
for seconds in "$GD_TIMEOUT" "$GD_REQUEST_TIMEOUT"; do
  [[ $seconds =~ ^[1-9][0-9]*$ ]] || die "Timeouts must be positive whole seconds."
done
GD_RETRY_FAILED=${GD_RETRY_FAILED:-0}
[[ $GD_RETRY_FAILED =~ ^[0-3]$ ]] || die "retry-failed must be a whole number from 0 to 3."
[[ -z $GD_BUNDLE || -z $GD_GIT ]] || die "Supply one app/test bundle or a public git URL."
[[ -n $GD_BUNDLE || $GD_GIT =~ ^https://[^/@?#]+/[^?#]+$ ]] || die "Supply a public HTTPS git URL without credentials or query parameters."
GD_PREVIEW=${GD_PREVIEW:-false}
[[ $GD_PREVIEW == true || $GD_PREVIEW == false ]] || die "preview is true or false."
GD_PREVIEW_ACCESS=${GD_PREVIEW_ACCESS:-view}
[[ $GD_PREVIEW_ACCESS == view || $GD_PREVIEW_ACCESS == touch ]] || die "preview-access is view or touch."

deadline=$((SECONDS + GD_TIMEOUT))
session=

# Without an agent token, sign in with the job's GitHub OIDC ID token (the workflow grants `id-token: write`): Graftdeck
# checks it against an organization's trust rule and gives a short-lived agent token. Neither token reaches the log
# (::add-mask::) or a command line (headers and bodies go through file descriptors).
if [[ -z $GD_AGENT_TOKEN ]]; then
  [[ -n ${ACTIONS_ID_TOKEN_REQUEST_URL:-} && -n ${ACTIONS_ID_TOKEN_REQUEST_TOKEN:-} ]] ||
    die "Supply agent-token, or give the job 'permissions: id-token: write' to sign in with GitHub OIDC."
  audience=${GD_OIDC_AUDIENCE:-$panel}
  id_token=$(curl --disable --silent --show-error --fail --globoff --max-time "$GD_REQUEST_TIMEOUT" \
    --header @<(printf 'Authorization: Bearer %s\n' "$ACTIONS_ID_TOKEN_REQUEST_TOKEN") \
    "$ACTIONS_ID_TOKEN_REQUEST_URL&audience=$(jq -rn --arg a "$audience" '$a | @uri')" |
    jq -er '.value | select(type == "string" and length > 0)') || die "GitHub gave no OIDC ID token."
  printf '::add-mask::%s\n' "$id_token"
  # the token must outlive the run and the session's release after it; the trust rule may grant less
  want=$((GD_TIMEOUT + GD_REQUEST_TIMEOUT + 60))
  ((want <= 86400)) || want=86400
  exchanged=$(jq -nc --arg token "$id_token" --arg org "${GD_OIDC_ORG:-}" --argjson ttl "$want" \
    '{ $token, $org, ttl_seconds: $ttl }' |
    curl --disable --silent --show-error --fail-with-body --globoff --max-time "$GD_REQUEST_TIMEOUT" \
      -H 'Content-Type: application/json' --data-binary @- "$panel/oauth/ci/github") ||
    die "Graftdeck refused the GitHub OIDC token: $(jq -r '.error // empty' <<<"${exchanged:-}" 2>/dev/null)"
  GD_AGENT_TOKEN=$(jq -er '.token | select(type == "string" and test("^gdk_[0-9a-f]+$"))' <<<"$exchanged") ||
    die "Graftdeck's token exchange gave no token."
  printf '::add-mask::%s\n' "$GD_AGENT_TOKEN"
  granted=$(jq -er '.ttl_seconds | select(type == "number" and . > 0) | floor' <<<"$exchanged") || die "The token exchange named no lifetime."
  # keep the run inside the token's life, with the release still before its end
  if ((granted < want)); then
    budget=$((granted - GD_REQUEST_TIMEOUT - 60))
    ((budget >= 60)) || die "The trust rule's tokens last ${granted}s, too short for request-timeout-seconds; raise its max_ttl_seconds."
    printf 'The trust rule grants %ss: the run is limited to %ss.\n' "$granted" "$budget" >&2
    deadline=$((SECONDS + budget))
  fi
  printf 'Signed in to Graftdeck with GitHub OIDC (%s, organization %s).\n' "$(jq -r '.role' <<<"$exchanged")" "$(jq -r '.org' <<<"$exchanged")"
fi
[[ -n $GD_AGENT_TOKEN ]] || die "An agent token is required."
request() {
  local remaining=$((deadline - SECONDS))
  ((remaining > 0)) || return 1
  curl --disable --silent --show-error --fail --globoff --max-time "$((remaining < GD_REQUEST_TIMEOUT ? remaining : GD_REQUEST_TIMEOUT))" \
    --header @<(printf 'Authorization: Bearer %s\n' "$GD_AGENT_TOKEN") "$@"
}
json_request() {
  local url=$1 data=$2
  request -H 'Content-Type: application/json' --data-binary "$data" "$url"
}
job_id() {
  jq -er '.id | select(type == "string" and test("^j[0-9-]+$"))'
}

wait_job() {
  local id=$1 job state status
  while ((SECONDS < deadline)); do
    job=$(request "$panel/api/jobs/$id?wait=1") || {
      status=$?
      if [[ $status == 28 ]]; then continue; fi
      return 1
    }
    state=$(jq -er '.state' <<<"$job") || return 1
    case $state in
      done|failed) printf '%s\n' "$job"; return ;;
      running) ;;
      *) return 1 ;;
    esac
  done
  return 1
}
cleanup() {
  local status=$? close_id closed
  trap - EXIT
  if [[ -n $session ]]; then
    deadline=$((SECONDS + GD_REQUEST_TIMEOUT))
    if ! close_id=$(request -X POST "$panel/api/sessions/$session/down" | job_id) ||
      ! closed=$(wait_job "$close_id") || ! jq -e '.state == "done"' >/dev/null <<<"$closed"; then
      printf 'Could not confirm release of Graftdeck session %s.\n' "$session" >&2
      status=1
    fi
  fi
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

upload=
if [[ -n $GD_BUNDLE ]]; then
  [[ -f $GD_BUNDLE ]] || die "App/test bundle is missing."
  bundle=$GD_BUNDLE
  [[ $bundle = /* ]] || bundle=$PWD/$bundle
  file_url="file://$(jq -nr --arg path "$bundle" '$path | split("/") | map(@uri) | join("/")')"
  size=
  headers=$(curl --disable --silent --show-error --fail --globoff --max-time "$GD_REQUEST_TIMEOUT" --head "$file_url")
  while IFS= read -r line; do
    if [[ $line == Content-Length:* ]]; then
      size=${line#Content-Length: }
      size=${size%$'\r'}
    fi
  done <<<"$headers"
  [[ $size =~ ^[1-9][0-9]*$ ]] || die "App/test bundle is empty or unreadable."
  data=$(jq -nc --arg name "${bundle##*/}" --argjson size "$size" '{name:$name,size:$size}')
  started=$(json_request "$panel/api/uploads" "$data")
  upload=$(jq -er '.upload.id | select(type == "string" and test("^up_[A-Za-z0-9_-]+$"))' <<<"$started")
  chunk=$(jq -er '.chunk | select(type == "number" and . > 0 and floor == .)' <<<"$started")
  offset=0
  while ((offset < size)); do
    end=$((offset + (chunk < size - offset ? chunk : size - offset)))
    remaining=$((deadline - SECONDS))
    ((remaining > 0)) || die "Timed out uploading app/test bundle."
    part=$(curl --disable --silent --show-error --fail --globoff --max-time "$remaining" \
      --range "$offset-$((end - 1))" "$file_url" |
      request -X PUT -H "Upload-Offset: $offset" --data-binary @- "$panel/api/uploads/$upload")
    offset=$(jq -er --argjson end "$end" --argjson size "$size" \
      'select(.received == $end and .done == ($end == $size)) | .received' <<<"$part")
    # A finished upload can reuse an existing identical upload in the team library.
    upload=$(jq -er '.id | select(type == "string" and test("^up_[A-Za-z0-9_-]+$"))' <<<"$part")
  done
fi

data=$(jq -nc --arg backend "$GD_BACKEND" --arg device "$GD_DEVICE" --arg runtime "$GD_RUNTIME" \
  --arg upload "$upload" --arg git "$GD_GIT" --arg git_ref "$GD_GIT_REF" \
  '{ $backend, $device, $runtime, $upload, $git, $git_ref }')
opened=$(json_request "$panel/api/sessions" "$data")
session=$(jq -er '.session_id | select(type == "string" and test("^[A-Za-z0-9_-]+$"))' <<<"$opened")
open_job=$(job_id <<<"$opened")
ready=$(wait_job "$open_job") || die "Timed out or lost the session open job."
jq -e '.state == "done" and .result.state == "ready"' >/dev/null <<<"$ready" || die "Graftdeck could not open the session."

if [[ $GD_PREVIEW == true ]]; then
  # shellcheck source-path=SCRIPTDIR source=preview.sh
  source "$(dirname "${BASH_SOURCE[0]}")/preview.sh"
  preview
  exit
fi

data=$(jq -nc --arg scheme "$GD_SCHEME" --arg target "$GD_TARGET" --arg app "$GD_APP" \
  --arg test_bundle "$GD_TEST_BUNDLE" --arg component "$GD_COMPONENT" --argjson retry_failed "$GD_RETRY_FAILED" \
  '{ $scheme, $target, $app, $test_bundle, $component, $retry_failed }')
test_job=$(json_request "$panel/api/sessions/$session/test" "$data" | job_id)
tested=$(wait_job "$test_job") || die "Timed out or lost the test job."
if jq -e '.result.junit == "junit.xml"' >/dev/null <<<"$tested"; then
  run=$(jq -er '.result.id | select(type == "string" and test("^test-[A-Za-z0-9_-]+$"))' <<<"$tested")
  junit="$RUNNER_TEMP/graftdeck-$session-junit.xml"
  request --output "$junit" "$panel/api/sessions/$session/test/$run/junit.xml"
  printf 'junit=%s\n' "$junit" >>"$GITHUB_OUTPUT"
fi
jq -e '.state == "done" and .result.junit == "junit.xml"' >/dev/null <<<"$tested" || die "The test run did not complete. See the session's Tests tab."
jq -r '.result | "\(.passed) passed, \(.failed) failed, \(.skipped) skipped"' <<<"$tested"
failed=$(jq -er '.result.failed | select(type == "number" and . >= 0 and floor == .)' <<<"$tested")
printf 'failed=%s\n' "$failed" >>"$GITHUB_OUTPUT"
