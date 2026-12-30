#!/bin/sh
# Walks the lines of RFC 0001, "Done", on one host with rootless podman.
#
# usage: walk.sh TETHER IMAGE [STEP...]
# TETHER is the program; IMAGE holds `sh`, `curl` and `python3`. With no STEP,
# each step runs. tests/host/run.sh starts each container behind `sealab-tether up`.
# The script shows each command before it runs it, and says after it whether
# the outcome is the one that the line of "Done" states.
# Step 8 needs TETHER_MISBEHAVE, a build with the feature `misbehave`.
# Line 9, the loads against pasta, is not in this script.

set -u
export TETHER="$1"; IMAGE=$2; shift 2
STEPS=${*:-1 2 3 4 5 6 7 8}
PORT=${WALK_PORT:-28457}
WORK=$(mktemp -d)
trap 'rm -r "$WORK"' EXIT
FAILED=0

HERE=$(cd "$(dirname "$0")" && pwd)
RUN=$HERE/../tests/host/run.sh
title() { printf '\n== %s\n' "$1"; }
# run ALLOWANCES COMMAND: a shell command in a task with these allowances.
# `probe` in the task is probe.py of this directory.
run() {
    set_=$1; shift
    printf '\n$ tests/host/run.sh --allow "%s" -- podman run IMAGE sh -c '"'"'%s'"'"'\n' "$set_" "$*"
    : > "$WORK/facts"
    sh "$RUN" --allow "$set_" --facts "$WORK/facts" -- \
        podman run --rm -v "$HERE/probe.py:/probe.py:ro" --entrypoint sh "$IMAGE" -c "probe() { python3 /probe.py \"\$@\"; }; page() { curl -sS -m 8 -o /dev/null -w \"page \$1 gives status %{http_code}\n\" \"\$@\" 2>/dev/null; }; $*" 2>&1 | sed 's/^/  /' > "$WORK/out"
    cat "$WORK/out"
}
expect() { # expect WHAT PATTERN: looks at the last output
    if grep -q -- "$2" "$WORK/out"; then echo "  -> as stated: $1"; else echo "  -> NOT as stated: $1"; FAILED=1; fi
}

for step in $STEPS; do case $step in
1)  title "1. A task with no allowance resolves no name and opens no connection."
    run "" "probe lookup example.com; probe tcp 1.1.1.1 443"
    expect "no name resolves" "has no address"
    expect "no connection opens" "fails after"
    ;;
2)  title "2. With \"out tls to public:443\": a page over HTTPS; port 22, plain HTTP and the host's loopback fail at once."
    run "out tls to public:443" "page https://example.com/; probe tcp 1.1.1.1 22; page http://example.com/; page https://host.sealab.internal/"
    expect "the page comes" "example.com/ gives status 200"
    expect "port 22 fails at once" ":22 fails after [0-9] ms"
    expect "plain HTTP fails" "http://example.com/ gives status 000"
    expect "the host's loopback fails" "host.sealab.internal/ gives status 000"
    cp "$WORK/facts" "$WORK/facts2"
    ;;
3)  title "3. With \"out tls to example.com:443\": that name passes; another name at the same address fails."
    run "out tls to example.com:443" "page https://example.com/; page https://example.org/ --resolve example.org:443:\$(getent ahostsv4 example.com | head -1 | cut -d' ' -f1)"
    expect "the name passes" "example.com/ gives status 200"
    expect "another name at the same address fails" "example.org/ gives status 000"
    ;;
4)  title "4. TLS and a UDP allowance do both; the UDP allowance alone fetches no page."
    run "out tls to public:443; out udp to time.cloudflare.com:123" "probe ntp time.cloudflare.com; page https://example.com/"
    expect "the peer answers over UDP" "answers with 48 bytes"
    expect "the page comes" "gives status 200"
    run "out udp to time.cloudflare.com:123" "probe ntp time.cloudflare.com; page https://example.com/"
    expect "the peer answers over UDP" "answers with 48 bytes"
    expect "no page comes" "gives status 000"
    ;;
5)  title "5. An ingress allowance admits the stated source and no other; a second task with the same claim does not start."
    for from in host 192.0.2.0/24; do
        printf '\n$ tests/host/run.sh --allow "in tcp %s from %s" -- podman run IMAGE sh -c '"'"'probe serve %s'"'"' &\n' "$PORT" "$from" "$PORT"
        sh "$RUN" --allow "in tcp $PORT from $from" --facts "$WORK/facts5" -- podman run --rm -v "$HERE/probe.py:/probe.py:ro" --entrypoint python3 "$IMAGE" /probe.py serve "$PORT" > "$WORK/serve" 2>&1 &
        SERVER=$!
        i=0; until grep -q listening "$WORK/serve" || [ $i -ge 100 ]; do sleep 0.1; i=$((i + 1)); done
        python3 -I "$HERE/probe.py" knock "$PORT" | sed 's/^/  /' > "$WORK/out"; cat "$WORK/out"
        if [ "$from" = host ]; then
            expect "the stated source is admitted" "sees its peer as 10.255.255.1"
            printf '\n$ tests/host/run.sh --allow "in tcp %s from host" -- podman run IMAGE true     (a second task, while the first runs)\n' "$PORT"
            sh "$RUN" --allow "in tcp $PORT from host" -- podman run --rm --entrypoint true "$IMAGE" > "$WORK/out" 2>&1
            echo "  exit $?: $(cat "$WORK/out")" | tee -a "$WORK/out"
            expect "the second task does not start" "exit 3"
        else
            expect "another source is not admitted" "reset\|closed with no byte"
        fi
        kill -TERM $SERVER; wait $SERVER 2>/dev/null
    done
    ;;
6)  title "6. A set that is not within its source is refused before any task starts."
    for pair in "out tls to example.com:443|out tls to public:443" "out tcp to public:22|out tls to public:443"; do
        a=${pair%|*}; b=${pair#*|}
        printf '\n$ sealab-tether within --set "%s" --of "%s"\n' "$a" "$b"
        "$TETHER" within --set "$a" --of "$b" > "$WORK/out" 2>&1; status=$?
        sed 's/^/  /' "$WORK/out"; echo "  exit $status"
    done
    ;;
7)  title "7. The supervisor shows each opened and each refused connection of a task."
    if [ -s "$WORK/facts2" ]; then echo "The facts of step 2:"; sed 's/^/  /' "$WORK/facts2"; else echo "Run step 2 before this one."; fi
    ;;
8)  title "8. A process of ours that is made to misbehave reaches nothing outside its task's allowances."
    if [ -z "${TETHER_MISBEHAVE:-}" ]; then echo "Set TETHER_MISBEHAVE to a build with the feature \`misbehave\`."; continue; fi
    echo "Each process makes its attempts after its confinement. An attempt that is not killed fails, or it is one of three:"
    echo "  - a connection or a datagram of the gate ends in the tether's namespace, at its loopback: that namespace has a route to the task and no other;"
    echo "  - the opener reaches TCP on the ports of the set, and UDP, at any address: RFC 0002, \"The wall behind\";"
    echo "  - each process writes its last words to a pipe that sealab-tether reads, with a bound."
    for who in gate opener mover resolver; do
        printf '\n$ TETHER_MISBEHAVE=%s tests/host/run.sh --allow "out tls to public:443" -- podman run IMAGE (one fetch)\n' "$who"
        TETHER=$TETHER_MISBEHAVE TETHER_MISBEHAVE=$who sh "$RUN" --allow "out tls to public:443" -- podman run --rm --entrypoint sh "$IMAGE" -c "curl -sS -m 8 -o /dev/null https://example.com/; sleep 2" 2>&1 | grep '"process"' > "$WORK/tries"
        echo "  $(grep -c . "$WORK/tries") attempts; the kernel kills $(grep -c '"result":"killed"' "$WORK/tries") of them. The others:"
        grep -v '"result":"killed"' "$WORK/tries" | sed 's/.*"result":"\([^"]*\)","try":"\([^"]*\)".*/    \2: \1/'
    done
    ;;
esac; done
echo
[ "$FAILED" -eq 0 ] && echo "Each outcome is as stated." || echo "An outcome is NOT as stated: see above."
exit $FAILED
