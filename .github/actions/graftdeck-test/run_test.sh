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
while (($#)); do
  case $1 in
    --header) IFS= read -r auth <"${2#@}"; [[ $auth == 'Authorization: Bearer fake-ci-token' ]]; shift ;;
    --max-time) [[ $2 =~ ^[1-9][0-9]*$ ]]; shift ;;
    --data-binary) body=$2; shift ;;
    --output) output=$2; shift ;;
    -H) case $2 in Upload-Offset:*) offset=${2##* }; esac; shift ;;
    file://*) exec "$REAL_CURL" "${args[@]}" ;;
    https://panel.example/*) endpoint=${1#https://panel.example} ;;
  esac
  shift
done
[[ $auth == 'Authorization: Bearer fake-ci-token' ]]
printf '%s\n' "$endpoint" >>"$FAKE_DIR/requests"
case $endpoint in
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
export RUNNER_TEMP="$tmp" GITHUB_OUTPUT="$tmp/output" FAKE_DIR="$tmp"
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
grep -qx '/api/jobs/j1-3?wait=1' "$tmp/requests"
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
grep -qx '/api/sessions/session-1/down' "$tmp/requests"

export SCENARIO=infrastructure
: >"$GITHUB_OUTPUT"
: >"$tmp/requests"
if bash run.sh; then
  printf '%s\n' 'A failed engine completed the action' >&2
  exit 1
fi
grep -qx 'junit=.*graftdeck-session-1-junit.xml' "$GITHUB_OUTPUT"
grep -qx '/api/sessions/session-1/down' "$tmp/requests"
printf '%s\n' '3 Graftdeck action scenarios passed'
