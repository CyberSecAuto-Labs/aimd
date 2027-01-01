#!/usr/bin/env sh
# Publish the packages in a folder as the release of a tag, and then the Homebrew cask.
# Usage: publish.sh <tag> <folder>
#
# The release stays a draft until all files are there. Run it again with the same
# folder after a failure: it goes on where it stopped. It never replaces the files of a
# public release.
#
# GH_TOKEN writes to the releases of $GITHUB_REPOSITORY, HOMEBREW_TAP_TOKEN to the tap.
set -eu

tag=$1
cd "$2"
repo=$GITHUB_REPOSITORY
tap=${repo%/*}/homebrew-tap

if command -v sha256sum >/dev/null 2>&1; then
	sha256sum -c checksums.txt
else
	shasum -a 256 -c checksums.txt
fi
for file in *.deb *.rpm *.tar.gz *.cdx.json; do
	[ -e "$file" ] || continue
	awk -v f="$file" '$2 == f { found = 1 } END { exit !found }' checksums.txt || {
		echo "$file is not in checksums.txt" >&2
		exit 1
	}
done
# The names have no spaces.
files="checksums.txt $(awk '{ print $2 }' checksums.txt)"

# Looked up in the list, because only that also has drafts and fails without a connection.
draft=$(gh api --paginate "repos/$repo/releases" --jq ".[] | select(.tag_name == \"$tag\") | .draft")
case "$draft" in
	"")
		case "$tag" in
			*-*) kind=--prerelease ;;
			*) kind=--prerelease=false ;;
		esac
		# shellcheck disable=SC2086 # one argument for each file
		gh release create "$tag" --repo "$repo" --verify-tag --draft "$kind" --title "$tag" --notes-file CHANGELOG.md $files
		;;
	true)
		# shellcheck disable=SC2086
		gh release upload "$tag" --repo "$repo" --clobber $files
		;;
	false)
		if [ "$(gh release download "$tag" --repo "$repo" --pattern checksums.txt --output -)" != "$(cat checksums.txt)" ]; then
			echo "$tag is public already, with other files" >&2
			exit 1
		fi
		;;
	*)
		echo "there are several releases of $tag; delete the drafts first" >&2
		exit 1
		;;
esac
if [ "$draft" != false ]; then
	gh release edit "$tag" --repo "$repo" --draft=false
fi

cask=Casks/aimd.rb
GH_TOKEN=$HOMEBREW_TAP_TOKEN
export GH_TOKEN
old=$(gh api "repos/$tap/contents/$cask" --jq .sha)
if [ "$old" != "$(git hash-object "homebrew/$cask")" ]; then
	gh api --silent -X PUT "repos/$tap/contents/$cask" \
		-f message="Brew cask update for aimd version $tag" \
		-f content="$(base64 <"homebrew/$cask" | tr -d '\n')" -f sha="$old" \
		-f "committer[name]=github-actions[bot]" \
		-f "committer[email]=41898282+github-actions[bot]@users.noreply.github.com"
fi
