#!/usr/bin/env bash
# Installs the open-source skills listed in .agents/skills/external.json into
# .agents/skills/ from pinned commits (#262). The installed folders are
# git-ignored (.agents/skills/.gitignore): third-party files are never
# committed here. Re-running replaces them with the pinned versions.
#
# Usage: scripts/install-skills.sh
#        SKILLS_DIR=.claude/skills scripts/install-skills.sh   (Claude Code)
# Needs: git, python3.
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
manifest="$root/.agents/skills/external.json"
skills="$root/${SKILLS_DIR:-.agents/skills}"
cache="$root/.agents/.cache"
mkdir -p "$cache"

python3 - "$manifest" <<'PY' > "$cache/plan.tsv"
import json, sys
m = json.load(open(sys.argv[1]))
for name, s in m["sources"].items():
    print("source", name, s["repo"], s["commit"], sep="\t")
for k in m["skills"]:
    print("skill", k["name"], k["source"], k["path"], sep="\t")
PY

while IFS=$'\t' read -r kind a b c; do
  if [ "$kind" = source ]; then
    dir="$cache/$a"
    if [ ! -d "$dir/.git" ]; then
      git clone --quiet --filter=blob:none --no-checkout "$b" "$dir"
    fi
    git -C "$dir" fetch --quiet origin "$c" 2>/dev/null || git -C "$dir" fetch --quiet origin
    git -C "$dir" -c advice.detachedHead=false checkout --quiet "$c"
    echo "source $a at ${c:0:12}"
  else
    name="$a"; src="$cache/$b"; path="$c"
    dest="$skills/$name"
    rm -rf -- "${dest:?}"
    mkdir -p "$dest"
    (cd "$src/$path" && tar --exclude=.git -cf - .) | (cd "$dest" && tar -xf -)
    echo "installed $name"
  fi
done < "$cache/plan.tsv"

echo "Done. gstack skills need its own setup for browser features: see https://github.com/garrytan/gstack#install"
