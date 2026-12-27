#!/bin/sh
# Installs a release of sealab below one prefix. install.md, beside this file,
# says what it writes: keep the two the same.
#
# Each command is in a function, and the last line calls main. So a download of
# this script that ends early runs nothing.

main() {
	set -eu
	releases=${SEALAB_RELEASES:-https://github.com/olix0r/sealab/releases}
	releases=${releases%/}
	version='' prefix='' images='' dry=''
	while [ $# -gt 0 ]; do
		case $1 in
		--version) value "$@"; version=$2; shift ;;
		--prefix) value "$@"; prefix=$2; shift ;;
		--image)
			value "$@"
			# The name is a part of a path.
			case $2 in *[!a-z0-9-]*) die "--image $2: not a name of an image" ;; esac
			images="$images $2"
			shift
			;;
		--dry-run) dry=1 ;;
		*) die "unknown argument $1; usage: install.sh [--version VERSION] [--prefix DIR] [--image NAME]... [--dry-run]" ;;
		esac
		shift
	done
	[ -z "$version" ] || check_version

	for tool in uname curl tar gzip sha256sum mktemp mkdir cp chmod mv rm rmdir; do
		command -v "$tool" >/dev/null 2>&1 || die "this script needs $tool, which is not in PATH"
	done
	system=$(uname -s) machine=$(uname -m)
	[ "$system $machine" = "Linux x86_64" ] || die "sealab has a release for Linux on x86-64 alone; this is $system on $machine"
	if [ -z "$prefix" ]; then
		[ -n "${HOME:-}" ] || die "HOME is not set: give --prefix DIR"
		prefix=$HOME/.local
	fi
	case $prefix in /*) ;; *) prefix=$PWD/$prefix ;; esac
	prefix=${prefix%/}

	tmp=$(mktemp -d) || die "cannot make a temporary directory"
	new=.sealab-new.$$
	made=''
	trap cleanup EXIT
	trap 'exit 129' HUP
	trap 'exit 130' INT
	trap 'exit 143' TERM

	if [ -n "$version" ]; then
		get "$releases/download/$version/SHA256SUMS" SHA256SUMS
	else
		get "$releases/latest/download/SHA256SUMS" SHA256SUMS
		newest
	fi
	archive=sealab-$version-linux-amd64.tar.gz
	files=$archive
	for image in $images; do
		files="$files $image-$version-linux-amd64.oci.tar"
	done
	# No download starts before SHA256SUMS names each file.
	for file in $files; do
		sum_of "$file" >/dev/null
	done
	for file in $files; do
		get "$releases/download/$version/$file" "$file"
		sum=$(sha256sum <"$tmp/$file")
		[ "${sum%% *}" = "$(sum_of "$file")" ] || die "$file: the sum differs from that in SHA256SUMS"
	done

	unpack
	for image in $images; do
		file=$image-$version-linux-amd64.oci.tar
		mv "$tmp/$file" "$tmp/x/share/sealab/$version/$file"
		printf '%s\n' "share/sealab/$version/$file" >>"$tmp/files"
	done

	: >"$tmp/change"
	while IFS= read -r name; do
		[ ! -d "$prefix/$name" ] || die "$prefix/$name is a directory"
		same || printf '%s\n' "$name" >>"$tmp/change"
	done <"$tmp/files"
	if [ -n "$dry" ]; then
		while IFS= read -r name; do
			echo "would write $prefix/$name"
		done <"$tmp/change"
		echo "dry run of $version: nothing is written"
		return
	fi
	replace

	[ -s "$tmp/change" ] || echo "sealab $version is already in $prefix"
	for image in $images; do
		echo "podman load -i \"$prefix/share/sealab/$version/$image-$version-linux-amd64.oci.tar\""
	done
	case :$PATH: in
	*:"$prefix/bin":*) ;;
	*) echo "$prefix/bin is not in PATH; add it: export PATH=\"$prefix/bin:\$PATH\"" ;;
	esac
	echo "next: sealab host install"
}

die() {
	echo "install.sh: $*" >&2
	exit 1
}

# value checks that the option $1 has a value.
value() {
	[ $# -ge 2 ] && [ -n "$2" ] || die "$1 needs a value"
}

# The version is a part of each path and URL.
check_version() {
	case $version in
	*[!0-9A-Za-z.-]* | *..*) die "$version is not a version, such as v0.1.0" ;;
	v[0-9]*) ;;
	*) die "$version is not a version, such as v0.1.0" ;;
	esac
}

get() {
	curl -fsSL -o "$tmp/$2" "$1" || die "cannot get $1"
}

# newest takes the version from the name of the archive in SHA256SUMS.
newest() {
	while read -r _ name; do
		case ${name#\*} in
		sealab-v[0-9]*-linux-amd64.tar.gz)
			version=${name#\*}
			version=${version#sealab-}
			version=${version%-linux-amd64.tar.gz}
			;;
		esac
	done <"$tmp/SHA256SUMS"
	[ -n "$version" ] || die "SHA256SUMS names no archive of sealab"
	check_version
	case $version in *-*) die "the newest release is a prerelease: give --version $version" ;; esac
}

sum_of() {
	while read -r sum name; do
		if [ "${name#\*}" = "$1" ]; then
			echo "$sum"
			return
		fi
	done <"$tmp/SHA256SUMS"
	die "SHA256SUMS does not name $1"
}

# unpack unpacks the archive into $tmp/x, and lists its files in $tmp/files.
# It takes nothing that a release does not hold.
unpack() {
	tar -tvzf "$tmp/$archive" >"$tmp/long" || die "$archive: tar cannot read it"
	while IFS= read -r line; do
		case $line in
		-* | d*) ;;
		*) die "$archive holds what is no file and no directory: $line" ;;
		esac
	done <"$tmp/long"
	tar -tzf "$tmp/$archive" >"$tmp/names" || die "$archive: tar cannot read it"
	: >"$tmp/files"
	program=''
	while IFS= read -r name; do
		name=${name#./}
		case /$name/ in
		*/../* | //?* | *\\*) die "$archive holds a name that leaves the prefix: $name" ;;
		esac
		case $name in
		'' | bin/ | share/ | share/*/) continue ;;
		bin/sealab) program=1 ;;
		bin/sealab-tether | bin/sealab-bridge) ;;
		share/doc/sealab/* | "share/sealab/$version/"*) ;;
		*) die "$archive holds $name, which is no file of a release" ;;
		esac
		printf '%s\n' "$name" >>"$tmp/files"
	done <"$tmp/names"
	[ -n "$program" ] || die "$archive holds no bin/sealab"
	mkdir "$tmp/x" "$tmp/x/share" "$tmp/x/share/sealab" "$tmp/x/share/sealab/$version"
	tar -xzf "$tmp/$archive" -C "$tmp/x" || die "$archive: tar cannot unpack it"
}

# same says whether the prefix holds the file $name of the release already.
same() {
	[ -f "$prefix/$name" ] && [ ! -L "$prefix/$name" ] || return 1
	case $name in bin/*) [ -x "$prefix/$name" ] || return 1 ;; esac
	[ "$(sha256sum <"$tmp/x/$name")" = "$(sha256sum <"$prefix/$name")" ]
}

# replace copies each file beside its place, and then renames each into its
# place. A copy can fail or be stopped, and the old files are then whole. No
# signal stops the renames, so the files are of one version after them.
replace() {
	while IFS= read -r name; do
		make_dir "$prefix/${name%/*}"
		cp "$tmp/x/$name" "$prefix/$name$new" || die "cannot write $prefix/$name"
		case $name in
		bin/*) chmod 755 "$prefix/$name$new" ;;
		*) chmod 644 "$prefix/$name$new" ;;
		esac
	done <"$tmp/change"
	# A line to a pipe that is closed ends the run, so none is printed before
	# the last rename.
	trap '' HUP INT PIPE TERM
	while IFS= read -r name; do
		# An archive can name a file twice.
		[ -e "$prefix/$name$new" ] || continue
		mv -f "$prefix/$name$new" "$prefix/$name" ||
			die "cannot replace $prefix/$name: $prefix can hold files of two versions, so run this again"
	done <"$tmp/change"
	while IFS= read -r name; do
		echo "wrote $prefix/$name"
	done <"$tmp/change"
}

# make_dir makes a directory and those above it, and keeps their names, the
# deepest first, for cleanup.
make_dir() {
	[ -n "$1" ] && [ ! -d "$1" ] || return 0
	make_dir "${1%/*}"
	mkdir "$1" || die "cannot make the directory $1"
	made="$1
$made"
}

# cleanup removes what a run made and did not move into place.
cleanup() {
	if [ -f "$tmp/change" ]; then
		while IFS= read -r name; do
			rm -f "$prefix/$name$new"
		done <"$tmp/change"
	fi
	printf '%s' "$made" | while IFS= read -r dir; do
		rmdir "$dir" 2>/dev/null || :
	done
	rm -rf "$tmp"
}

# The braces make a cut "main" a syntax error.
{ main "$@"; }
