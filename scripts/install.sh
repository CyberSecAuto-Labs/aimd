#!/usr/bin/env sh
# Install the latest aimd Linux package (.deb or .rpm).
# Detects architecture and package manager, downloads the matching release
# asset, checks it against the release's checksums, and installs it.
# Override the version with: VERSION=0.1.0 sh install.sh
set -eu

REPO="CyberSecAuto-Labs/aimd"

arch=$(uname -m)
case "$arch" in
	x86_64 | amd64) arch=amd64 ;;
	aarch64 | arm64) arch=arm64 ;;
	*)
		echo "unsupported architecture: $arch" >&2
		exit 1
		;;
esac

if command -v dpkg >/dev/null 2>&1; then
	fmt=deb
	install_cmd="dpkg -i"
elif command -v rpm >/dev/null 2>&1; then
	fmt=rpm
	# Like dpkg, this also replaces the installed version, whichever that is.
	install_cmd="rpm -U --oldpackage --replacepkgs"
else
	echo "no supported package manager found (need dpkg or rpm)" >&2
	exit 1
fi

if command -v sha256sum >/dev/null 2>&1; then
	sha_cmd="sha256sum"
elif command -v shasum >/dev/null 2>&1; then
	sha_cmd="shasum -a 256"
else
	echo "cannot verify the download (need sha256sum or shasum)" >&2
	exit 1
fi

# Print the first release tag in a GitHub API response, or nothing.
first_tag() {
	curl -fsL "https://api.github.com/repos/${REPO}/$1" |
		grep '"tag_name"' | head -n1 | cut -d'"' -f4
}

version="${VERSION:-}"
if [ -z "$version" ]; then
	# releases/latest ignores pre-releases, so fall back to the newest of any kind.
	version=$(first_tag "releases/latest")
	[ -n "$version" ] || version=$(first_tag "releases?per_page=1")
fi
version="${version#v}"
case "$version" in
	"")
		echo "could not determine the latest version (set VERSION to override)" >&2
		exit 1
		;;
	*[!0-9A-Za-z.+-]*)
		echo "invalid version: $version" >&2
		exit 1
		;;
esac

file="aimd_${version}_linux_${arch}.${fmt}"
base_url="https://github.com/${REPO}/releases/download/v${version}"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

echo "Downloading ${file}..."
curl -fSL -o "${tmp}/${file}" "${base_url}/${file}"
curl -fsSL -o "${tmp}/checksums.txt" "${base_url}/checksums.txt"

echo "Verifying checksum..."
expected=$(awk -v f="$file" '$2 == f { print $1 }' "${tmp}/checksums.txt")
actual=$($sha_cmd "${tmp}/${file}" | cut -d' ' -f1)
if [ -z "$expected" ] || [ "$expected" != "$actual" ]; then
	echo "checksum mismatch for ${file}, not installing it" >&2
	echo "  expected: ${expected:-not listed in checksums.txt}" >&2
	echo "  actual:   ${actual}" >&2
	exit 1
fi

echo "Installing aimd ${version} (${arch}, ${fmt})..."
if [ "$(id -u)" -eq 0 ]; then
	$install_cmd "${tmp}/${file}"
else
	sudo $install_cmd "${tmp}/${file}"
fi

echo "Done. Run 'aimd --help' to get started."
