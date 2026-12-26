#!/usr/bin/env sh
# Print the tag the given commit should be released as, or nothing if it holds
# no change users would notice. Usage: next-version.sh [commit]
#
# A release needs a feat, fix or perf commit, or a breaking change, since the last
# tag. Commits scoped to ci do not count: they never reach the binary.
#
#   v0.1.0-alpha.10 -> v0.1.0-alpha.11   any release while on a pre-release
#   v0.1.0          -> v0.1.1            fix or perf
#   v0.1.0          -> v0.2.0            feat, or breaking while below 1.0
#   v1.2.3          -> v2.0.0            breaking
#
# Leaving a pre-release series (v0.1.0-alpha.N to v0.1.0) stays a manual tag.
set -eu

commit=${1:-HEAD}

# Already released, by this tag or a later one.
[ -z "$(git tag --contains "$commit" --list 'v*')" ] || exit 0

# versionsort.suffix sorts v0.1.0-alpha.1 before v0.1.0.
last=$(git -c versionsort.suffix=- tag --merged "$commit" --list 'v*' --sort=-v:refname | head -n1)
if [ -z "$last" ]; then
	echo "no version tag to count from; push the first one by hand" >&2
	exit 1
fi

subjects=$(git log --no-merges --format=%s "$last..$commit" | grep -vE '^[a-z]+\(ci\)' || true)
breaking=$(git log --no-merges --format=%B "$last..$commit" | grep -E '^BREAKING[ -]CHANGE: ' || true)
has() { printf '%s\n' "$subjects" | grep -qE "$1"; }

if [ -n "$breaking" ] || has '^[a-z]+(\([^)]*\))?!: '; then
	level=major
elif has '^feat(\([^)]*\))?: '; then
	level=minor
elif has '^(fix|perf)(\([^)]*\))?: '; then
	level=patch
else
	exit 0
fi

version=${last#v}
if printf '%s\n' "$version" | grep -qE '^[0-9]+\.[0-9]+\.[0-9]+-[a-z]+\.[0-9]+$'; then
	echo "v${version%.*}.$((${version##*.} + 1))"
	exit 0
fi
if ! printf '%s\n' "$version" | grep -qE '^[0-9]+\.[0-9]+\.[0-9]+$'; then
	echo "cannot count up from $last" >&2
	exit 1
fi

major=${version%%.*}
rest=${version#*.}
minor=${rest%%.*}
patch=${rest#*.}
[ "$level" != major ] || [ "$major" != 0 ] || level=minor
case "$level" in
	major) echo "v$((major + 1)).0.0" ;;
	minor) echo "v${major}.$((minor + 1)).0" ;;
	patch) echo "v${major}.${minor}.$((patch + 1))" ;;
esac
