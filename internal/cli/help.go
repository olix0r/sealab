package cli

import (
	"fmt"
	"strings"
)

// The help texts, which "--help" prints for each part of the command line, in
// three levels: topHelp(), nounHelp() and the help of a verb. The text of a
// verb has its parts in this order: one line, a description, Examples, Usage,
// Options and the line that names the guide. The top help and the help of a
// noun take their line for each verb from the first line of the verb's text.
// The tests hold the options of each verb to its flags, and each command that
// a text shows to the parser.

// guideLine is the last line of the top help, each noun help and each verb help.
const guideLine = "The guide to work in a realm: sealab skill"

// helpOption ends the help of a verb, and jsonOptions that of one whose --json
// has no text of its own.
const (
	helpOption  = "  -h, --help        print this help\n\n" + guideLine + "\n"
	jsonOptions = "  --json            print the result as JSON\n" + helpOption
)

// realmOptions ends the help of realm new and of realm bind.
const realmOptions = `  --env KEY=VALUE                   an environment variable of each task of the
                                    realm
  --workdir PATH                    where a task of the realm starts when it
                                    gives no --workdir
  --sandbox                         each task in the realm and below it runs
                                    under gVisor's runsc, and does not call the
                                    host's kernel directly. A file lock then
                                    does not cross between two tasks, no task
                                    has a device, and no task sends a
                                    descriptor over a socket. A change of it
                                    waits for the tasks, and an exact bind
                                    without it clears it. A host with no runsc
                                    refuses it, and so does a limit on
                                    processes below 128
  --memory SIZE                     a memory limit for all tasks in the realm
                                    together (512M, 2G)
  --processes N                     a limit on processes and threads for all
                                    tasks together
  --cpus N                          a bound on CPU for all tasks together, in
                                    cores (4, 0.5)
  --live N                          a bound on the live realms and tasks in
                                    the realm and below it
  --json                            print the result as JSON
  -h, --help                        print this help

` + guideLine + "\n"

// nounLines are the lines of the help of each noun.
var nounLines = map[string]string{
	"realm":   "Make, show and remove realms: closed sets of services.",
	"task":    "Run tasks in a realm, and read what they printed.",
	"daemon":  "A daemon is a standing order to run a task.",
	"volume":  "Make, show and remove the volumes of the host and of realms.",
	"secret":  "Keep the secrets of the host, which a task that the host starts can have.",
	"service": "List the services that a realm holds, and call them.",
	"host":    "Set sealab up on a host.",
	"view":    "Watch one thing in a terminal or a pane of Rex, or print its rows.",
}

// firstLine is the line of a help that says what its command does.
func firstLine(help string) string {
	line, _, _ := strings.Cut(help, "\n")
	return line
}

// commonOptions are the options that the top help and the help of a noun give,
// each with its text. A line break in a text starts a line under its first.
var commonOptions = []struct{ option, text string }{
	{"--json", "print the result as JSON; each verb of realm, task,\ndaemon, volume, secret, service and host takes it,\nas does version, each verb of view takes it with --open or\nalone, but view output and top with --open only;\ntask output and calls to endpoints without schemas\ncopy their streams unchanged"},
	{"-r, --realm NAME", "the verbs of realm but apply, of task, daemon,\nvolume and service, and view task, view realm,\nview output, view service, view usage and top\naccept it"},
	{"-h, --help", "print this help"},
}

// optionRow is the row of an option, with its text at column 20.
func optionRow(option, text string) string {
	return fmt.Sprintf("  %-18s%s\n", option, strings.ReplaceAll(text, "\n", "\n"+strings.Repeat(" ", 20)))
}

// topHelp is the help of sealab itself: each verb of each noun with its line.
func topHelp() string {
	var b strings.Builder
	b.WriteString("sealab runs tasks in realms: a realm reaches only what was bound into it,\nand a task runs in a container with the network that its start names, else\nits realm's tethers, else no network.\n\n")
	b.WriteString("Usage:\n  sealab NOUN VERB [options] [ARGUMENT]...\n  sealab help [NOUN [VERB]]\n\nCommands:\n")
	for _, n := range nounOrder {
		for _, v := range nouns[n] {
			fmt.Fprintf(&b, "  %-18s%s\n", n+" "+v.verb, firstLine(v.help))
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "  %-18s%s\n", "top", firstLine(topViewHelp))
	fmt.Fprintf(&b, "  %-18s%s\n", "version", firstLine(versionHelp))
	b.WriteString("\n")
	fmt.Fprintf(&b, "  %-18s%s\n", "skill", "Print the guide to work in a realm, for an agent.")
	fmt.Fprintf(&b, "  %-18s%s\n", "skill upgrade", "Print the steps of an upgrade of sealab, for an agent.")
	fmt.Fprintf(&b, "  %-18s%s\n", "skill changes", "Print what an update of sealab asks of the operator.")
	fmt.Fprintf(&b, "  %-18s%s\n", "skill setup", "Write the skill of the guide for Claude Code and Codex.")
	fmt.Fprintf(&b, "  %-18s%s\n", "skill remove", "Remove the skill of the guide for Claude Code and Codex.")
	b.WriteString("\nOptions:\n")
	for _, o := range commonOptions {
		b.WriteString(optionRow(o.option, o.text))
	}
	b.WriteString("\n" + guideLine + "\n")
	return b.String()
}

const (
	realmNewHelp = `Make a realm.

The realm reaches only the services named by its bindings.
The realm starts with no tasks. Any caller that can run tasks in the realm can
start its first task. The command prints the realm that it made.

NAME is a name of the caller's choice, or PARENT/NAME for a realm below one that
the caller made. Inside a realm, the new realm belongs to the caller's realm,
REALM, under the name REALM/NAME. The SOURCE of an image, a network or a device
is a word of the realm above. For a top-level realm it is a word of the root,
which "sealab realm bind" with no NAME gives on the host. A task of the realm
runs only the realm's images, each by its word. No network is a wall against the
host, and its traffic does not pass through sealab. The root's source
pasta:-u,PORT opens UDP port PORT of the host, on each of its addresses, to the
task, and pasta:-U,PORT gives the task UDP port PORT of the host's loopback. Two
realms on one podman network reach each other. No limit bounds the memory of a
device.

Examples:
  sealab realm new team --bind /s/messages=/team.anthropic
  sealab realm new team --image agent --image tools=base
  sealab realm new team --tether /llm --device gpu
  sealab realm new team --tether /llm=/providers/anthropic
  sealab realm new team/helper --bind /s/messages --memory 512M

Usage:
  sealab realm new [options] NAME

Options:
  -r, --realm NAME                  make the new realm below the realm PARENT
                                    that the caller gives here, as PARENT/NAME
  --bind PATH[=SOURCE]              the new realm holds SOURCE, and all below
                                    it, at PATH; SOURCE is a path, or
                                    ./REALM/.../NAME down to a served name or a
                                    set, or below a served name; a local path
                                    reads no bind; --bind
                                    PATH is short for --bind PATH=PATH
  --image WORD[=SOURCE]             each task of the realm runs SOURCE by the
                                    word WORD; --image WORD is short for --image
                                    WORD=WORD
  --network WORD[=SOURCE]           a task of the realm has the network SOURCE
                                    when its start gives the word WORD;
                                    --network WORD is short for --network
                                    WORD=WORD
  --device WORD[=SOURCE]            a task of the realm has the device SOURCE
                                    when its start gives the word WORD;
                                    --device WORD is short for --device
                                    WORD=WORD
  --tether NAME[=SOURCE]            the realm holds at the path NAME what SOURCE
                                    gives. A tether is a path with a text of
                                    one or more rules, each a line of the
                                    language of sealab-tether. SOURCE of
                                    --tether is a path of the realm above, and a
                                    prefix gives each tether below it, also one
                                    that is added later. A task of the realm
                                    whose start gives no network has the
                                    realm's tethers.
                                    --tether NAME is short for --tether
                                    NAME=NAME
  --volume SOURCE[/PATH]:NAME[:ro]  each task of the realm has the volume SOURCE
                                    at /vol/NAME, read-only with :ro; with
                                    /PATH, the directory PATH of the volume
                                    alone is at /vol/NAME, below the part that
                                    the realm holds, if it holds one; a link on
                                    the path keeps the task from starting; a
                                    task has at most 7 parts
` + realmOptions

	realmListHelp = `List realms.

The caller sees the realms that it made, at any depth. On the host these are the
realms that the host made. Inside a realm, they are the realms below the
caller's realm, whichever of its tasks made them.

Each realm has the names that it holds and the number of its tasks that run and
that have ended. A terminal can cut a line: "sealab realm show NAME" gives what
a realm holds.

Examples:
  sealab realm list
  sealab realm list --realm team

Usage:
  sealab realm list [options]

Options:
  -r, --realm NAME  a realm name selects that realm and its descendants; a realm
                    ID selects that realm alone
` + jsonOptions

	realmApplyHelp = `Apply a text of a realm's inside, print one, or compare one.

The inside of the task's realm is its volumes, its inward names, and the realms
directly below it with their daemons. "apply FILE" makes and changes what the
text states, removes no realm or volume, and without --replace removes no daemon
and stops no task, writes each change and difference left, and names on standard
error what the Linker refuses. A stated realm is exact: an omitted member goes.
--replace ends each stated daemon that is not stopped and that differs or blocks
a change (one that waits blocks none), with its tasks and output, and makes it again. --print writes the
inside as a JSON text. What has no form that "sealab realm new" takes is left
out and named on standard error, with status 1. A stopped daemon is written and
named there. An inward name with the empty target that nothing serves is left
out and named, with no status 1. A name that only a stopped daemon or a task
serves, and that is no inward name, is left out and not named. --check writes
each difference on a line: missing, differs or not stated, with no value of a
variable. It and --print change nothing. "apply FILE" and --check exit 0 with no
difference, 3 with one, 2 for a misuse and 1 on an error. The root has no text.

Examples:
  sealab realm apply blog.json
  sealab realm apply - --json
  sealab realm apply --replace blog.json
  sealab realm apply --print
  sealab realm apply --check blog.json
  sealab realm apply --check - --json

Usage:
  sealab realm apply (FILE [--replace] | --print | --check FILE) [options]

Options:
  --replace     with FILE, replace the stated daemons that differ or block a
                change
  --print       write the inside of the realm as a text
  --check FILE  compare the text of FILE, or of standard input for -, with
                the realm
  --json        with FILE or --check, print the result as one object
  -h, --help    print this help

The guide to work in a realm: sealab skill
`

	realmShowHelp = `Show realms.

It prints each name that the realm holds, its protocol, and where it leads among
the caller's own names. It also prints the realm's limits, the line sandbox
when the realm is under sandbox by itself or by a realm above, memory, processor
time, the volumes that it owns, its working directory, images, networks,
devices, volumes and environment, its tethers and the realms below it. It counts
its own tasks, and lists each daemon and the tasks that have not ended. For a
name that leads to no name of the caller's, SOURCE is "daemon NAME" or "task ID"
for a served name, ./REALM/.../NAME for an inward name, a
path from the realm, /REALM/.../NAME from above, a path that starts at the root,
or in a task at the task's own realm, and "nothing serves it now" for a name
that no live daemon or task serves. Several realms print one after another.

Inside a realm, with neither NAME nor --realm: the caller's realm, with its
name, the caller's task, its limits, the line sandbox when it is under sandbox,
its services and protocols, its images, its networks, its devices, its volumes,
the volumes that it owns and its tethers.
On the host: the root, with its words and their sources, its tethers, names and
offered volumes.

Examples:
  sealab realm show team
  sealab realm show team team/helper
  sealab realm show

Usage:
  sealab realm show [options] [NAME]...

Options:
  -r, --realm NAME  supply one realm as NAME or with --realm; when both are
                    given, their values must match exactly
` + jsonOptions

	realmBindHelp = `Change realms in place.

The realm is one that "sealab realm list" lists. Several realms take the change
in order: one keeps it when a later one fails. --exact takes one NAME. Each
option sets what it names. A change that adds names, images, networks, devices
and tethers is taken at any time, but for a name above or below
another one of the realm. So is one that leads a bind to the same server or
set by another SOURCE, or a word to the same thing of the host. So is a change
of --live. Any other is refused while a task runs, at or below the realm, or
when a realm below loses what it holds. A daemon that waits refuses no change.
With no NAME, it adds a name to the task's realm, or to the root on
the host: SOURCE is ./REALM/.../NAME2, a path down to a realm that serves NAME2.
NAME2 may be a set. A local path reads no bind. In a task it takes only --bind
and --exact, and --exact takes only such names away. With NAME, the path starts
below NAME.

On the host, it also gives the root words, each with a SOURCE of the host, and
tethers. A change of a word is refused while a task runs in a realm that holds
it. --exact drops the rest. So --exact with only
--bind takes each word and tether, and is refused while a realm holds one.

Examples:
  sealab realm bind team --cpus 12
  sealab realm bind team blog --cpus 2
  sealab realm bind team --live 32
  sealab realm bind team --bind /search=/team.search
  sealab realm bind team --image base
  sealab realm bind team --exact --bind /s/git=/git/sealab --cpus 12
  sealab realm bind --bind /bot=./bot/inbox
  sealab realm bind --bind /bot=./svc/bot/inbox
  sealab realm bind --image base=localhost/sealab-base:dev
  sealab realm bind --device gpu=nvidia.com/gpu=0
  sealab realm bind --tether /llm='out tls to api.anthropic.com:443'

Usage:
  sealab realm bind [options] [NAME]...

Options:
  -r, --realm NAME                  supply one realm as NAME or with --realm;
                                    when both are given, their values must
                                    match exactly
  --exact                           the realm becomes what realm new with the
                                    same options makes, and what the options do
                                    not name goes; without it, the rest stays.
                                    "sealab realm unbind" takes one thing away
  --bind PATH[=SOURCE]              the realm holds SOURCE, and all below it,
                                    at PATH; --bind PATH is short for --bind
                                    PATH=PATH. A bind above or below another
                                    bind of the realm changes where a path
                                    leads, and waits as another change does
  --image WORD[=SOURCE]             each task of the realm runs SOURCE by the
                                    word WORD; --image WORD is short for
                                    --image WORD=WORD. For the root, SOURCE is
                                    the full name of an image that the host
                                    holds: its tasks run the image that the
                                    name has at this bind, until the next bind
                                    of the word
  --network WORD[=SOURCE]           a task of the realm can take the network
                                    SOURCE by the word WORD, as for realm new.
                                    For the root, SOURCE is pasta, or
                                    pasta:OPTION,OPTION of
                                    --map-guest-addr,none, --no-map-gw, -4,
                                    -T,PORT, -u,PORT, which opens UDP port PORT
                                    of the host to the task, and -U,PORT, which
                                    gives the task UDP port PORT of the host's
                                    loopback, or the name of a podman network
                                    of the host
  --device WORD[=SOURCE]            a task of the realm can take the device
                                    SOURCE by the word WORD, as for realm new.
                                    For the root, SOURCE is a CDI name,
                                    VENDOR/CLASS=NAME, or the path /dev/kvm,
                                    and no other path
  --tether NAME[=SOURCE]            the realm holds at NAME what the realm above
                                    holds at SOURCE, as for realm new. A tether
                                    is a path with a text of one or more rules.
                                    For the root, SOURCE is the text of one
                                    tether: one rule or more, with ";" between
                                    two, such as 'out tls to HOST:443; out tls
                                    to OTHER:443'. An added tether is taken at
                                    any time. A changed text, or a path that
                                    goes, waits as a change of a word does, and
                                    a rule that is added is a change of the
                                    tether. A task of the realm whose start
                                    gives no network has the realm's tethers.
                                    sealab-tether checks each new or changed
                                    text, so a host with no sealab-tether
                                    refuses it.
  --volume SOURCE[/PATH]:NAME[:ro]  each task of the realm has the volume SOURCE
                                    at /vol/NAME, as for realm new
` + realmOptions

	realmUnbindHelp = `Take away what a realm holds.

Each option names a key, with no SOURCE, and takes that one thing. What none
names stays. A realm takes all that the call names, or nothing; with several
NAMEs, each takes it in turn. A key that the realm does not hold is refused. A
word goes only when no daemon and no running task names it. A tether goes only
when no running task has it, and each daemon whose next task has other tethers
is named. With NAME, a bind goes only when nothing runs that
reaches its path; with no NAME, a name waits for no task. A realm below that
would lose what it holds refuses the call, and the message says what to unbind
there first; but a name of the root goes also while a realm holds it. No unbind
reaches a realm, a daemon or a task that the Linker holds: retire it first. With
no NAME, it takes a name that the task's realm made, with --bind alone, or on
the host a name, a word or a tether of the root. A call asks the Runner nothing.

Examples:
  sealab realm unbind team --image base
  sealab realm unbind team --tether /llm
  sealab realm unbind --tether /llm
  sealab realm unbind --bind /bot

Usage:
  sealab realm unbind [options] [NAME]...

Options:
  -r, --realm NAME                  supply one realm as NAME or with --realm;
                                    when both are given, their values must
                                    match exactly
  --bind PATH                       the bind with the left side PATH, as realm
                                    show gives it
  --image WORD                      the image WORD
  --network WORD                    the network WORD
  --device WORD                     the device WORD
  --tether NAME                     the tether whose left side is NAME
  --json                            print the result as JSON
  -h, --help                        print this help

The guide to work in a realm: sealab skill
`

	realmExplainHelp = `Say where a path leads, bind by bind.

PATH is a path of the caller's realm, or with --realm of a realm that the caller
made: a given path such as /s/messages, or a local path such as
./guard/budget. On the host, with no --realm, it is a path of the root.

The command prints a step for each bind, from the realm up, and then the end:
server, set, not_found, unavailable or above. It goes as far as the caller's own
names go. "above" says that a bind leads above the caller, and the command names
no realm there.

Examples:
  sealab realm explain /inbox
  sealab realm explain /s/messages --realm team

Usage:
  sealab realm explain [options] PATH

Options:
  -r, --realm NAME  the realm whose path it is
` + jsonOptions

	realmRemoveHelp = `Remove realms, with their tasks.

The command stops every task that runs in the realm and in every realm below it,
waits for them, and removes the realms with every ended task and its output. The
daemons of the realm go too. It asks nothing, and --json gives how many of each
it removed. One of NAME and --realm is required.

It prints "realm NAME removed" when the removal is done. It prints
"realm NAME removing" and exits 0 when the removal goes on. With several
NAMEs, it removes nothing when one of them is not there. One removal takes a
realm and the realms below it.

Examples:
  sealab realm remove team
  sealab realm remove team blog

Usage:
  sealab realm remove [options] [NAME]...

Options:
  -r, --realm NAME  supply one realm as NAME or with --realm; when both are
                    given, their values must match exactly
  --json            print how many tasks it stopped and removed, and how many
                    realms
` + helpOption

	taskRunHelp = `Start a task in a realm.

The task runs IMAGE, a word of the target realm's images, in a container with no
network unless --network names one or its realm holds a tether, and a read-only
root unless --device names a device other than /dev/kvm. With no --network,
a task of a realm with tethers reaches what the tethers lead to, and nothing
else.
"sealab realm show NAME" lists the words for --realm NAME, and
"sealab realm show" lists those of the caller's realm. Without --detach, the
task ends with the command: its output and log come to standard output and
standard error as the task writes them, and the command exits with the task's
status. When the task did not exit 0, its end line comes last on standard error.
An interrupt of the command ends the task. The command reads its standard input,
and sends it to the task, with -i alone; -i gives no terminal. With --detach,
the task outlives the command and has no input, and the command prints its id;
--json goes with --detach alone. ARG... is what the image runs: in sealab's
images, a program and its arguments, such as a harness and its task.

Examples:
  sealab task run base -- sh -c 'echo hello'
  sealab task run --realm dev base -- tar c -C /vol/src . > src.tar
  sealab task run -i --realm dev base -- tar x -C /vol/src < src.tar
  sealab task run --detach --label helper agent -- claude 'Fix the test'
  sealab task run agent -- agy 'Fix the test'

Usage:
  sealab task run [options] IMAGE [-- ARG...]

Options:
  -r, --realm NAME  the realm to run in; required on the host
  -i, --stdin       send standard input to the task; not with --detach
  -d, --detach      start the task and print its id; the task outlives the
                    command and has no input
  -l, --label NAME  a handle for the task; it stays taken until the task is
                    removed
  --network WORD    the network of the task, a word of its realm's networks, in
                    place of the realm's tethers; the task waits until the host
                    has a default route
  --device WORD     a device of the task, a word of its realm's devices; may be
                    given more than once. The task can then write on its root,
                    which is on the host's disk and under no limit
  --env KEY=VALUE   an environment variable of the task; not for a secret
  --secret NAME[=SOURCE]
                    on the host, give the task the secret, or the directory of
                    secrets, SOURCE at /secrets/NAME; NAME alone is its own
                    SOURCE; may be given more than once
  --workdir PATH    the directory where the task starts, in place of its realm's
  --serve NAME      serve NAME while the task runs: without --local, NAME is
                    then a name of the realm. Its calls reach the socket that
                    the task binds at
                    /run/sealab/serve/NAME.sock with mode 0666; may be given
                    more than once. Only the maker of the realm may use it, with
                    --realm. NAME is a label, as for "sealab daemon new"; the
                    earlier form is still read.
  --local           keep the names of --serve local: one serves ./NAME, and
                    the realm gets no bind of it; a name that the realm still
                    holds with nothing that serves it reaches the task
  --sandbox         run the task under gVisor's runsc, as each task of a realm
                    under sandbox runs; not with --device. A host with no runsc
                    refuses it, and so does a realm whose limit on processes
                    is below 128
  --json            with --detach, print {"id":"..."}; not without it
` + helpOption

	daemonNewHelp = `Make a daemon: a standing order to run a task.

Without --cron, the daemon starts a task of IMAGE at once, and the next when
that one ends, however it ends. Each start is a task as any other, with its own
id and output, and "sealab task show" names its daemon. The wait before a start
is 1 second, doubles after each run to 60 seconds, and is 1 second again after a
run of 60 seconds or more. The daemon lasts: a restart of sealab keeps the task
that runs, and a reboot is followed by one start. It holds what its realm holds.
IMAGE is a word of the realm's images, and ARG... is what the image runs. It
watches for no hang and sends no message on failure. To change a daemon, remove
and remake it.

With --cron EXPR, the daemon starts no task at once: it starts one at each
minute that EXPR matches, in UTC, with no wait. EXPR has five fields: minute,
hour, day of the month, month and day of the week (0-6, 0 is Sunday). A field
takes numbers, *, lists with ",", ranges with "-" and steps with "/", and no
names. Times that pass during a run give one start. After a restart of sealab
or a reboot, the daemon starts one task at once only when it missed a time.

Examples:
  sealab daemon new live --realm team base -- python3 -m app.live
  sealab daemon new inbox --realm team --serve inbox --serve admin base -- \
    python3 -m app.inbox
  sealab daemon new refresh --realm team --cron '0 3 1 * *' base -- \
    python3 -m app.refresh
  sealab daemon new live --realm team --env LEVEL=info base -- sh -c 'serve'

Usage:
  sealab daemon new [options] NAME IMAGE [-- ARG...]

Options:
  -r, --realm NAME  the realm of the daemon; required
  --cron EXPR       start a task at each minute that EXPR matches, in UTC
  --serve NAME      serve NAME: the realm binds /NAME to ./NAME, and may lend
                    it below; may be given more than once; not with --cron.
                    Each task binds
                    /run/sealab/serve/NAME.sock, with mode 0666, and takes on
                    it a delivery of connect/v1 for each connection, as the
                    package service of sealab does. That package answers GET /
                    with the description, and service.Scope gives a handler the
                    path of the caller, by ids, from the lowest realm that holds
                    the caller and the daemon.
                    A NAME is a label: a lower-case letter, then lower-case
                    letters, digits or -, with a letter or a digit last, of at
                    most 63 bytes. The earlier form is still read: parts joined
                    by dots, each a letter and then letters, digits and _, of
                    at most 84 bytes in all.
                    No NAME is read as a path of the system, as sealab.task is;
                    no other daemon or task of the realm serves it, and without
                    --local the realm's maker did not bind it.
  --local           keep the names of --serve local: the realm gets no bind of
                    them, so a task of the realm calls one only after a bind
                    of ./NAME; a name that the realm still holds with nothing
                    that serves it reaches the daemon
  --network WORD    the network of each task, a word of the realm's networks
  --device WORD     a device of each task, a word of the realm's devices; may be
                    given more than once
  --env KEY=VALUE   an environment variable of each task of the daemon; not for
                    a secret
  --secret NAME[=SOURCE]
                    on the host, give each task the secret, or the directory of
                    secrets, SOURCE at /secrets/NAME, as "sealab task run"
                    does; may be given more than once
  --workdir PATH    the directory where each task starts, in place of its
                    realm's
` + jsonOptions

	daemonListHelp = `List daemons.

The command lists the daemons that the caller reads, with the state of each:
starting while its task starts, running, waiting until the time of its next
start, or stopped. NETWORK is the word of its tasks' network, and DEVICES the
words of their devices, or "-" for none. STARTS is the number of its starts,
LAST is how its last run ended, CRON is its schedule in UTC, or "-" for a
daemon with none, and SERVE is the names that it serves, or "-". A terminal can
cut a line: "sealab daemon show NAME --realm REALM" gives each name. "sealab
task list" and "sealab realm show" show each daemon with its tasks.

Examples:
  sealab daemon list
  sealab daemon list --realm team

Usage:
  sealab daemon list [options]

Options:
  -r, --realm NAME  list the daemons in NAME and below it
` + jsonOptions

	daemonShowHelp = `Show one daemon.

The command prints what the daemon runs, its state, the id of its task while the
task starts or runs or its stop has not landed, also when the daemon is stopped,
its schedule in UTC when it has one, the time of its next start while it waits,
the number of its starts, how its last run ended, and the memory and the
processor time of the daemon with all its runs.

Examples:
  sealab daemon show live --realm team

Usage:
  sealab daemon show [options] NAME

Options:
  -r, --realm NAME  the realm of the daemon; required
` + jsonOptions

	daemonStopHelp = `Stop a daemon, and end its task.

The stop is final until "sealab daemon start": the command records it, ends the
daemon's task, and waits for the end. A daemon that waits is stopped too. A
stop of a daemon that is stopped changes nothing and is no error.

It prints "daemon NAME stopped" when the task has ended. It prints
"daemon NAME stopping" and exits 0 when the stop goes on.

Examples:
  sealab daemon stop live --realm team

Usage:
  sealab daemon stop [options] NAME

Options:
  -r, --realm NAME  the realm of the daemon; required
` + jsonOptions

	daemonStartHelp = `Start a daemon that is stopped.

The command ends the stop. A daemon with no schedule starts a task with no wait,
and the command prints "daemon NAME starting". A daemon with a schedule starts no
task: it waits for its next time, and the command prints "daemon NAME waiting
until TIME", in UTC. With --now, it starts a task with no wait too, and then
waits for its next time. A start of a daemon that is not stopped changes nothing,
also with --now, is no error, and prints the state of the daemon.

Examples:
  sealab daemon start live --realm team
  sealab daemon start refresh --realm team --now

Usage:
  sealab daemon start [options] NAME

Options:
  -r, --realm NAME  the realm of the daemon; required
  --now             start a task at once, also for a daemon with a schedule
` + jsonOptions

	daemonRemoveHelp = `Remove a daemon, with its tasks.

The command stops the daemon's task, waits for it, and removes the daemon with
every ended task and its output. "sealab realm remove" removes the daemons of
the realm too.

It prints "daemon NAME removed" when the removal is done. It prints
"daemon NAME removing" and exits 0 when the removal goes on.

Examples:
  sealab daemon remove live --realm team

Usage:
  sealab daemon remove [options] NAME

Options:
  -r, --realm NAME  the realm of the daemon; required
` + jsonOptions

	taskListHelp = `List tasks.

The caller sees the tasks that it ran without --realm, the tasks in the realms
that "sealab realm list" lists, and the tasks below them.

The command lists tasks as a tree. A daemon has a row: its name under LABEL, its
state, its last exit status, and under LOG its starts and next start; its tasks
are under it. REALM shows a dash for the caller's own realm. The IMAGE column
shows the task's image word, or the full name when its record has no word. TIME
is how long a task has run or ran. LOG is the last line of its standard error,
cut to the terminal's width or to 200 runes. A dash is an empty cell. The lines
of at most 64 rows are read, running rows first, and standard error names the
rest. --json gives the times and no line. --follow runs until no task runs.

Examples:
  sealab task list
  sealab task list --realm team
  sealab task list --follow

Usage:
  sealab task list [options]

Options:
  -r, --realm NAME  list tasks in NAME and below it
  -f, --follow      print each change of a row, until no task runs
` + jsonOptions

	taskShowHelp = `Show one task.

The command prints the task's realm, image, network, devices, state, reason
for ending, and byte counts for standard output. It prints the image as
WORD=FULL NAME when the record holds a word and as the full name alone
otherwise. For a running task it prints the line usage: the memory that the
task uses now and the processor time that it has used, when the host gives
them. For a task that started with tethers, it prints those tethers under
TETHER.
It prints the command, the working directory, the variables and the served names
that the start gave, each when the start gave it. It cuts an argument of the
command to its first 200 bytes and says how many bytes it cut; --json gives the
whole.

Examples:
  sealab task show helper

Usage:
  sealab task show [options] TASK

Options:
  -r, --realm NAME  the ID or label must name a task run directly in NAME
` + jsonOptions

	taskWaitHelp = `Wait for a task to end.

The command prints the line about the task's end, and exits with its status. It
prints nothing that the task printed: "task output" does. With --output, after
the end, it prints what "task output" prints in place of the line, and the line
comes last on standard error for a task that did not end as exited; a cut of
standard output then gives the status 1 for the task's 0. With --for, the wait
asks again until the task has ended or DURATION has passed, and it takes an end
that a call under way returns. It then ends with the code deadline_exceeded and
the status 1, and the task goes on. A task's own status can be 1 too: the code
deadline_exceeded, on standard error or with --json in the object on standard
output, says that the wait ended, and not the task.

Examples:
  sealab task wait helper
  sealab task wait --for 5m helper
  x=$(sealab task wait --output helper)

Usage:
  sealab task wait [options] TASK

Options:
  -r, --realm NAME  the ID or label must name a task run directly in NAME
  --for DURATION    stop asking after DURATION, unless the task has ended
  --output          after the end, print what the task printed; no --json
` + jsonOptions

	taskOutputHelp = `Print what a task printed.

The command prints the task's standard output to standard output, and the end
of its standard error, the last lines of its log, to standard
error. When the Runner cuts standard output, the command reports the
cut on standard error and exits 1, with or without --follow or --json. With
--follow, it copies new lines of the log as they arrive and copies standard
output up to its limit, then waits for the task to end. It prints no byte of
standard output that the Runner dropped before it began. Its exit status is the
command's: "task wait" gives the task's.

With --tether, the command prints the facts of the task's tethers to standard
output, and nothing that the task printed: one line for each opening and each
refusal. They are read as the log is, and a task that had no tether has
none.

Examples:
  sealab task output helper
  sealab task output --follow helper
  sealab task output helper 2>/dev/null
  sealab task output --tether helper

Usage:
  sealab task output [options] TASK

Options:
  -r, --realm NAME  the ID or label must name a task run directly in NAME
  -f, --follow      print the bytes as the task prints them, until it ends
  --tether          print the facts of the task's tethers alone
  --json            copy each task stream to its own destination; if the final
                    Show fails, write the JSON error on standard output after
                    any bytes already copied
` + helpOption

	taskStopHelp = `Stop a task.

The command ends a task that runs, and the tasks that it ran without --realm.
The task stays, as stopped; one that had ended keeps its own end.

A pending stop prints "task TASK stopping" and exits 0. A finished stop prints
"task TASK ended". To wait, use "sealab task wait" with the same TASK and realm.

Examples:
  sealab task stop helper

Usage:
  sealab task stop [options] TASK

Options:
  -r, --realm NAME  the ID or label must name a task run directly in NAME
` + jsonOptions

	taskRemoveHelp = `Remove a task that has ended.

The command clears a task that has ended, with what it printed, each task that
it ran without --realm, and what is below those.

Examples:
  sealab task remove helper

Usage:
  sealab task remove [options] TASK

Options:
  -r, --realm NAME  the ID or label must name a task run directly in NAME
` + jsonOptions

	serviceListHelp = `List the services that a realm holds.

Each service has its protocol and its endpoints. On the host, --realm NAME
selects a realm that "sealab realm list" lists, and the host reads the
description of a name of that realm that a server serves. In a task, --realm
shows such a name of a realm below as "not read" in place of a protocol, with
its source.
A terminal can cut a line: "sealab service describe NAME" gives each
endpoint.

Examples:
  sealab service list
  sealab service list --realm team

Usage:
  sealab service list [options]

Options:
  -r, --realm NAME  select a realm that "sealab realm list" lists; without it,
                    use the names available to the caller
` + jsonOptions

	serviceDescribeHelp = `List a service's endpoints or show how to call one.

For a service, the command prints what the service does and lists each endpoint
with the first sentence of its description. For one endpoint, the command prints
its full description. If the endpoint has schemas, it prints its input and
output, then any examples. Each section shows member entries, "none", or the
schema as indented JSON. A member entry gives the name, the type, "required"
when the schema requires it, and the first sentence of the description when
present. An endpoint without schemas shows a command that sends a file. For a
path that is a set, it lists what is directly below the path. With
--json, the command prints the description whole. On the host, --realm NAME
selects a realm that "sealab realm list" lists. In a task, --realm refuses a
name that a server serves: describe it in a task of the realm.

SERVICE is a name, or a path with "/" between its parts, which starts with "/".

Examples:
  sealab service describe anthropic
  sealab service describe /sys/task/List

Usage:
  sealab service describe [options] SERVICE[/ENDPOINT]

Options:
  -r, --realm NAME  select a realm that "sealab realm list" lists; without it,
                    use the names available to the caller
` + jsonOptions

	serviceCallHelp = `Call an endpoint of a service.

Give the body as KEY=VALUE pairs, or whole as '{...}', @FILE or -. On the host,
--realm NAME calls in a realm that "sealab realm list" lists: the command finds
what the name leads to in that realm at the moment of the call, and calls that
as the caller. It refuses a name of the realm that leads to no name of the
caller's: call it in a task of the realm. Call "/sys/realm", "/sys/task" and
"/sys/volume" without --realm.

SERVICE is a name, or a path with "/" between its parts, which starts with "/".
The last part of a path is the endpoint.

Examples:
  sealab service call /sys/task/List realm=helper
  sealab service call /sys/task/List '{"realm":"helper"}'

Usage:
  sealab service call [options] SERVICE/ENDPOINT [KEY=VALUE]... | BODY

Options:
  -r, --realm NAME  resolve the service name in the selected realm and call it
                    as the caller; without it, call a name the caller holds
  --json            For an endpoint with schemas, print its response and add a
                    final newline if it has none. For an endpoint without
                    schemas, copy the response bytes unchanged. Such an endpoint
                    takes a whole body.
` + helpOption

	volumeNewHelp = `Make a volume.

The command prints the volume as "volume show" does. With --realm, that realm,
which the caller made, owns the volume. Without --realm, in a task the caller's
realm owns it, and on the host the host offers it, and a realm directly below
the host takes it so. No task of the realm that owns a volume has it: that realm
lends it to a realm that it makes, with "sealab realm new --volume SOURCE:NAME".
This volume's name is the SOURCE. Each task of the realm that takes it has it at
/vol/NAME. The first task that mounts a fresh volume owns its files.

On the host, --dir makes the volume of a directory of the host, with or without
--realm:
its files are those of DIR, and each belongs to whom the host says. DIR is an
absolute path with no link on it, and it must be there.

Examples:
  sealab volume new main.src
  sealab volume new main.keys --dir /srv/keys
  sealab volume new notes --realm team

Usage:
  sealab volume new [options] NAME

Options:
  -r, --realm NAME  make a volume of a realm that "sealab realm list" lists
  --dir DIR         on the host, make the volume of the directory DIR
  --json            print the volume as JSON
` + helpOption

	secretSetHelp = `Store a secret, which the host keeps encrypted on disk.

The command reads the value from standard input, and stores each byte as it
comes. At a terminal, it reads one line of at most 4094 bytes and shows nothing.
It takes no value as an argument. A value has at most 65536 bytes.

NAME is a path, such as sealab/git/main. A name is a secret or a directory of
secrets, and never both. A new value replaces the old one, and the next start of
a task has it.

The first "sealab secret set" makes the store. Its key is encrypted by the TPM
and the key of the host, so the host needs a TPM.

Examples:
  sealab secret set sealab/git/main <key-file

Usage:
  sealab secret set [options] NAME

Options:
  --json            print the answer as JSON
` + helpOption

	secretListHelp = `List the names of the secrets.

No command gives a value.

Examples:
  sealab secret list

Usage:
  sealab secret list [options]

Options:
  --json            print the names as JSON
` + helpOption

	secretRemoveHelp = `Remove a secret.

A task that runs keeps what it has. The next start that names the secret fails.

Examples:
  sealab secret remove sealab/git/main

Usage:
  sealab secret remove [options] NAME

Options:
  --json            print the answer as JSON
` + helpOption

	secretRecoveryHelp = `Make a recovery key of the store, and show it once.

The recovery key opens the store on another host, or after the TPM is cleared,
with "sealab secret recover". A new one replaces the one before. The command
shows it only when standard output is a terminal, so that no agent and no log
gets it. Keep it away from the host.

Examples:
  sealab secret recovery

Usage:
  sealab secret recovery [options]

Options:
  --json            print the key as JSON
` + helpOption

	secretRecoverHelp = `Open the store with its recovery key.

The command reads the recovery key from standard input, and encrypts the key of
the store for this host.

Examples:
  sealab secret recover

Usage:
  sealab secret recover [options]

Options:
  --json            print the answer as JSON
` + helpOption

	volumeListHelp = `List volumes.

Each row has the volume, its owner, and the realms directly below the owner
that hold the volume, or - when none does. The owner is a realm, named from the
caller's realm down, or - for a volume of the caller's own realm and for a
volume that the host offers. Without --realm, the command lists the volumes of
the caller's realm and of each realm below it that the caller made. On the
host, it lists the volumes that the host offers, and then those of every realm,
with the column DIRECTORY when a volume is made of a directory of the host.
With --realm, it lists the volumes of that realm and of each realm below it.
A realm that the Linker holds is marked (held), and one whose record does not
parse or holds the intent to remove is not shown.

Examples:
  sealab volume list
  sealab volume list --realm team

Usage:
  sealab volume list [options]

Options:
  -r, --realm NAME  list the volumes of a realm that "sealab realm list" lists
  --json            print the volumes as JSON
` + helpOption

	volumeShowHelp = `Show one volume.

The command prints the owner of the volume when it is a realm other than the
caller's own, and each realm directly below the owner that holds the volume,
with the realm's name for it, its mode, rw or ro, and the part that each holds,
or -. Without --realm, the volume is one of the caller's realm, and on the host
one that the host offers, with the directory of the host that it is made of.
A realm that the Linker holds is marked (held), and one whose record does not
parse or holds the intent to remove is not shown.

Examples:
  sealab volume show main.src
  sealab volume show main.src --realm team

Usage:
  sealab volume show [options] NAME

Options:
  -r, --realm NAME  show a volume of a realm that "sealab realm list" lists
  --json            print the volume as JSON
` + helpOption

	volumeRemoveHelp = `Remove a volume, with its files.

The command refuses while a realm directly below the owner holds the volume or
a part of it: remove the realm first. A realm that the Linker holds counts too,
but for one whose record does not parse or holds the intent to remove, and the
operator retires it. It prints "volume NAME removed". Without --realm, the
volume is one of the caller's realm, and on the host one that the host offers.
The files of a volume made with --dir stay in their directory.

Examples:
  sealab volume remove main.src
  sealab volume remove main.src --realm team

Usage:
  sealab volume remove [options] NAME

Options:
  -r, --realm NAME  remove a volume of a realm that "sealab realm list" lists
  --json            print the answer as JSON
` + helpOption

	hostInstallHelp = `Set sealab up on this host, for the user who runs the command.

The command checks the host, turns linger on, loads the images, writes the units
of the Runner, the Linker and the telemetry service, starts them, and waits until
the Linker answers with the version of this binary. It reports each check that
fails before it changes anything, and prints each step as it takes it.

The command gives the image of that version the tag "localhost/sealab:installed",
and gives the root the word "sealab" for that tag when the root lacks the word.
A word "sealab" that leads elsewhere stays as it is, and the command says where it
leads. Each install moves the tag. A task that runs keeps its image, and a task
that starts later takes the image of the new version.

The images are the archives sealab.oci.tar and telemetry.oci.tar in DIR, and the
program sealab-tether stands beside this binary. The files of a release hold
them. The units name each image by its digest, and a task runs any image.

The Runner's unit names sealab-tether in the directory through which you ran
sealab, when the program there is the one beside this binary, and else beside
this binary. The command refuses a path below /nix/store, which a garbage
collection removes: add sealab to a Nix profile first.

The Runner's unit names runsc, the runtime of gVisor, when the PATH of this
command holds one. The command says whether it wrote that option. Without it,
sealab refuses --sandbox: install runsc, and run this command again.

The command writes sealab-runner.container, sealab-linker.container and
sealab-telemetry.container in the directory of Quadlet,
~/.config/containers/systemd. It stops and removes
sealab-svc-sealab.telemetry.write.container, the unit of telemetry that an
earlier version wrote. The first line of each says so and holds a sum of the
rest. A file of one of these names that lacks that line, or changed since, stops
the command, which shows the difference. So does a host where the module of Nix
runs sealab. The command changes no realm, volume, key or daemon.

A unit of the host serves no name. Before the first change, the command names
each file sealab-svc-*.container of yours in that directory: the names that such
a unit serves answer no more. It leaves each as is. "sealab skill changes" gives
the steps that make one a daemon, in the entry "the Linker owns the realm sys".

The same command of another version updates the install, or takes it back. It
changes the units that differ, and restarts only what changed: a run with
nothing to do changes nothing. Before the first change, "sealab linker --check"
of this version must pass, and "sealab-tether --version" must say that the
program carries an attached task, as that of this version does. A restart of the
Linker can end a task that an earlier version started with "sealab task run"
without --detach, so the command refuses to restart the Linker or the Runner
while one runs, and names it. When the Linker does not answer in time, or a unit
does not start, the command puts the old units and the tag back, starts the old
units and ends with an error.

Examples:
  sealab host install --dry-run
  sealab host install
  sealab host install --no-telemetry --images /srv/sealab/images

Usage:
  sealab host install [options]

Options:
  --dry-run       make the same checks, print each step, and change nothing
  --no-telemetry  leave the telemetry service out
  --images DIR    the directory of the image archives, by default
                  ../share/sealab/VERSION from the real path of this binary
  --json          print {"dry_run":...,"steps":[...]}
  -h, --help      print this help

The guide to work in a realm: sealab skill
`

	hostUninstallHelp = `Remove the units that "sealab host install" wrote.

The command stops and removes sealab-runner.container, sealab-linker.container
and sealab-telemetry.container, and sealab-svc-sealab.telemetry.write.container
of an earlier version, and no other unit. It also removes the key of the store
of secrets that the Linker's unit decrypted. It then prints what it leaves, and
where: the records, the store of secrets, the volumes, the images, the keys and
the programs. It
refuses while a task of a realm runs, and names the realm: wait for the task, or
stop it with "sealab task stop". Stop the daemon of a daemon's task with
"sealab daemon stop". It refuses a unit file of one of these names that
"sealab host install" did not write, or that changed since, and shows the
difference. It also refuses a host where the module of Nix runs sealab.

Examples:
  sealab host uninstall --dry-run
  sealab host uninstall

Usage:
  sealab host uninstall [options]

Options:
  --dry-run   make the same checks, print each step, and change nothing
  --json      print {"dry_run":...,"steps":[...],"left":[...]}
  -h, --help  print this help

The guide to work in a realm: sealab skill
`
)
