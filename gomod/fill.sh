#!/bin/sh
# Fills a Go module proxy for a realm, on the host, with the network
# (docs/reference/agents.md, "Go modules for a realm").
#
#   sh gomod/fill.sh STAGE GOMOD [MODULE@VERSION]...
#
# STAGE is a directory that the operator keeps from one fill to the next.
# GOMOD is a go.mod file. The fill downloads every module of its graph, and
# each MODULE@VERSION with what it needs, and checks each against Go's
# checksum database. STAGE/proxy is then a proxy that go reads as
# GOPROXY=file://STAGE/proxy, with the module files and with the files of the
# checksum database, so a task's own go checks a new module with no network.
# STAGE/modules lists what the proxy holds. A fill adds to the proxy and
# removes no module.
#
# The operator makes the volume once, and copies the proxy into it after each
# fill, through a task of a realm that holds the volume read-write:
#
#   bin/sealab volume new main.gomod
#   bin/sealab realm new gomod-fill --image base --volume main.gomod:gomod
#   tar -C STAGE/proxy -c . |
#       bin/sealab task run -i --realm gomod-fill base -- tar -x -C /vol/gomod
#
# A realm that builds holds the volume read-only, and four variables lead go
# to it:
#
#   bin/sealab realm new dev --volume main.src:src --volume main.gomod:gomod:ro \
#       --workdir /vol/src/sealab --memory 4G --image work \
#       --env GOPROXY=file:///vol/gomod --env GOSUMDB=sum.golang.org \
#       --env GOMODCACHE=/tmp/gomod --env GOPATH=/tmp/go
#
# GOPROXY holds no direct, so go never tries the network. With GOSUMDB=off, go
# takes whatever the volume holds. The image's module cache is read-only, so
# GOMODCACHE names one of the task's own, in memory. go writes the tree head
# of the checksum database below GOPATH, and the home of the task's user is
# read-only. The task's module cache counts against the realm's memory limit:
# that of sealab had 62 MB after go vet and the tests.
#
# The copy writes file after file, so a go get of a new module during the copy
# can fail. Each realm that holds the volume reads every module in it. The
# volume holds each module as the fill found it, and learns of no retraction.
#
# A copy of go's download cache is not such a proxy. go checks a record of the
# checksum database against the newest tree head that it has seen, and reads
# the tiles of that head. The database answers each lookup with a tree head
# of its own, also two lookups of one minute. So the cache holds the tiles of
# the heads that this download saw, in the order that it saw them, and a task
# that meets the modules in another order asks for a tile that is not there.
#
# So the fill writes each lookup anew with one tree head, the newest that the
# download saw, and reads the tiles again for that head alone. A task's go
# then sees one head, whatever its order. The record and the head stay as the
# database signed them: go checks the head's signature and the record's place
# in the tree, and refuses a lookup with a changed sum.
#
# Do not keep the tiles of an earlier fill in place of the second download:
# they are the tiles of another head. Do not let a task keep its GOPATH from
# one fill to the next: the head that it remembers is then older than the
# proxy's, and go asks for the tiles that join the two, which no fill reads.
#
# The fill ends with a check: a go with a new state and no source but the
# proxy downloads every module. A fill whose check fails prints why and exits
# with a status that is not 0.

set -eu

[ $# -ge 2 ] || { echo "usage: sh gomod/fill.sh STAGE GOMOD [MODULE@VERSION]..." >&2; exit 2; }
mkdir -p "$1"
stage=$(cd "$1" && pwd)
gomod=$2
shift 2
[ -f "$gomod" ] || { echo "fill.sh: $gomod is no file" >&2; exit 2; }

name=sum.golang.org
# go's own variables of the host do not reach the fill. -modcacherw lets rm
# remove what go unpacks.
unset GOFLAGS GONOSUMDB GONOPROXY GOPRIVATE GOINSECURE GONOSUMCHECK GOEXPERIMENT
export GOMODCACHE="$stage/mod" GOPATH="$stage/gopath" GOFLAGS=-modcacherw
export GOPROXY=https://proxy.golang.org GOSUMDB=$name GOTOOLCHAIN=local GOWORK=off

download="$GOMODCACHE/cache/download"
db="$download/sumdb/$name"
latest="$GOPATH/pkg/sumdb/$name/latest"

# The first download. With no go.sum, go asks the database for every module.
rm -rf "$stage/module"
mkdir "$stage/module"
cp "$gomod" "$stage/module/go.mod"
cd "$stage/module"
for m in "$@"; do
	go get "$m"
done
go mod download all
cd "$stage"

[ -d "$db/lookup" ] && [ -s "$latest" ] || { echo "fill.sh: $gomod and the arguments name no module" >&2; exit 1; }

# One head for every lookup. A lookup is the record, an empty line, and the
# signed head; the file latest is a signed head.
find "$db/lookup" -type f | while read -r f; do
	{ sed '/^$/q' "$f"; cat "$latest"; } > "$f.new"
	mv "$f.new" "$f"
done
cp "$latest" "$stage/head"

# What the proxy holds: one lookup for each module, at its escaped path, in
# which "!x" stands for "X".
find "$db/lookup" -type f | sed "s|^$db/lookup/||" | awk '{
	out = ""
	for (i = 1; i <= length($0); i++) {
		c = substr($0, i, 1)
		if (c == "!") { i++; c = toupper(substr($0, i, 1)) }
		out = out c
	}
	print out
}' | sort > "$stage/modules"

# The second download: each module again, for the tiles of the one head. It
# also fetches the zip of a module that the first download read only the
# go.mod of, so that the check can download each module.
rm -rf "$db/tile"
xargs go mod download < "$stage/modules"
cmp -s "$latest" "$stage/head" || { echo "fill.sh: the tree head moved in the second download; run the fill again" >&2; exit 1; }

# The proxy is the download cache alone, with the file that tells go to read
# the database from the proxy.
: > "$db/supported"
find "$download" -name '*.lock' -exec rm -f {} +
find "$GOMODCACHE" -mindepth 1 -maxdepth 1 ! -name cache -exec rm -rf {} +
ln -sfn mod/cache/download "$stage/proxy"

# The check. The address of the HTTP proxy answers nothing, so a read that
# leaves the file proxy fails at once.
rm -rf "$stage/check"
mkdir "$stage/check"
cd "$stage/check"
if ! out=$(GOMODCACHE="$stage/check/mod" GOPATH="$stage/check/gopath" GOPROXY="file://$download" \
	HTTPS_PROXY=http://127.0.0.1:9 HTTP_PROXY=http://127.0.0.1:9 NO_PROXY= \
	xargs go mod download < "$stage/modules" 2>&1); then
	echo "fill.sh: the proxy does not pass with no network:" >&2
	echo "$out" >&2
	exit 1
fi
cd "$stage"
rm -rf "$stage/check" "$stage/module"

echo "proxy    $stage/proxy"
echo "modules  $(wc -l < "$stage/modules")"
echo "head     $(sed -n 2p "$stage/head")"
