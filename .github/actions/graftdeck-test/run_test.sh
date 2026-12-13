#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
export REAL_CURL
REAL_CURL=$(command -v curl)
cat >"$tmp/curl" <<'FAKE_CURL'
#!/usr/bin/env bash
set -euo pipefail
args=("$@")
auth= method= endpoint= host= body= maxtime=
while (($#)); do
  case $1 in
    --header) IFS= read -r auth <"${2#@}"; shift ;;
    --max-time) [[ $2 =~ ^[1-9][0-9]*$ ]]; maxtime=$2; shift ;;
    --data-binary) body=$2; shift ;;
    --output) output=$2; shift ;;
    -X) method=$2; shift ;;
    -H) case $2 in Upload-Offset:*) offset=${2##* }; esac; shift ;;
    file://*) exec "$REAL_CURL" "${args[@]}" ;;
    https://panel.example/*) host=panel endpoint=${1#https://panel.example} ;;
    https://token.example/*) host=token endpoint=${1#https://token.example} ;;
    https://api.github.example/*) host=github endpoint=${1#https://api.github.example} ;;
  esac
  shift
done
[[ -n $method ]] || if [[ -n $body ]]; then method=POST; else method=GET; fi
# a JSON body may come on stdin (it can hold a token, so it stays off the command line)
if [[ $body == @- && $endpoint != /api/uploads/* ]]; then body=$(cat); fi
printf '%s %s %s\n' "$host" "$method" "$endpoint" >>"$FAKE_DIR/requests"
printf '%s %s\n' "$endpoint" "$maxtime" >>"$FAKE_DIR/maxtimes"
case $host in
  token)
    [[ $auth == 'Authorization: Bearer fake-request-token' ]] || exit 21
    [[ $endpoint == '/id?api-version=2.0&audience=https%3A%2F%2Fpanel.example' ]] || exit 22
    printf '%s\n' '{"value":"fake.oidc.jwt"}'
    exit ;;
  github)
    [[ $auth == 'Authorization: Bearer fake-github-token' ]] || exit 23
    case $method:$endpoint in
      'GET:/repos/octo/app/issues/7/comments?per_page=100&page=1')
        if [[ $SCENARIO == preview-update ]]; then
          printf '%s\n' '[{"id":1,"user":{"login":"someone"},"body":"<!-- graftdeck-preview -->forged"},{"id":55,"user":{"login":"github-actions[bot]"},"body":"<!-- graftdeck-preview -->\nold"}]'
        else
          printf '%s\n' '[{"id":1,"user":{"login":"someone"},"body":"hi"}]'
        fi ;;
      POST:/repos/octo/app/issues/7/comments|PATCH:/repos/octo/app/issues/comments/55)
        printf '%s\n' "$body" >"$FAKE_DIR/comment"
        printf '%s\n' '{"id":55}' ;;
      *) exit 14 ;;
    esac
    exit ;;
esac
# (bash 3.2, macOS, does not stop for a failed [[ ]] under set -e: the checks exit themselves)
[[ $endpoint == /oauth/ci/github || $auth == "Authorization: Bearer $FAKE_TOKEN" ]] || exit 24
case $endpoint in
  /oauth/ci/github)
    [[ -z $auth ]] || exit 25
    jq -e --argjson want "$FAKE_WANT" '.token == "fake.oidc.jwt" and .org == "" and .ttl_seconds == $want' >/dev/null <<<"$body"
    jq -nc --argjson ttl "$FAKE_GRANT" '{token:"gdk_0123abcd",ttl_seconds:$ttl,role:"developer",org:"o_1"}'
    ;;
  /api/sessions/session-1/run)
    printf '%s\n' '{"id":"j1-4","state":"running"}'
    ;;
  '/api/jobs/j1-4?wait=1')
    printf '%s\n' '{"state":"done","result":{"running":"lab.app"}}'
    ;;
  '/api/sessions/session-1/live?role=view')
    printf '%s\n' '{"url":"https://device.example/live/session-1?t=linksecret","expires":"2026-12-14T12:00:00.5Z","control":false}'
    ;;
  /api/uploads)
    jq -e '.name == "app # test.zip" and .size == 11' >/dev/null <<<"$body"
    printf '%s\n' '{"upload":{"id":"up_input"},"chunk":5}'
    ;;
  /api/uploads/up_input)
    cat >>"$FAKE_DIR/uploaded"
    [[ $body == @- ]]
    case $offset in
      0) printf '%s\n' '{"id":"up_input","received":5,"done":false}' ;;
      5) printf '%s\n' '{"id":"up_input","received":10,"done":false}' ;;
      10) printf '%s\n' '{"id":"up_reused","received":11,"done":true}' ;;
      *) exit 12 ;;
    esac
    ;;
  /api/sessions)
    if [[ -n $GD_BUNDLE ]]; then
      jq -e '.backend == "android" and .upload == "up_reused" and .git == ""' >/dev/null <<<"$body"
    else
      jq -e '.backend == "x86sim" and .upload == "" and .git == "https://github.com/example/project.git" and .git_ref == "main"' >/dev/null <<<"$body"
    fi
    printf '%s\n' '{"id":"j1-1","session_id":"session-1","state":"running"}'
    ;;
  '/api/jobs/j1-1?wait=1')
    if [[ ! -e $FAKE_DIR/opened ]]; then
      : >"$FAKE_DIR/opened"
      printf '%s\n' '{"state":"running"}'
    else
      printf '%s\n' '{"state":"done","result":{"state":"ready"}}'
    fi
    ;;
  /api/sessions/session-1/test)
    if [[ -n $GD_BUNDLE ]]; then
      jq -e '.test_bundle == "test.apk" and .app == "app.apk" and .retry_failed == 0' >/dev/null <<<"$body"
    else
      jq -e '.scheme == "CI Tests" and .target == "UnitTests" and .retry_failed == 2' >/dev/null <<<"$body"
    fi
    printf '%s\n' '{"id":"j1-2","state":"running"}'
    ;;
  '/api/jobs/j1-2?wait=1')
    state=done
    if [[ $SCENARIO == infrastructure ]]; then state=failed; fi
    failed=0
    if [[ $SCENARIO == assertions ]]; then failed=1; fi
    jq -nc --arg state "$state" --argjson failed "$failed" '{ $state, result:{id:"test-123",junit:"junit.xml",passed:1,skipped:2,$failed}}'
    ;;
  /api/sessions/session-1/test/test-123/junit.xml)
    printf '%s\n' '<testsuite><testcase name="example"/></testsuite>' >"$output"
    ;;
  /api/sessions/session-1/down)
    printf '%s\n' '{"id":"j1-3","state":"running"}'
    ;;
  '/api/jobs/j1-3?wait=1')
    printf '%s\n' '{"state":"done"}'
    ;;
  *) exit 13 ;;
esac
FAKE_CURL
chmod +x "$tmp/curl"
export PATH="$tmp:$PATH"
export RUNNER_TEMP="$tmp" GITHUB_OUTPUT="$tmp/output" FAKE_DIR="$tmp" FAKE_TOKEN=fake-ci-token
export GD_PANEL_URL=https://panel.example GD_AGENT_TOKEN=fake-ci-token GD_TIMEOUT=10 GD_REQUEST_TIMEOUT=4
export GD_DEVICE='' GD_RUNTIME='' GD_COMPONENT=''
export GD_BACKEND=android GD_BUNDLE="$tmp/app # test.zip" GD_APP=app.apk GD_TEST_BUNDLE=test.apk
export GD_GIT='' GD_GIT_REF='' GD_SCHEME='' GD_TARGET=''
printf 'zip\000raw\377apk' >"$GD_BUNDLE"

export SCENARIO=assertions
bash run.sh
cmp "$GD_BUNDLE" "$tmp/uploaded"
grep -qx 'failed=1' "$GITHUB_OUTPUT"
grep -qx 'junit=.*graftdeck-session-1-junit.xml' "$GITHUB_OUTPUT"
grep -qx 'panel GET /api/jobs/j1-3?wait=1' "$tmp/requests"
if FAILED=1 bash run.sh check; then
  printf '%s\n' 'A failed test passed the CI verdict' >&2
  exit 1
fi

export GD_BACKEND=x86sim GD_BUNDLE='' GD_APP='' GD_TEST_BUNDLE=''
export GD_GIT=https://github.com/example/project.git GD_GIT_REF=main GD_SCHEME='CI Tests' GD_TARGET=UnitTests
export GD_RETRY_FAILED=2
export SCENARIO=pass
: >"$GITHUB_OUTPUT"
: >"$tmp/requests"
bash run.sh
grep -qx 'failed=0' "$GITHUB_OUTPUT"
FAILED=0 bash run.sh check
grep -qx 'panel POST /api/sessions/session-1/down' "$tmp/requests"

export SCENARIO=infrastructure
: >"$GITHUB_OUTPUT"
: >"$tmp/requests"
if bash run.sh; then
  printf '%s\n' 'A failed engine completed the action' >&2
  exit 1
fi
grep -qx 'junit=.*graftdeck-session-1-junit.xml' "$GITHUB_OUTPUT"
grep -qx 'panel POST /api/sessions/session-1/down' "$tmp/requests"

# GitHub OIDC instead of a stored token: the ID token is exchanged for a Graftdeck token that the rest of the run uses
export GD_AGENT_TOKEN='' FAKE_TOKEN=gdk_0123abcd SCENARIO=pass GD_TIMEOUT=200 GD_REQUEST_TIMEOUT=100 FAKE_WANT=360 FAKE_GRANT=230
export ACTIONS_ID_TOKEN_REQUEST_URL='https://token.example/id?api-version=2.0' ACTIONS_ID_TOKEN_REQUEST_TOKEN=fake-request-token
: >"$GITHUB_OUTPUT"
: >"$tmp/requests"
: >"$tmp/maxtimes"
out=$(bash run.sh 2>&1)
grep -qx 'failed=0' "$GITHUB_OUTPUT"
grep -qx '::add-mask::fake.oidc.jwt' <<<"$out"
grep -qx '::add-mask::gdk_0123abcd' <<<"$out"
# 230 s granted is less than the 200 + 100 + 60 s asked for: the run is limited (230 - 100 - 60 s) so the release still
# fits in the token's life, and its requests wait no longer than that
grep -qx 'The trust rule grants 230s: the run is limited to 70s.' <<<"$out"
opened_within=$(awk '$1 == "/api/sessions" { print $2 }' "$tmp/maxtimes")
if [[ ! $opened_within =~ ^[0-9]+$ ]] || ((opened_within > 70)); then
  printf 'The session was opened with a %ss wait, past the token-limited run\n' "$opened_within" >&2
  exit 1
fi
[[ $(head -n 2 "$tmp/requests") == $'token GET /id?api-version=2.0&audience=https%3A%2F%2Fpanel.example\npanel POST /oauth/ci/github' ]] || exit 26
grep -qx 'panel POST /api/sessions/session-1/down' "$tmp/requests"
if grep -q 'fake.oidc.jwt\|fake-request-token' "$tmp/requests"; then
  printf '%s\n' 'A token reached a request line' >&2
  exit 1
fi
# the lifetime asked for, granted in full: the run keeps its own deadline
export FAKE_GRANT=360
out=$(bash run.sh 2>&1)
if grep -q 'limited to' <<<"$out"; then
  printf '%s\n' 'A full grant limited the run' >&2
  exit 1
fi
unset ACTIONS_ID_TOKEN_REQUEST_URL
if out=$(bash run.sh 2>&1); then
  printf '%s\n' 'OIDC without id-token: write ran' >&2
  exit 1
fi
grep -q 'id-token: write' <<<"$out"

# PR preview: build and launch, a watch-only link, one comment created and then updated; the session stays open
export GD_AGENT_TOKEN=fake-ci-token FAKE_TOKEN=fake-ci-token GD_TIMEOUT=10 GD_REQUEST_TIMEOUT=4 GD_PREVIEW=true GD_GITHUB_TOKEN=fake-github-token
export GITHUB_API_URL=https://api.github.example GITHUB_REPOSITORY=octo/app GITHUB_SHA=0000000 GITHUB_EVENT_PATH="$tmp/event.json"
printf '%s\n' '{"pull_request":{"number":7,"head":{"sha":"abcdef1234567"}}}' >"$GITHUB_EVENT_PATH"
for SCENARIO in preview-new preview-update; do
  export SCENARIO
  : >"$GITHUB_OUTPUT"
  : >"$tmp/requests"
  rm -f "$tmp/opened" "$tmp/comment"
  out=$(bash run.sh 2>&1)
  grep -qx 'session=session-1' "$GITHUB_OUTPUT"
  grep -qx 'preview-expires=2026-12-14T12:00:00.5Z' "$GITHUB_OUTPUT"
  grep -qx 'panel POST /api/sessions/session-1/run' "$tmp/requests"
  grep -qx 'panel POST /api/sessions/session-1/live?role=view' "$tmp/requests"
  if grep -q '/down\|/test' "$tmp/requests"; then
    printf '%s\n' 'The preview closed its session or ran tests' >&2
    exit 1
  fi
  jq -e '.body | startswith("<!-- graftdeck-preview -->") and contains("(https://device.example/live/session-1?t=linksecret) (watch)")
    and contains("expires at 2026-12-14T12:00:00Z") and contains("`abcdef1234567`") and (contains("fake-ci-token") or contains("fake-github-token") | not)' \
    "$tmp/comment" >/dev/null
  grep -qx '::add-mask::https://device.example/live/session-1?t=linksecret' <<<"$out"
done
grep -qx 'github PATCH /repos/octo/app/issues/comments/55' "$tmp/requests"
printf '%s\n' '6 Graftdeck action scenarios passed'
