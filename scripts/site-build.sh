#!/usr/bin/env bash
# site-build.sh [OUT]: the public guide site (GitHub Pages) in OUT (default _site): site/ (page, styles, router), the
# panel's guide renderer (internal/panel/web/js/docs.js, so the guides look as they do in the panel's Docs page), the
# guides of docs/guide and guides/index.json, their list in the order and words of docs/guide/README.md.
set -euo pipefail
cd "$(dirname "$0")/.."
OUT=${1:-_site}
rm -rf "$OUT"
mkdir -p "$OUT/guides"
cp site/index.html site/site.css site/site.js "$OUT/"
cp internal/panel/web/js/docs.js "$OUT/docs.js"
cp internal/panel/web/favicon.svg "$OUT/favicon.svg"
cp docs/brand/graftdeck-mark.svg "$OUT/mark.svg"
cp docs/brand/graftdeck-mark-dark.svg "$OUT/mark-dark.svg"
# the README's demo: the site plays the video and keeps the GIF for browsers without video
cp docs/screens/demo.mp4 docs/screens/demo.gif "$OUT/"
python3 -I - docs/guide "$OUT/guides" <<'PY'
import json, os, re, shutil, sys
src, out = sys.argv[1], sys.argv[2]
guides = []
for line in open(os.path.join(src, "README.md"), encoding="utf-8"):
    m = re.match(r"^\d+\.\s+\[([^\]]+)\]\(([a-z0-9-]+)\.md\)\s+[—-]\s+(.+?)\s*$", line)
    if m:
        title, name, about = m.groups()
        shutil.copyfile(os.path.join(src, name + ".md"), os.path.join(out, name + ".md"))
        about = about.replace("`", "")
        guides.append({"name": name, "title": title, "about": about[:1].upper() + about[1:]})
listed = {g["name"] for g in guides}
missing = sorted(f[:-3] for f in os.listdir(src) if f.endswith(".md") and f != "README.md" and f[:-3] not in listed)
if not guides or missing:
    sys.exit("docs/guide/README.md must list every guide (missing: %s)" % ", ".join(missing or ["all"]))
json.dump(guides, open(os.path.join(out, "index.json"), "w", encoding="utf-8"), ensure_ascii=False, indent=1)
print("%d guides" % len(guides))
PY
# the newest release tag (release candidates included) for the install commands: SITE_RELEASE, else the newest v* tag
tag=${SITE_RELEASE:-$(git tag --list 'v*' --sort=-creatordate | head -n 1)}
case "$tag" in v[0-9]*) printf '{"tag":"%s"}\n' "$tag" > "$OUT/release.json" ;; *) echo "no release tag: the install commands use releases/latest" >&2 ;; esac
# what this build is (its commit and the release its install commands name): the Pages workflow checks that the
# live site serves exactly this after each deploy
printf '{"commit":"%s","release":"%s"}\n' "${SITE_COMMIT:-$(git rev-parse HEAD)}" "${tag:-}" > "$OUT/build.json"
touch "$OUT/.nojekyll"
echo "site in $OUT"
