#!/usr/bin/env bash
# github-setup.sh: applies the repository settings an open-source Graftdeck repository needs, once it exists on GitHub.
# It is safe to run again: every step sets the same state. A maintainer with admin rights runs it with the gh CLI:
#
#   DRY_RUN=1 bash scripts/github-setup.sh                 # print every call, change nothing
#   bash scripts/github-setup.sh [OWNER/NAME]              # default graftdeck/graftdeck
#
# What it sets (docs/RELEASING.md and CONTRIBUTING.md explain why):
#   - merging: squash only, the pull request title as the commit, branches deleted after merge, auto-merge allowed
#   - features: issues and discussions on, wiki and projects off; description, homepage and topics
#   - Actions: the workflow token reads by default and cannot approve pull requests; first-time contributors' runs
#     wait for a maintainer's approval
#   - security: Dependabot alerts and security updates, secret scanning with push protection, private vulnerability
#     reporting
#   - labels: the type, area and community labels the workflows and templates use
#   - a ruleset on main: pull requests with one approving review (code owners), the CI, PR title and PR tests checks green,
#     resolved conversations, linear history, no force pushes or deletion. Repository admins may bypass it.
#   - a ruleset on v* tags: only repository admins create, move or delete release tags; immutable releases
# Some of these GitHub offers free only to public repositories; while the repository is private those steps warn and
# the script goes on. Run it again after making the repository public. Uploading the social preview image
# (docs/brand/graftdeck-social.png) and the organization picture has no API: the script prints where to do it.
set -euo pipefail
REPO=${1:-graftdeck/graftdeck}
DRY_RUN=${DRY_RUN:-}
if ! [[ $REPO =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]]; then echo "usage: github-setup.sh [OWNER/NAME]" >&2; exit 2; fi

warnings=0
call() { # call DESCRIPTION gh-args... (stdin is passed on for --input -)
  local what=$1; shift
  if [ -n "$DRY_RUN" ]; then
    printf '[dry run] %s: gh %s\n' "$what" "$*"
    case " $* " in *" --input - "*) sed 's/^/    /' ;; esac
    return 0
  fi
  if gh "$@" >/dev/null; then
    printf 'ok    %s\n' "$what"
  else
    printf 'WARN  %s did not apply (see the message above)\n' "$what" >&2
    warnings=$((warnings + 1))
  fi
}

if [ -z "$DRY_RUN" ]; then
  gh auth status >/dev/null || { echo "sign in to the gh CLI first (gh auth login)" >&2; exit 1; }
  gh api "repos/$REPO" --jq .full_name >/dev/null || { echo "$REPO does not exist or you cannot see it" >&2; exit 1; }
fi

call "merge and feature settings" api --method PATCH "repos/$REPO" --input - <<'EOF'
{
  "description": "iOS and Android devices for teams and AI agents. No Mac required.",
  "homepage": "https://graftdeck.github.io/graftdeck/",
  "has_issues": true, "has_discussions": true, "has_wiki": false, "has_projects": false,
  "allow_squash_merge": true, "allow_merge_commit": false, "allow_rebase_merge": false,
  "squash_merge_commit_title": "PR_TITLE", "squash_merge_commit_message": "PR_BODY",
  "delete_branch_on_merge": true, "allow_auto_merge": true, "allow_update_branch": true
}
EOF

call "topics" api --method PUT "repos/$REPO/topics" --input - <<'EOF'
{"names": ["ios-simulator", "android-emulator", "device-farm", "mcp", "model-context-protocol", "ai-agents",
           "self-hosted", "wsl2", "cuttlefish", "x86sim", "mobile-testing"]}
EOF

call "workflow token reads by default" api --method PUT "repos/$REPO/actions/permissions/workflow" --input - <<'EOF'
{"default_workflow_permissions": "read", "can_approve_pull_request_reviews": false}
EOF

call "first-time contributors' workflow runs wait for approval" api --method PUT \
  "repos/$REPO/actions/permissions/fork-pr-contributor-approval" -f approval_policy=first_time_contributors

call "Dependabot alerts" api --method PUT "repos/$REPO/vulnerability-alerts"
call "Dependabot security updates" api --method PUT "repos/$REPO/automated-security-fixes"
call "private vulnerability reporting" api --method PUT "repos/$REPO/private-vulnerability-reporting"
call "secret scanning and push protection" api --method PATCH "repos/$REPO" --input - <<'EOF'
{"security_and_analysis": {"secret_scanning": {"status": "enabled"}, "secret_scanning_push_protection": {"status": "enabled"}}}
EOF

# name|colour|description
while IFS='|' read -r name color description; do
  [ -n "$name" ] || continue
  call "label $name" label create "$name" --repo "$REPO" --color "$color" --description "$description" --force </dev/null
done <<'EOF'
bug|d73a4a|Something does not work as documented (fix: titles)
enhancement|0e8a16|A new feature or a change in behaviour (feat: titles)
performance|5319e7|Faster or lighter (perf: titles)
documentation|0075ca|Documentation only (docs: titles)
test|bfd4f2|Tests only (test: titles)
refactor|c5def5|Code change without a behaviour change (refactor: titles)
ci|ededed|Build, CI and release tooling (build: and ci: titles)
chore|ededed|Housekeeping (chore: titles)
breaking-change|b60205|Changes something users or agents rely on (a ! title)
security|ee0701|A security fix or hardening
skip-changelog|ffffff|Left out of the release notes
no-tests-needed|ffffff|A maintainer agrees this code change needs no new test
dependencies|0366d6|Dependency updates
area: panel|1d76db|The web panel and device relay
area: ios|1d76db|x86sim and xnulinux engines, Xcode
area: android|1d76db|Cuttlefish and the Android Emulator
area: mcp|1d76db|The MCP server and agent tools
area: sessions|1d76db|Sessions, accounts and storage
area: installer|1d76db|install.sh, install.ps1 and their helpers
area: docs|1d76db|README, docs and examples
area: ci|1d76db|Workflows and release scripts
good first issue|7057ff|A good place to start contributing
help wanted|008672|The maintainers would welcome a pull request
question|d876e3|Better asked in Discussions
needs-triage|fbca04|Not yet looked at by a maintainer
duplicate|cfd3d7|Already reported
wontfix|ffffff|Will not be worked on
EOF

ruleset=$(cat <<'EOF'
{
  "name": "main",
  "target": "branch",
  "enforcement": "active",
  "conditions": {"ref_name": {"include": ["~DEFAULT_BRANCH"], "exclude": []}},
  "bypass_actors": [{"actor_id": 5, "actor_type": "RepositoryRole", "bypass_mode": "always"}],
  "rules": [
    {"type": "deletion"},
    {"type": "non_fast_forward"},
    {"type": "required_linear_history"},
    {"type": "pull_request", "parameters": {
      "required_approving_review_count": 1, "dismiss_stale_reviews_on_push": true, "require_code_owner_review": true,
      "require_last_push_approval": false, "required_review_thread_resolution": true,
      "allowed_merge_methods": ["squash"]}},
    {"type": "required_status_checks", "parameters": {
      "strict_required_status_checks_policy": false,
      "required_status_checks": [{"context": "Check and test"}, {"context": "PR title"}, {"context": "PR tests"}]}}
  ]
}
EOF
)
upsert_ruleset() { # upsert_ruleset NAME JSON
  local id=""
  if [ -z "$DRY_RUN" ]; then
    id=$(gh api "repos/$REPO/rulesets" --jq ".[] | select(.name == \"$1\") | .id" 2>/dev/null | head -n 1 || true)
    # an error answer (private repository on a free plan) is not an id
    [[ $id =~ ^[0-9]+$ ]] || id=""
  fi
  if [ -n "$id" ]; then
    call "ruleset $1 (update)" api --method PUT "repos/$REPO/rulesets/$id" --input - <<<"$2"
  else
    call "ruleset $1" api --method POST "repos/$REPO/rulesets" --input - <<<"$2"
  fi
}
upsert_ruleset main "$ruleset"

# Release tags (v*) are created, moved or deleted only by repository admins: a tag push publishes a release.
upsert_ruleset "release tags" "$(cat <<'EOF'
{
  "name": "release tags",
  "target": "tag",
  "enforcement": "active",
  "conditions": {"ref_name": {"include": ["refs/tags/v*"], "exclude": []}},
  "bypass_actors": [{"actor_id": 5, "actor_type": "RepositoryRole", "bypass_mode": "always"}],
  "rules": [{"type": "creation"}, {"type": "update"}, {"type": "deletion"}]
}
EOF
)"

# A published release's files and tag cannot be changed afterwards.
call "immutable releases" api --method PUT "repos/$REPO/immutable-releases"

cat <<EOF

By hand (GitHub has no API for these):
  - Social preview (shown for public repositories only): https://github.com/$REPO/settings > Social preview >
    upload docs/brand/graftdeck-social.png
  - Organization picture: https://github.com/organizations/${REPO%%/*}/settings/profile > upload
    docs/brand/graftdeck-avatar-512.png
EOF
if [ "$warnings" -gt 0 ]; then
  printf '\n%d step(s) did not apply. On a private repository rulesets, secret scanning and private vulnerability\nreporting need a paid plan; run this again once the repository is public.\n' "$warnings" >&2
fi
