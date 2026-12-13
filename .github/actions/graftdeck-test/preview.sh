#!/usr/bin/env bash
# shellcheck disable=SC2154 # panel, deadline, session, die and the request helpers come from run.sh
# PR preview (preview: true): run the opened session's app, make an expiring live link to its screen and post it on the
# pull request, updating the action's earlier comment there. Sourced by run.sh after the session is ready; it uses
# run.sh's request helpers and $session. The comment holds the link and its expiry, never a token: the link is the
# engine's own expiring screen link (watch only unless preview-access is touch).

marker='<!-- graftdeck-preview -->'

github() {
  local remaining=$((deadline - SECONDS))
  ((remaining > 0)) || return 1
  curl --disable --silent --show-error --fail --globoff --max-time "$((remaining < GD_REQUEST_TIMEOUT ? remaining : GD_REQUEST_TIMEOUT))" \
    --header @<(printf 'Authorization: Bearer %s\n' "$GD_GITHUB_TOKEN") \
    -H 'Accept: application/vnd.github+json' -H 'X-GitHub-Api-Version: 2022-11-28' "$@"
}

preview() {
  local pr api run_job ran link url expires access body existing page list
  [[ -n ${GD_GITHUB_TOKEN:-} ]] || die "preview needs github-token (the workflow's token with pull-requests: write)."
  pr=${GD_PR:-}
  if [[ -z $pr && -n ${GITHUB_EVENT_PATH:-} && -f $GITHUB_EVENT_PATH ]]; then
    pr=$(jq -r '.pull_request.number // empty' "$GITHUB_EVENT_PATH")
  fi
  [[ $pr =~ ^[1-9][0-9]*$ ]] || die "preview runs for a pull request (pull_request event, or set pr-number)."
  [[ ${GITHUB_REPOSITORY:-} =~ ^[A-Za-z0-9-]+/[A-Za-z0-9._-]+$ ]] || die "GITHUB_REPOSITORY is not set."
  api=${GITHUB_API_URL:-https://api.github.com}
  api=${api%/}

  data=$(jq -nc --arg scheme "$GD_SCHEME" '{ $scheme }')
  run_job=$(json_request "$panel/api/sessions/$session/run" "$data" | job_id)
  ran=$(wait_job "$run_job") || die "Timed out or lost the run job."
  jq -e '.state == "done"' >/dev/null <<<"$ran" || die "The app did not build or launch. See the session's timeline in Graftdeck."

  access=
  [[ $GD_PREVIEW_ACCESS == touch ]] || access='?role=view'
  link=$(request -X POST "$panel/api/sessions/$session/live$access")
  url=$(jq -er '.url | select(type == "string" and test("^https?://[^\\s<>()\\[\\]]+$"))' <<<"$link") || die "Graftdeck gave no live link."
  expires=$(jq -er '.expires | select(type == "string")' <<<"$link") || die "The live link has no expiry."
  printf '::add-mask::%s\n' "$url"

  local what='watch'
  if jq -e '.control == true' >/dev/null <<<"$link"; then what='watch and touch'; fi
  local commit=${GITHUB_SHA:-}
  if [[ -n ${GITHUB_EVENT_PATH:-} && -f $GITHUB_EVENT_PATH ]]; then
    commit=$(jq -r --arg d "$commit" '.pull_request.head.sha // $d' "$GITHUB_EVENT_PATH")
  fi
  [[ $commit =~ ^[0-9a-f]{7,64}$ ]] || commit=unknown
  # shellcheck disable=SC2016 # the backticks are Markdown
  body=$(printf '%s\n### Graftdeck preview\n\n[Open the app on a live device](%s) (%s). The link expires at %s; push again for a new one.\n\nCommit `%s`, session `%s`.\n' \
    "$marker" "$url" "$what" "$(jq -rn --arg e "$expires" '$e | sub("\\.[0-9]+"; "")')" "$commit" "$session")

  # the action's own earlier comment (marker and author), as the CI summary comment does
  existing=
  for page in $(seq 1 20); do
    list=$(github "$api/repos/$GITHUB_REPOSITORY/issues/$pr/comments?per_page=100&page=$page") || die "Could not read the pull request's comments."
    existing=$(jq -r --arg m "$marker" '[.[] | select(.user.login == "github-actions[bot]" and (.body | startswith($m)))][0].id // empty' <<<"$list")
    [[ -n $existing ]] && break
    [[ $(jq 'length' <<<"$list") == 100 ]] || break
  done
  if [[ -n $existing ]]; then
    [[ $existing =~ ^[0-9]+$ ]] || die "Unexpected comment id."
    jq -nc --arg body "$body" '{ $body }' | github -X PATCH -H 'Content-Type: application/json' --data-binary @- \
      "$api/repos/$GITHUB_REPOSITORY/issues/comments/$existing" >/dev/null || die "Could not update the preview comment."
    printf 'Updated the preview comment on #%s.\n' "$pr"
  else
    jq -nc --arg body "$body" '{ $body }' | github -X POST -H 'Content-Type: application/json' --data-binary @- \
      "$api/repos/$GITHUB_REPOSITORY/issues/$pr/comments" >/dev/null || die "Could not post the preview comment."
    printf 'Posted the preview comment on #%s.\n' "$pr"
  fi
  printf 'session=%s\npreview-expires=%s\n' "$session" "$expires" >>"$GITHUB_OUTPUT"
  # the session stays open for the link; housekeeping closes it after session.idle_timeout
  session=
}
