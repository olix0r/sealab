# The job of the gate in the machine of the Nix checks. The gate gives it to
# the machine at each boot (ci/gate/build.go), so the disk and the commit do
# not choose it. It builds each line "NAME ATTR driver|-" of the file names,
# and writes to the output disk one tar: the directory gate, with what each
# build said, and the closure of each test driver. It judges nothing. The
# variables are for a test of the gate.
set -u
job=${GATE_JOB:-/run/job}
dev=${GATE_OUT_DEV:-/dev/disk/by-id/virtio-out}
root=${GATE_ROOT:-/}
state=${GATE_STATE:-/var/lib/gate}
# The store of the disk above this size loses its garbage.
gc=${GATE_GC:-34359738368}
# The seconds of one build, and of all builds together. The second is below the
# limit of the task, so that the job comes to its end after a build that hangs.
each=${GATE_TRY:-2400}
# The seconds that a build has after SIGTERM, before SIGKILL.
grace=${GATE_GRACE:-30}
end=$((SECONDS + ${GATE_BUDGET:-4500}))
echo GATE-UP
o=$job/out/gate
# An out-link keeps what it names from the garbage collector, so those of the
# last build go before this one starts.
rm -rf "$state/roots"
mkdir -p "$state/roots" "$o" "$job/src"
tar -xf "$job/src.tar" -C "$job/src" || exit 1

# attempt NAME ATTR TRY builds ATTR of the flake of the commit. The status x is 124 for a build that met its own limit, and late for one that
# the limit of all builds cut, or that had no time to start.
attempt() {
	x=late
	: > "$o/$1.$3.log"
	left=$((end - SECONDS))
	limit=$((left < each ? left : each))
	# timeout takes 0 as no limit.
	if [ "$limit" -gt 0 ]; then
		began=$SECONDS
		timeout -k "$grace" "$limit" nix build --print-build-logs --no-accept-flake-config --out-link "$state/roots/$1" "path:$job/src#$2" 2>&1 | tail -c 65536 > "$o/$1.$3.log"
		x=${PIPESTATUS[0]}
		# timeout says 137 when it had to send SIGKILL.
		if [ "$x" = 137 ] && [ $((SECONDS - began)) -ge "$limit" ]; then x=124; fi
		if [ "$x" = 124 ] && [ "$limit" = "$left" ]; then x=late; fi
	fi
	echo "$x" > "$o/$1.$3.status"
	echo "nix build $1: exit $x"
	[ "$x" = 0 ]
}

drivers=()
while read -r name attr kind; do
	# A failed build runs once more, alone. One that met a limit does not.
	if ! attempt "$name" "$attr" 1 < /dev/null; then
		case $x in 124 | late) continue ;; esac
		attempt "$name" "$attr" 2 < /dev/null || continue
	fi
	if [ "$kind" = driver ]; then
		path=$(readlink "$state/roots/$name")
		echo "$path" > "$o/$name.driver"
		drivers+=("$path")
	fi
done < "$job/names"

: > "$job/paths"
if [ ${#drivers[@]} -gt 0 ]; then
	# The driver calls /bin/sh, which its task has from the closure.
	sh=${GATE_SH:-$(readlink -f "$(command -v bash)")}
	echo "$sh" > "$o/sh"
	nix-store -qR "${drivers[@]}" "$sh" | sort -u > "$job/paths" || exit 1
fi
sed 's|^/||' "$job/paths" | tar -cf "$dev" -C "$job/out" gate -C "$root" -T - || exit 1

used=$(df --output=used -B1 "$root" | tail -n 1)
if [ "$used" -gt "$gc" ]; then
	nix-collect-garbage --max-freed $((used - gc))
fi
# The gate starts the next build from the clean disk when the store stays over
# its size, or keeps less than a tenth of its inodes free.
used=$(df --output=used -B1 "$root" | tail -n 1)
inodes=$(df --output=ipcent "$root" | tail -n 1 | tr -dc 0-9)
if [ "$used" -gt "$gc" ] || [ "${inodes:-0}" -gt 90 ]; then
	echo GATE-FULL
fi
fstrim "$root"
echo GATE-OK
