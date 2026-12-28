package linker

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"

	"tangled.org/olix0r.net/sealab/internal/hop"
	"tangled.org/olix0r.net/sealab/internal/paths"
	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// The prose of both services names no process that answers, and no other
// service than the two, as docs/realm-contract.md, "What a service does",
// requires: a realm that holds one of them and nothing else must not learn of
// another service from this description.

// A part of a realm's name, a task's label and a volume's name have one form,
// which the Runner checks too. TestTheServicesGiveTheirNumbers keeps
// maxNamePart equal to the prose.
const maxNamePart = runner.MaxNamePart

// TaskHeader is the header of an answer of Run that carries the
// task's id. The id is always there, and a label is not.
const TaskHeader = "Task-Id"

// maxQuotedImage bounds the part of a refused image name that the refusal of
// Spawn, Run or NewDaemon quotes. The refusal ends with the realm's image list, and WriteError cuts a
// message above 4096 bytes, so the quote and the list must fit together. %q
// writes at most 4 bytes for each byte of input, so the quote takes at most
// 1024 bytes. The bound is of bytes: one of characters, as %.256q has, lets a
// character of four bytes take ten. The list takes at most maxImageList bytes and the count of the
// rest. The fixed text takes under 150 bytes. The sum stays below 3300 bytes.
const maxQuotedImage = 256

// quotedImage quotes the refused image name, cut to maxQuotedImage bytes at a
// whole character, and says so when it cut.
func quotedImage(name string) string {
	if len(name) <= maxQuotedImage {
		return fmt.Sprintf("%q", name)
	}
	cut := maxQuotedImage
	for !utf8.RuneStart(name[cut]) {
		cut--
	}
	return fmt.Sprintf("%q (cut to its first %d bytes)", name[:cut], maxQuotedImage)
}

// maxImageList bounds the bytes of the words in the image list of a refusal.
const maxImageList = 2048

// imageList returns the words of images, sorted, as a refusal lists them: as
// many as maxImageList holds, and the count of the rest.
func imageList(images map[string]string) string {
	if len(images) == 0 {
		return "none"
	}
	words := slices.Sorted(maps.Keys(images))
	n := 0
	for i, w := range words {
		if n += len(w) + len(", "); n > maxImageList {
			return fmt.Sprintf("%s and %d more", strings.Join(words[:i], ", "), len(words)-i)
		}
	}
	return strings.Join(words, ", ")
}

func validNamePart(s string) bool { return runner.ValidNamePart(s) }

// splitName returns the parts of a realm's name, or an error when it is not
// one: parts of validNamePart joined by "/".
func splitName(name string) ([]string, error) {
	parts := strings.Split(name, "/")
	for _, p := range parts {
		if !validNamePart(p) {
			return nil, service.Errorf(service.InvalidArgument, "%q is not a realm's name: each part is a lower-case letter, then lower-case letters, digits or \"-\", at most %d bytes, and a realm below another is PARENT/NAME", name, maxNamePart)
		}
	}
	return parts, nil
}

// checkRealmRef refuses a member realm that is neither a name nor an id. The
// check reads the text alone, so its answer says nothing of what exists.
func checkRealmRef(ref string) error {
	if service.ValidID(ref) {
		return nil
	}
	_, err := splitName(ref)
	return err
}

// nameEntry is one name in an answer about a realm.
type nameEntry struct {
	Name     string `json:"name" jsonschema:"The left side of a bind of the realm: a path, such as /model or /model/anthropic, which a task in it calls, with everything below it."`
	Protocol string `json:"protocol,omitempty" jsonschema:"The protocol of the service that the name leads to, as GET / gives it: what the service states in its description, read now, such as anthropic.com/messages/v1. Absent for a path that has more services below it. Absent when its description states none, and when it cannot be read now."`
	To       string `json:"to,omitempty" jsonschema:"The caller's own path that this bind leads to, such as /team.anthropic. Absent in an answer about the caller's realm, and for a name that leads to no service of the host, but for a name that leads to a name that the root binds."`
	Source   string `json:"source,omitempty" jsonschema:"For a name that leads to no service of the host: where it leads, as \"daemon NAME\" for a name that the daemon NAME of the realm serves, as \"task ID\" for a name that the task ID of the realm serves, ./REALM/.../NAME for an inward name of the realm, a path that starts at the realm, /REALM/.../NAME for a name that a realm above serves or takes inward, a path that starts at the root, or for a task at the task's realm, and \"nothing serves it now\" for a name of the realm that no live daemon and no live task of the realm serves; an inward name gives its target whether or not a daemon or a task serves it now. For the host, a name that leads to a name that the root binds has to and that path, as /REALM/.../NAME. In an answer about the caller's realm, only an inward name has it: its target, or \"nothing serves it now\" for one with the empty target that no live daemon and no live task of the realm serves. Absent for a name that leads to a service of the host, for a name that the caller's base holds from above, and in each entry of realms, as List and Show give them."`
	Own      bool   `json:"own,omitempty" jsonschema:"true for a bind of the realm's own, whose right side is a path from the realm itself: one that a Bind with no realm made, one that a Bind of the realm with a local right side made, or one of a name that a daemon or a task of the realm serves or served. Absent for a bind that the maker made, for a name of the host in an answer about the root, and in each entry of realms, as List and Show give them."`
	Given    string `json:"given,omitempty" jsonschema:"What the maker of the realm gave as the right side of the bind, a path such as /team.anthropic or ./svc/bsky, in a form that New and Bind take again. Only an entry of an answer about a realm directly below the caller's realm has it, and no entry of realms. Absent for a served name and for an inward name of the realm."`
}

// selfInfo says where the caller is: the member realm of GET /, and the head
// of Show with no realm.
type selfInfo struct {
	Name         string            `json:"name,omitempty" jsonschema:"The name of the caller's realm, from the host down, such as daftpunk or daftpunk/helper. A task that a task ran with no realm named is in the realm of that task. Absent on the host."`
	Task         string            `json:"task,omitempty" jsonschema:"The id of the caller's task. Absent on the host."`
	MemoryMax    uint64            `json:"memory_max,omitempty" jsonschema:"The memory limit in bytes that binds the caller: the least of every realm above the caller. Absent on the host."`
	ProcessesMax uint64            `json:"processes_max,omitempty" jsonschema:"The limit on processes and threads that binds the caller: the least of every realm above the caller. Absent when none binds."`
	CPUMax       uint64            `json:"cpu_max,omitempty" jsonschema:"The bound on CPU in thousandths of one core that binds the caller: the least of every realm above the caller. Absent when none binds."`
	LiveMax      uint64            `json:"live_max,omitempty" jsonschema:"The bound on live realms and tasks that binds the caller: the least of every realm above the caller. Absent when none binds."`
	Owned        []string          `json:"owned,omitempty" jsonschema:"The names of the volumes that the caller's realm owns, sorted. Absent when the realm owns none."`
	Attrs        map[string]string `json:"attrs,omitempty" jsonschema:"The attributes of the caller's realm, each a key with a value. Absent when it has none."`
}

// The greatest limits that New and Bind take. A larger memory_max turns the
// limit off in effect, and a larger cpu_max makes a quota that the kernel
// refuses at the start of each task. A record from before these bounds
// restores as it is: restore runs no check.
const (
	// maxMemoryMax is 1 PiB.
	maxMemoryMax = 1 << 50
	// maxCPUMax is 1000 cores, in thousandths of one core.
	maxCPUMax = 1_000_000
)

// checkGreatest refuses a memory_max or a cpu_max above its greatest value.
func checkGreatest(memory, cpu uint64) error {
	if memory > maxMemoryMax {
		return service.Errorf(service.InvalidArgument, "the memory limit is %d, and the greatest value is %d, 1 PiB", memory, uint64(maxMemoryMax))
	}
	if cpu > maxCPUMax {
		return service.Errorf(service.InvalidArgument, "the bound on CPU is %d, and the greatest value is %d, 1000 cores", cpu, uint64(maxCPUMax))
	}
	return nil
}

type newInput struct {
	Name  string            `json:"name" jsonschema:"The realm's name: one part, such as daftpunk, or PARENT/NAME for the realm below PARENT, a realm that the caller made. A part is a lower-case letter, then lower-case letters, digits or -, at most 63 bytes."`
	Bind  boundNames        `json:"bind,omitempty" jsonschema:"What the realm holds: an object from a path of the realm to a path of its source, such as {\"/model/anthropic\":\"/team.anthropic\",\"/bsky\":\"./svc/bsky\"}, or a list of paths, which binds each under itself. A bind lends everything below its right side, now and later. A path has one part or more after a \"/\", each a letter, then letters, digits, \".\", \"_\" or \"-\". A right side that starts with \"./\" is a local path of the maker: it leads down by the names of realms to a name that a daemon or a task serves, or to a realm, which is a set, and it reads no bind of a realm. A side with no \"/\" is a name of one part: anthropic is /anthropic. Only a path with more below it, a set, takes a longer left side below it, and no two binds have one left side. The root holds the system's services at /sys/realm, /sys/task, /sys/version and /sys/volume, and a realm holds /sys/volume, by any path, only with /sys/realm. A name of before, such as sealab.task, is read as its path. At most 128 names. When absent, the realm holds no service names."`
	Attrs map[string]string `json:"attrs,omitempty" jsonschema:"The attributes of the realm, each a key with a value: grants that no task calls. The one key is sealab.telemetry/facts, and its one value is enabled: the system then puts the facts that a daemon or a task of the realm states of a call, in the trailer Sealab-Facts, on its span of the call. The caller of the call gets them too, in the trailer Sealab-Facts, also when the system makes no span. The realm of that daemon or task decides: not the caller's realm, not a realm between them, and not a realm that holds the name of the server. A maker lends an attribute that its own realm holds with the same value; the host holds each. When absent, the realm holds none."`
	// The prose of the limits gives runner.DefaultMemoryMax,
	// defaultProcesses, runner.MinProcesses, maxMemoryMax and maxCPUMax as numbers.
	// TestTheServicesGiveTheirNumbers keeps them equal.
	MemoryMax    uint64            `json:"memory_max,omitempty" jsonschema:"A memory limit in bytes for every task in the realm and below it, together, with no swap. At most 1 PiB (1125899906842624 bytes). When absent: 2 GiB (2147483648 bytes) for a realm directly below the root, and no limit of its own for a realm below another."`
	ProcessesMax uint64            `json:"processes_max,omitempty" jsonschema:"A limit on the processes and threads of every task in the realm and below it, together. At least 64. When absent or 0: 512 for a realm directly below the root, and no limit of its own for a realm below another."`
	CPUMax       uint64            `json:"cpu_max,omitempty" jsonschema:"A bound on CPU in thousandths of one core (1000 is one core) for every task in the realm and below it, together, and for each task's container. At least 10, a hundredth of one core, and at most 1000000, 1000 cores. A value above the host's count of cores is taken. No realm gets a default: when absent or 0, the realm has no bound of its own. The least bound of the realm and the realms above it binds."`
	LiveMax      uint64            `json:"live_max,omitempty" jsonschema:"A bound on the live realms and tasks in the realm and below it: each realm below, each daemon, each task that is starting or running, each start in flight, and what a removal or a stop holds until it lands. The realm itself does not count. A New, a NewDaemon, a Run or a Spawn that would pass it is unavailable. No realm gets a default: when absent or 0, the realm has no bound of its own. The least bound of the realm and the realms above it binds, and the host's cap on live realms and tasks stays."`
	Images       map[string]string `json:"images,omitempty" jsonschema:"The images of the realm: an object from each word to its source, such as {\"agent\":\"agent\"}. A word is a lower-case letter, then lower-case letters, digits or -, at most 63 bytes. A task of the realm gives the word to Run or Spawn, which take no full name. A source is a word held by the realm's immediate parent, whether the host or a task makes the realm. The parent of a realm directly below the root is the root, which holds the words that a Bind with no realm gives it. At most 64 images. When absent, the realm holds none."`
	Networks     map[string]string `json:"networks,omitempty" jsonschema:"The networks of the realm: an object from each word to its source, such as {\"inet\":\"inet\"}. A word has the form of a word of images. A task of the realm gives the word to Run or Spawn, and a task that gives none has the realm's tethers, or has no network when the realm holds none. A source is a word held by the immediate parent, as for images. At most 16 networks. When absent, the realm holds none."`
	Devices      map[string]string `json:"devices,omitempty" jsonschema:"The devices of the realm: an object from each word to its source, such as {\"gpu\":\"gpu\"}. A word has the form of a word of images. A task of the realm gives the words of the devices that it uses to Run or Spawn, and a task that gives none has none. A source is a word held by the immediate parent, as for images. At most 16 devices. When absent, the realm holds none."`
	Tethers      map[string]string `json:"tethers,omitempty" jsonschema:"The tethers of the realm: an object from each path of the realm to a path of the realm above, such as {\"/llm\":\"/providers/anthropic\"}. A path is a \"/\" and parts joined by \"/\", each a letter, then letters, digits, \".\", \"_\" or \"-\". A bind gives each path above that is its source or below it, with the left side in place of the source, so a prefix takes each tether below it. A prefix also gives what is added below it later. Of two left sides at or above one path, the longer one alone takes it. A source is a path of the realm above, and for a realm directly below the root a path of the root, which holds the text of each tether. A realm takes and lends a tether whole. At most 64 rules, counted after the prefixes are read: a rule that two tethers of the realm hold counts twice. A task of the realm whose start gives no network has the realm's tethers: it reaches what they lead to, and nothing else. A task whose start gives a network has that network, and not the tethers. When absent, the realm holds none."`
	Volumes      []string          `json:"volumes,omitempty" jsonschema:"The volumes of the realm, each SOURCE:NAME, SOURCE:NAME:ro or SOURCE:NAME:rw, such as [\"team.src:src\"]. Each task of the realm has each volume at /vol/NAME, read-only if the source is read-only or the mode is :ro, and read-write otherwise. SOURCE is a volume of the realm's source, or a volume that the realm's source owns, which a task of the source or its maker made with /sys/volume. SOURCE/PATH gives the directory PATH of that volume alone: PATH is elements of letters, digits, . _ or -, joined by /, none of them \".\" or \"..\". A realm that holds a part lends it as it holds it, or lends SOURCE/PATH of it. A realm holds at most 7 parts, and a volume that it holds whole is no part. NAME has the form of a part of the realm's name."`
	Env          map[string]string `json:"env,omitempty" jsonschema:"Environment variables of each task of the realm, by name: a name has letters, digits and underscores, and does not start with a digit. At most 64 variables, of at most 32768 bytes in their names and values. Other processes of the host user can read the values, so no value may be a secret. A TRACEPARENT that is a valid trace context puts the realm's tasks in that trace: a task has the trace and flags of it, with the span of the task's life as parent; another value passes as written."`
	Workdir      string            `json:"workdir,omitempty" jsonschema:"The working directory of each task of the realm that gives no workdir, such as /vol/src/ws: an absolute, clean path of at most 1024 bytes, not below /tmp, /var/tmp, /run or /dev. No one makes it: a Run or a Spawn gets invalid_argument when it is no directory in a volume, and the task fails at its start when it is missing on the image's root. When absent, such a task starts in its image's own working directory."`
}

type showInput struct {
	Realm string `json:"realm,omitempty" jsonschema:"The realm: its name as the caller writes it, or its id. When absent, the answer is about the caller's realm."`
	Usage bool   `json:"usage,omitempty" jsonschema:"true asks for memory_bytes and cpu_usec of the realm. The system then reads them from the host, so a caller that does not show them leaves this out. When absent or false, the realm has neither. Without realm, it has no effect."`
}

type listInput struct {
	Usage bool `json:"usage,omitempty" jsonschema:"true asks for memory_bytes and cpu_usec of each realm. The system then reads them from the host, so a caller that does not show them leaves this out. When absent or false, no realm has them."`
}

type realmInput struct {
	Realm string `json:"realm" jsonschema:"The realm: its name as the caller writes it, such as daftpunk, or its id."`
}

type bindInput struct {
	Realm        string            `json:"realm,omitempty" jsonschema:"The realm: its name as the caller writes it, such as daftpunk, or its id. When absent, the call acts on the caller's own realm, or for the host on the root. It takes only bind, each in the form /PATH=./REALM/.../NAME2, and exact, and on the host images, networks, devices and tethers too, or unbind alone: see Bind."`
	Bind         boundNames        `json:"bind,omitempty" jsonschema:"The binds to set, in the form of New. A right side ./REALM/.../NAME2 makes an inward name of the realm: it is a path from the realm that the call changes, but for a left side that the maker bound to a local path, which stays a path of the maker. A left side that the realm holds is bound to the new right side, and one that it does not hold is added. An inward name that the realm holds is refused, but with exact. Without realm, each is /PATH=./REALM/.../NAME2, and a left side that the realm holds is refused, but for an inward name with exact. NAME=REALM/.../NAME2 is the same bind."`
	Attrs        map[string]string `json:"attrs,omitempty" jsonschema:"The attributes to set, in the form of New. No call without realm takes them."`
	Images       map[string]string `json:"images,omitempty" jsonschema:"The images to set, in the form of New. A word that the realm holds leads to the new source, and a word that it does not hold is added. On the host without realm, the images of the root, each with its full name as its source, such as localhost/sealab-agent:dev."`
	Networks     map[string]string `json:"networks,omitempty" jsonschema:"The networks to set, in the form of New. A word that the realm holds leads to the new source, and a word that it does not hold is added. On the host without realm, the networks of the root. The source of each is pasta, alone or with a colon and options among --map-guest-addr,none, --no-map-gw, -4, -T,PORT, -u,PORT and -U,PORT, joined by commas, or the name of a podman network of the host. -u,PORT opens UDP port PORT of the host, on each of its addresses, to the task. -U,PORT gives the task UDP port PORT of the host's loopback."`
	Devices      map[string]string `json:"devices,omitempty" jsonschema:"The devices to set, in the form of New. A word that the realm holds leads to the new source, and a word that it does not hold is added. On the host without realm, the devices of the root, each with the CDI name of a device of the host as its source, VENDOR/CLASS=NAME, or the path /dev/kvm, and no other path."`
	Tethers      map[string]string `json:"tethers,omitempty" jsonschema:"The tethers to set, in the form of New. A path that the realm holds is bound to the new source, and a path that it does not hold is added. A prefix also gives what is added below it later. On the host without realm, the tethers of the root: each path with the text of one tether as its source: one rule or more, with \";\" between two, such as {\"/providers/anthropic\":\"out tls to api.anthropic.com:443\"}. A space, a tab, a carriage return and a line end are free before and after each rule, one \";\" can stand after the last, and a rule given twice stands once. The system stores the rules in the order given, with \"; \" between two. A rule starts with \"in \" or \"out \", holds printable ASCII and no comma, and has at most 1024 bytes. The root holds at most 64 rules in all its tethers. The system has the rules of each tether that the call adds or changes checked by sealab-tether, the program that makes the network of a task with tethers, and refuses one that sealab-tether refuses. No path of the root has a path below it."`
	Volumes      []string          `json:"volumes,omitempty" jsonschema:"The volumes to set, in the form of New. A volume of the same NAME is replaced, and any other is added. A realm cannot hold a volume under a name that it owns."`
	Env          map[string]string `json:"env,omitempty" jsonschema:"The variables to set, in the form of New. A variable of the same name is replaced, and any other is added."`
	Workdir      string            `json:"workdir,omitempty" jsonschema:"The working directory to set, in the form of New. When absent or empty, the realm's own stays."`
	MemoryMax    uint64            `json:"memory_max,omitempty" jsonschema:"The memory limit to set, in the form of New. When absent or 0, the realm's own stays."`
	ProcessesMax uint64            `json:"processes_max,omitempty" jsonschema:"The limit on processes and threads to set, in the form of New. When absent or 0, the realm's own stays."`
	CPUMax       uint64            `json:"cpu_max,omitempty" jsonschema:"The bound on CPU to set, in the form of New. When absent or 0, the realm's own stays."`
	LiveMax      uint64            `json:"live_max,omitempty" jsonschema:"The bound on live realms and tasks to set, in the form of New. When absent or 0, the realm's own stays. A bound below what lives now is taken and stops nothing: each start is refused until the count is below it. A change of this member waits for no task."`
	Unbind       *unbindInput      `json:"unbind,omitempty" jsonschema:"What to take away, by key. It stands alone in its call, with realm or without. See Bind."`
	Exact        bool              `json:"exact,omitempty" jsonschema:"When true, the realm becomes what New would make with the same members, with the defaults of New: what the call does not name goes, but for an inward name whose path leads to a name that its last realm serves or to a realm, or that a realm directly below holds, and a limit that it does not name is the default of New. The realm's id, name, place, owned volumes, realms below and task records stay. Without realm, only the inward names that the call does not give go, and on the host each word and each tether of the root that it does not give goes too. When absent or false, each member but unbind sets what it names, and nothing is taken away but what unbind names."`
}

type realmOutput struct {
	ID           string            `json:"id,omitempty" jsonschema:"The realm's id. Absent in an answer about the caller's realm."`
	Name         string            `json:"name,omitempty" jsonschema:"The realm's name, as the caller writes it. In an answer about the caller's realm, its name from the host down. Absent on the host."`
	Task         string            `json:"task,omitempty" jsonschema:"In an answer about the caller's realm: the id of the caller's task."`
	Services     []nameEntry       `json:"services" jsonschema:"Each service that the realm holds, by the name that it holds it under, sorted by name."`
	Attrs        map[string]string `json:"attrs,omitempty" jsonschema:"The realm's attributes, as New takes them. In an answer about the caller's realm, those that the caller's realm holds; on the host without realm, each that the system knows. Absent when there are none."`
	MemoryMax    uint64            `json:"memory_max,omitempty" jsonschema:"The realm's memory limit in bytes, as its maker gave it. Absent when it has none of its own. In an answer about the caller's realm: the limit that binds the caller."`
	ProcessesMax uint64            `json:"processes_max,omitempty" jsonschema:"The realm's limit on processes and threads. Absent when it has none of its own. In an answer about the caller's realm: the limit that binds the caller."`
	CPUMax       uint64            `json:"cpu_max,omitempty" jsonschema:"The realm's bound on CPU in thousandths of one core, as its maker gave it. Absent when it has none of its own. In an answer about the caller's realm: the bound that binds the caller."`
	LiveMax      uint64            `json:"live_max,omitempty" jsonschema:"The realm's bound on live realms and tasks, as its maker gave it. Absent when it has none of its own. In an answer about the caller's realm: the bound that binds the caller."`
	Daemons      []daemonOutput    `json:"daemons,omitempty" jsonschema:"The daemons in the realm, in the form of /sys/task/ListDaemons. The tasks that they started are in tasks, each below its daemon. A daemon in a realm below is not here. Absent when it has none, and in an answer about the caller's realm."`
	Tasks        []taskOutput      `json:"tasks,omitempty" jsonschema:"The tasks in the realm, that run and that ended, as a tree in the form of /sys/task/List. A task in a realm below is not here. Absent when it has none, and in an answer about the caller's realm. Absent from an answer of New or Bind that cannot read the tasks."`
	Realms       []realmEntry      `json:"realms,omitempty" jsonschema:"The realms below the realm, at any depth, sorted by name, in the form of List. Absent when there are none, and in an answer about the caller's realm."`
	Images       []imageEntry      `json:"images,omitempty" jsonschema:"The realm's images, sorted by word. On the host without realm: the images of the root. Absent when there are none."`
	Networks     []networkEntry    `json:"networks,omitempty" jsonschema:"The realm's networks, sorted by word. On the host without realm: the networks of the root. Absent when there are none."`
	Devices      []deviceEntry     `json:"devices,omitempty" jsonschema:"The realm's devices, sorted by word. On the host without realm: the devices of the root. Absent when there are none."`
	Tethers      []tetherEntry     `json:"tethers,omitempty" jsonschema:"The realm's tethers, sorted by path. On the host without realm: the tethers of the root. Absent when there are none."`
	Volumes      []volumeEntry     `json:"volumes,omitempty" jsonschema:"The realm's volumes, sorted by name. On the host without realm: each source of a volume that the host offers. Absent when there are none."`
	Owned        []string          `json:"owned,omitempty" jsonschema:"The names of the volumes that the realm owns, sorted. In an answer about the caller's realm, the names of the volumes that the caller's realm owns. Absent when it owns none."`
	Env          map[string]string `json:"env,omitempty" jsonschema:"The realm's environment, as its maker gave it: each task of the realm has it, under the task's own env. Absent when it has none, and in an answer about the caller's realm."`
	Workdir      string            `json:"workdir,omitempty" jsonschema:"The realm's working directory, as its maker gave it: each task of the realm starts in it, unless the task gives its own. Absent when it has none, and in an answer about the caller's realm."`
	MemoryBytes  *uint64           `json:"memory_bytes,omitempty" jsonschema:"The resident memory of the processes of the realm now, in bytes: their own pages and the pages of files that they map, without the cache of files. A memory limit counts more: that cache, the files in /tmp and the kernel's own memory. The kernel counts it for the realm with every task and realm below it, together. A call gets it only with usage. Absent when the host gives none, with no error."`
	CPUUsec      *uint64           `json:"cpu_usec,omitempty" jsonschema:"The processor time that the realm has used, in microseconds, as the kernel counts it for the realm with every task and realm below it, together. It counts from the time the realm was made. Two reads of it make a rate. A call gets it only with usage. Absent when the host gives none, with no error."`
	Unbound      *unboundOutput    `json:"unbound,omitempty" jsonschema:"In an answer of Bind with unbind: what the removal does that the realm's record does not show. Absent when it does nothing of the kind, and in every other answer."`
}

type realmEntry struct {
	ID           string         `json:"id" jsonschema:"The realm's id."`
	Name         string         `json:"name,omitempty" jsonschema:"The realm's name, as the caller writes it."`
	Services     []nameEntry    `json:"services" jsonschema:"Each service that the realm holds, with the caller's name that it leads to when it leads to a service of the host, sorted by name. No protocol: Show gives it."`
	Networks     []networkEntry `json:"networks,omitempty" jsonschema:"The realm's networks, sorted by word. Absent when it has none."`
	Devices      []deviceEntry  `json:"devices,omitempty" jsonschema:"The realm's devices, sorted by word. Absent when it has none."`
	Tethered     bool           `json:"tethered,omitempty" jsonschema:"true when the realm holds a tether now. Only List gives it. Absent otherwise."`
	TasksRunning int            `json:"tasks_running" jsonschema:"The number of its tasks that are starting or running, with the tasks that they ran."`
	TasksEnded   int            `json:"tasks_ended" jsonschema:"The number of its tasks that ended and that it still holds, with the tasks that they ran."`
	MemoryBytes  *uint64        `json:"memory_bytes,omitempty" jsonschema:"The resident memory of the processes of the realm now, in bytes: their own pages and the pages of files that they map, without the cache of files. A memory limit counts more: that cache, the files in /tmp and the kernel's own memory. The kernel counts it for the realm with every task and realm below it, together. A call gets it only with usage. Absent when the host gives none, with no error."`
	CPUUsec      *uint64        `json:"cpu_usec,omitempty" jsonschema:"The processor time that the realm has used, in microseconds, as the kernel counts it for the realm with every task and realm below it, together. It counts from the time the realm was made. Two reads of it make a rate. A call gets it only with usage. Absent when the host gives none, with no error."`
}

type realmListOutput struct {
	Realms []realmEntry `json:"realms" jsonschema:"Each realm that the caller made, at any depth, sorted by name. It is empty when there are none."`
}

type removeOutput struct {
	TasksStopped int  `json:"tasks_stopped" jsonschema:"The number of tasks that were starting or running, which the removal stopped."`
	TasksRemoved int  `json:"tasks_removed" jsonschema:"The number of tasks that had ended, which the removal removed with what they printed."`
	Realms       int  `json:"realms" jsonschema:"The number of realms that went: the realm and each realm below it."`
	Done         bool `json:"done" jsonschema:"true when every task has ended and everything is gone, and false when the removal is accepted and goes on."`
}

type runInput struct {
	Realm   string            `json:"realm,omitempty" jsonschema:"The realm to run in, a realm that the caller made: its name as the caller writes it, such as daftpunk, or its id. When absent, the task runs below the caller, in the caller's realm; on the host, realm is required."`
	Label   string            `json:"label,omitempty" jsonschema:"A handle for the task: a lower-case letter, then lower-case letters, digits or -, at most 63 bytes. The label is unique among tasks with the same parent, including ended tasks. The parent is the named realm, or the caller when no realm is named. When absent, the task has only its id."`
	Image   string            `json:"image" jsonschema:"The image to run: a word of the realm's images, as Show lists them, such as agent."`
	Args    []string          `json:"args,omitempty" jsonschema:"What the image runs: a program and its arguments, such as claude and its task in the image of the agents. When absent, the image's own command runs."`
	Env     map[string]string `json:"env,omitempty" jsonschema:"Environment variables of the task, by name. A name has letters, digits and underscores, and does not start with a digit. At most 64 variables, of at most 32768 bytes in their names and values. Other processes of the host user can read the values, so no value may be a secret. A TRACEPARENT that is a valid trace context puts the task in that trace: the task gets its trace and flags, with the span of the task's life as parent; another value passes as written."`
	Network string            `json:"network,omitempty" jsonschema:"The network of the task: a word of the realm's networks, as Show lists them, such as inet. At most one. The task is starting until the host has a default route. When absent, the task has its realm's tethers, and in a realm with no tether it has no network."`
	Devices []string          `json:"devices,omitempty" jsonschema:"The devices of the task: words of the realm's devices, as Show lists them, such as gpu, each once. The root of a task with a device other than /dev/kvm is not read-only. When absent, the task has no device."`
	// The working directory is no mount: the task reaches only what its
	// image and its realm's volumes hold, wherever it starts.
	Workdir string   `json:"workdir,omitempty" jsonschema:"The working directory in which the task starts, in place of its realm's: an absolute, clean path of at most 1024 bytes, not below /tmp, /var/tmp, /run or /dev. When absent, the realm's, or the image's own when the realm has none. No part of its path is a link in the image, or the start gets invalid_argument."`
	Serve   []string `json:"serve,omitempty" jsonschema:"The names that the task serves, with the rules of serve of NewDaemon: each is a label, or in the earlier form a service name of at most 84 bytes, and appears once. Only a call that names a realm takes serve: the maker of the realm. A name is not one that the maker bound in the realm, one that a bind of the realm is below, an inward name of the realm that has a target, or a name that a daemon or another task of the realm serves; with local, only the last of these is checked. Without local, from the accept of the start until the task has ended or a stop of it is accepted, the realm binds each name, /NAME to ./NAME: every task of the realm calls it, and the realm may lend it to the realms below it. The task binds a unix socket at /run/sealab/serve/NAME.sock for each name, with mode 0666, and the system calls that socket. Absent: the task serves no name."`
	Local   bool     `json:"local,omitempty" jsonschema:"true makes the names of serve local: the task serves ./NAME, and the system makes no bind of it, so no task of the realm calls it until the realm or its maker binds ./NAME. A name that the realm still holds with nothing that serves it is a bind to ./NAME, and reaches the task. Its maker reaches it by the path ./REALM/NAME. true with no serve is refused. Absent or false: the realm binds each name."`
	// Do not add a member for mounts, for a source of a network or of a
	// device, for names to hold or for limits. A mount gives a task a host path, so it
	// confers the host user, and holding TaskService must not. Network and
	// Devices are words that the realm holds, so they confer nothing that the
	// realm's maker did not lend. A task holds its realm's names, and a task
	// that must hold less runs in a realm that holds less.
}

type spawnOutput struct {
	ID string `json:"id" jsonschema:"The task's id: 8 lower-case letters and digits, unique on the host. Show, Wait, Output, Stop and Remove take it."`
}

type taskInput struct {
	Task  string `json:"task" jsonschema:"The task: its id, or its label. With realm, a label names a task that was run with that realm named; without realm, a task that the caller ran with no realm named."`
	Realm string `json:"realm,omitempty" jsonschema:"The realm of the task: its name as the caller writes it, or its id. With an id, the task must have been run with that realm named, or a daemon of that realm must have started it."`
}

type waitInput struct {
	Task           string `json:"task" jsonschema:"The task: its id, or its label. With realm, a label names a task that was run with that realm named; without realm, a task that the caller ran with no realm named."`
	Realm          string `json:"realm,omitempty" jsonschema:"The realm of the task: its name as the caller writes it, or its id. With an id, the task must have been run with that realm named, or a daemon of that realm must have started it."`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"How long to hold the call while the task has not ended, in whole seconds, from 0 to 60. Absent or 0: answer at once."`
}

type taskListInput struct {
	Realm string `json:"realm,omitempty" jsonschema:"The realm: its name as the caller writes it, or its id. When realm is absent, List returns every readable task except the caller itself."`
	Usage bool   `json:"usage,omitempty" jsonschema:"true asks for memory_bytes and cpu_usec of each task that is running. The system then reads them from the host, two files for each such task, so a caller that does not show them leaves this out. When absent or false, no task has them."`
}

type taskShowInput struct {
	Task  string `json:"task" jsonschema:"The task: its id, or its label. With realm, a label names a task that was run with that realm named; without realm, a task that the caller ran with no realm named."`
	Realm string `json:"realm,omitempty" jsonschema:"The realm of the task: its name as the caller writes it, or its id. With an id, the task must have been run with that realm named, or a daemon of that realm must have started it."`
	Usage bool   `json:"usage,omitempty" jsonschema:"true asks for memory_bytes and cpu_usec of the task when it is running. The system then reads them from the host, two files, so a caller that does not show them leaves this out. When absent or false, the task has neither."`
}

type taskOutput struct {
	ID            string            `json:"id" jsonschema:"The task's id."`
	Below         string            `json:"below,omitempty" jsonschema:"In a list: the id of the task above this one in the list, which ran it with no realm named, or the id of its daemon. Absent for a task at the top of the list."`
	Daemon        string            `json:"daemon,omitempty" jsonschema:"The name of the daemon that started the task. Absent for a task that no daemon started."`
	Label         string            `json:"label,omitempty" jsonschema:"The task's label. Absent when it has none."`
	Realm         string            `json:"realm,omitempty" jsonschema:"The name of the realm that the task is in, when the caller made that realm. Absent for a task in the caller's own realm, or in a realm that the caller did not make."`
	Image         string            `json:"image" jsonschema:"The full name of the image that the task runs."`
	Word          string            `json:"word,omitempty" jsonschema:"The word of the realm's images that the caller gave. Absent when the task's record holds none."`
	Network       string            `json:"network,omitempty" jsonschema:"The word of the realm's networks that the caller gave. Absent when the start gave none: the task then has the tethers that its realm held at its start, or no network when the realm held none."`
	Devices       []string          `json:"devices,omitempty" jsonschema:"The words of the realm's devices that the caller gave. Absent for a task with no device."`
	Tethered      bool              `json:"tethered,omitempty" jsonschema:"true when the task started with a tether, by its record. Only List gives it. Absent otherwise, also for a task that an earlier version of the system recorded."`
	State         string            `json:"state" jsonschema:"The task's state: starting, running, exited, failed or stopped. starting: from the moment that Run or Spawn accepts it, while its container is being made. running: the container exists. exited: it ended with status 0. failed: it ended with another status, could not start, or lost the sealab-tether that carried it. stopped: a stop or the removal of its realm ended it, or the host lost it."`
	ExitCode      *int              `json:"exit_code,omitempty" jsonschema:"The exit status of a task that ended: 0 for exited, and for failed and stopped the status with which it ended, such as 137 when the kernel killed it at the memory limit. Absent while the task is starting or running, and when it ended with no status."`
	Reason        string            `json:"reason,omitempty" jsonschema:"Why the task ended: self, stopped, tether or lost. self: it ended by itself, also when the kernel killed it. stopped: a stop ended it. tether: the sealab-tether that carried it was killed or failed, or the network of a task ended while the task ran, so it is failed and has no exit status. lost: the host no longer holds it, as after a reboot, and its exit status and what it printed are gone. Absent while the task is starting or running."`
	StartedAt     time.Time         `json:"started_at,omitzero" jsonschema:"When the system accepted the task, as RFC 3339 text. Absent for a task that an earlier version of the system recorded."`
	TraceID       string            `json:"trace_id,omitempty" jsonschema:"The id of the trace that the task is in: 32 hexadecimal digits. A call of the task that brings no trace context of its own is in this trace, and so is each task that it starts with such a call. It is the trace of the call that started the task, or the trace that the task's own env or its realm's environment names in TRACEPARENT. Absent for a task that an earlier version of the system recorded."`
	EndedAt       time.Time         `json:"ended_at,omitzero" jsonschema:"When the system learned that the task ended, or when a stop of it began, as RFC 3339 text. Absent while the task is starting or running."`
	OutputKept    int64             `json:"output_kept" jsonschema:"The number of bytes of the task's standard output that are kept: the first bytes that it printed. It is the count of the bytes that stay, and not the size of one answer of Output."`
	OutputDropped int64             `json:"output_dropped" jsonschema:"The number of bytes that the task printed on standard output after the kept bytes, which are dropped. Above 0, the end of the output is missing, and the result is cut."`
	MemoryBytes   *uint64           `json:"memory_bytes,omitempty" jsonschema:"The resident memory of the processes of the task now, in bytes: their own pages and the pages of files that they map, without the cache of files. A memory limit counts more: that cache, the files in /tmp and the kernel's own memory. The kernel counts it for the task alone, without the tasks below it. Present while the task is running, when the host gives it; absent otherwise, with no error."`
	CPUUsec       *uint64           `json:"cpu_usec,omitempty" jsonschema:"The processor time that the task has used since it started, in microseconds, as the kernel counts it for the task alone, without the tasks below it. Two reads of it make a rate. Present while the task is running, when the host gives it; absent otherwise, with no error."`
	Args          []string          `json:"args,omitempty" jsonschema:"The args that the task's Run or Spawn gave. Only Show gives it. Absent when the start gave none, and for a task that an earlier version of the system recorded."`
	Env           map[string]string `json:"env,omitempty" jsonschema:"The env that the task's Run or Spawn gave, without the realm's. Only Show gives it, as the start gave it: a TRACEPARENT here is the maker's value, and the task's own has the span of its life as parent. Absent when the start gave none, and for a task that an earlier version of the system recorded."`
	Workdir       string            `json:"workdir,omitempty" jsonschema:"The workdir that the task's Run or Spawn gave, and not the realm's. Only Show gives it. Absent when the start gave none, and for a task that an earlier version of the system recorded."`
	Serve         []string          `json:"serve,omitempty" jsonschema:"The names that the task's Run or Spawn gave to serve. Only Show gives it, also for a task that ended and serves them no more. Absent when the start gave none, as for a task of a daemon."`
	Local         bool              `json:"local,omitempty" jsonschema:"true when the names of serve are local: the system made no bind of them. Only Show gives it. Absent otherwise."`
	Tethers       []tetherEntry     `json:"tethers,omitempty" jsonschema:"Each tether that the task started with, sorted by name. The realm can hold other tethers by now. Only Show gives it. Absent for a task with no tether, and for a task that an earlier version of the system recorded."`
}

type taskListOutput struct {
	Tasks   []taskOutput   `json:"tasks" jsonschema:"The tasks as a tree: each task, then the tasks below it, each with below. A task that a daemon started has the daemon's id in below. It is empty when there are none."`
	Daemons []daemonOutput `json:"daemons,omitempty" jsonschema:"The daemons that the caller reads, in the same realms as the tasks. Absent when there are none."`
}

type stopOutput struct {
	Done bool `json:"done" jsonschema:"true when the system confirms that the task and every task below it have ended, and false when it cannot confirm that all have ended."`
}

// realmService returns RealmService bound to the calling realm: self, served
// by realm. self is nil for the host.
func (l *Linker) realmService(self *child, realm *Realm) service.Service {
	return service.Service{
		Name:        RealmService,
		Protocol:    RealmProtocol,
		Description: "Makes realms, says what they hold, changes them and removes them. A realm is a closed set of services, images, networks, devices, volumes, attributes and limits: through its socket it reaches exactly the services that were bound into it, and nothing else. A realm holds each service by a bind: a path of the realm, bound to a path of its source with everything below it. The source is the host for a realm that the host makes, the caller's realm for a realm that a task makes, and PARENT for a realm PARENT/NAME. A realm that a task makes belongs to the realm that the task is in, and it stays when the task ends. A realm holds images, words that its tasks give to Run and Spawn, which run no other image. The root holds words that lead to images of the host, and each realm takes an image by a word held by its immediate parent, whether the host or a task makes it. A realm holds networks in the same way: words that lead to networks of the host. A realm below holds one only when its maker lends it. A task has a network when its start gives the word, and any task of the realm may. Its traffic does not pass through the realm's socket, and no call or log of the system shows it. A realm holds devices in the same way: words that lead to devices of the host. A task has the devices whose words its start gives. No limit of a realm bounds the memory of a device or its time. A realm holds tethers, each a path with a text of one or more rules. The root states each text, and each realm below takes tethers by paths of the realm above, whole or by a prefix, and can rename them. A task of the realm whose start gives no network has the realm's tethers: it reaches what they lead to, and nothing else. A task whose start gives a network has that network, and not the tethers. A task has the tethers that the realm held at its start. A realm that holds /sys/realm may hold /sys/volume too, with which its tasks make the volumes that the realm owns and lend them to the realms that they make. The realm's maker makes a volume that the realm owns with its own /sys/volume and realm, whether or not the realm holds /sys/volume. A realm has no process of its own: tasks run in it, with /sys/task, and each task holds the realm's names under the same names. The caller sees and acts on only the realms that the caller made: on the host, the realms that the host made; inside a realm, the realms below the caller's realm, whichever of its tasks made them. Show and Bind with no realm act on the caller's own realm, or for the host on the root, and such a Bind adds inward names, or with exact or unbind takes them away. On the host, it gives the root its words of images, networks and devices, and its tethers, too. Any other realm answers not_found, exactly as one that does not exist. A realm stays until it is removed, or until the realm that it is below goes.",
		Endpoints: []service.Endpoint{
			{
				Name:        "New",
				Description: "Makes a realm and answers as Show does. Once the realm is made, the call answers with no error, and a protocol or a task that cannot be read then is not in the answer. The realm reaches only the services named by its bindings, and starts with no tasks. Each bind of tethers gives the tethers at its source or below it. A prefix also gives what is added below it later. Errors: invalid_argument for malformed input, including a repeated name in bind or a NUL byte in an environment value, a word of images, of networks or of devices that is no label, more than 64 images, more than 16 networks, more than 16 devices, a memory_max above 1 PiB, a cpu_max above 1000000, a source of an image, a network or a device that is no word, a part of a volume whose path is of no form that SOURCE/PATH takes, more than 7 parts of volumes, a key or a value of attrs that the system does not know, a local path of bind whose way lands on a bind, where no daemon, task or realm of the name is, a right side of bind below a service of the system, and a left side of bind that is below another left side that leads to a server or goes on below one, a side of tethers that is no path, and more than 64 rules of tethers; already_exists when the caller has a realm of that name; not_found when bind gives a right side that the source holds none of, when attrs gives an attribute that the source does not hold with that value, when a volume has a source that the source does not give, when an image, a network or a device has a source word that the realm above does not hold, when a bind of tethers gives no path, and when PARENT is no realm that the caller made; unavailable when the host's cap on live realms and tasks, or on starts in flight, is reached, when the bound live_max of a realm above the new one is reached, and when a realm above, or the root, changed during the call, and nothing is made; internal when the realm cannot be recorded.",
				Examples: []service.Example{{
					Input:  `{"name":"daftpunk","bind":{"/anthropic":"/team.anthropic","/sys/task":"/sys/task"},"images":{"client":"client","tools":"tools"}}`,
					Output: `{"id":"h2n6c4vr","name":"daftpunk","services":[{"name":"/anthropic","protocol":"anthropic.com/messages/v1","to":"/team.anthropic","given":"/team.anthropic"},{"name":"/sys/task","protocol":"sealab.olix0r.net/task/v1","to":"/sys/task","given":"/sys/task"}],"memory_max":2147483648,"processes_max":512,"images":[{"image":"client","source":"localhost/client:dev","given":"client"},{"image":"tools","source":"localhost/tools:dev","given":"tools"}]}`,
				}, {
					Input:  `{"name":"daftpunk/helper","bind":["/anthropic"],"memory_max":536870912}`,
					Output: `{"id":"k3v9x2ma","name":"daftpunk/helper","services":[{"name":"/anthropic","protocol":"anthropic.com/messages/v1","to":"/team.anthropic"}],"memory_max":536870912}`,
				}},
				Call: service.Typed(func(ctx context.Context, in newInput) (realmOutput, error) {
					return l.newRealm(ctx, self, realm, in)
				}),
			},
			{
				Name:        "List",
				Description: "Lists the realms that the caller made, at any depth, each with the services, the networks and the devices that it holds and the number of its tasks that run and that ended, and with tethered when it holds a tether now. The input is empty, or has usage.",
				Examples: []service.Example{{
					Input:  `{}`,
					Output: `{"realms":[{"id":"h2n6c4vr","name":"daftpunk","services":[{"name":"/anthropic","to":"/team.anthropic"}],"tasks_running":1,"tasks_ended":2},{"id":"k3v9x2ma","name":"daftpunk/helper","services":[{"name":"/anthropic","to":"/team.anthropic"}],"tasks_running":0,"tasks_ended":0}]}`,
				}},
				Call: service.Typed(func(ctx context.Context, in listInput) (realmListOutput, error) {
					return l.listRealms(ctx, self, in.Usage)
				}),
			},
			{
				Name:        "Show",
				Description: "Shows one realm that the caller made: each service that it holds, with its protocol, the caller's name that it leads to, its limits, its volumes, its images, its networks, its devices, its tethers, its environment, its working directory, its attributes, its tasks as a tree, and the realms below it. Without realm, it shows the caller's realm: its name, the id of the caller's task, the services that the caller holds with their protocols and the source of each inward name, its attributes, its volumes, the volumes that it owns, its images, its networks, its devices, its tethers, and the limits that bind the caller. On the host without realm, it shows the root: its images, its networks and its devices with their sources, its tethers, its services, its attributes, and the volumes that the host offers. With realm and usage, it also gives the realm's memory_bytes and cpu_usec. Of a realm directly below the caller's realm, it gives in the member given of each entry of services, images, networks, devices, tethers and volumes what the maker of the realm gave for it, in a form that New and Bind take again; for the host, the caller's realm is the root. A served name and an inward name of the realm have no given, and neither has an image, a network or a device whose record holds no word that New takes, a realm more than one level below the caller's realm, or Show with no realm. given grants nothing. Errors: not_found when the caller made no realm of that name or id; unavailable when the realm is answering other requests for descriptions, and, on the host without realm, when the host's services cannot be listed: the message says why.",
				Examples: []service.Example{{
					Input:  `{"realm":"daftpunk"}`,
					Output: `{"id":"h2n6c4vr","name":"daftpunk","services":[{"name":"/anthropic","protocol":"anthropic.com/messages/v1","to":"/team.anthropic","given":"/team.anthropic"}],"memory_max":2147483648,"processes_max":512,"tasks":[{"id":"p07dq4ze","label":"build","realm":"daftpunk","image":"localhost/tools:dev","word":"tools","state":"running","started_at":"2026-12-12T09:14:05Z","output_kept":412,"output_dropped":0}],"images":[{"image":"client","source":"localhost/client:dev","given":"client"},{"image":"tools","source":"localhost/tools:dev","given":"tools"}]}`,
				}, {
					Input:  `{}`,
					Output: `{"name":"daftpunk","task":"p07dq4ze","services":[{"name":"/anthropic","protocol":"anthropic.com/messages/v1"},{"name":"/sys/realm","protocol":"sealab.olix0r.net/realm/v1"}],"memory_max":2147483648,"processes_max":512,"images":[{"image":"client","source":"localhost/client:dev"},{"image":"tools","source":"localhost/tools:dev"}]}`,
				}},
				Call: service.Typed(func(ctx context.Context, in showInput) (realmOutput, error) {
					return l.showRealm(ctx, self, realm, in.Realm, in.Usage)
				}),
			},
			{
				Name:        "Explain",
				Description: "Explains a path of the caller's realm, or of a realm that the caller made: each bind that the path takes, and what the path leads to. It goes as far as the caller's own names go: it stops at a bind that leads above the caller, and names no realm above it. It reads names and changes nothing. For a bind that goes on below a server, it asks the server for the description of the right side, and says in reason when it gives none.",
				Examples: []service.Example{{
					Input:  `{"realm":"daftpunk","path":"/anthropic"}`,
					Output: `{"steps":[{"realm":"daftpunk","from":"/anthropic","to":"/team.anthropic","path":"/team.anthropic"}],"end":"server","name":"team.anthropic"}`,
				}, {
					Input:  `{"path":"./daftpunk"}`,
					Output: `{"steps":[],"end":"set"}`,
				}},
				Call: service.Typed(func(ctx context.Context, in explainInput) (explainOutput, error) {
					out, below, err := l.explain(self, in)
					if below.target != "" && !realm.describes(ctx, below.right, below.target) {
						out.Reason = below.right + " goes on below a server that gives no description of that path"
					}
					return out, err
				}),
			},
			{
				Name:        "Bind",
				Description: "Changes a realm that the caller made, and answers as Show does. Without realm, it acts on the caller's own realm, or for the host on the root, and takes only bind, each in the form /PATH=./REALM/.../NAME2, and exact, and on the host images, networks, devices and tethers too, or unbind alone. REALM/.../NAME2 is a path of at most 15 realms: the first REALM is a realm directly below the caller's realm, each next one is directly below the one before, and NAME2 is a name that a daemon or a task of the last realm serves now, or a realm, which is a set. A local path reads no bind: a right side whose way lands on a bind, where no daemon, task or realm of the name is, is refused with invalid_argument, and the message names the bind. Such a Bind adds inward names, and answers as Show does without realm. With exact, each inward name that the call does not give goes, and a name that the call gives as the realm holds it stays, whether or not a daemon or a task serves it now. A task's inward name that a realm directly below holds does not go; a name of the root goes, and a realm that holds it reaches the host's service of that name when there is one. A name that the root binds is lent as a service of the host is, and it holds when the host has a service of that name later. A name that the realm below holds from above is no source. A call goes down the path one realm at each step, and the path can go on below NAME2 when a daemon or a task serves it. On the host, such a Bind gives the root words, each with an image, a network or a device of the host as its source, and the realms directly below the root take those words. With exact, each word of the root that the call does not give goes, of every kind: a call that gives only bind and exact takes each word away. A word that a realm below holds does not go, and the call is refused. A word of the root is added at any time. Such a Bind also gives the root its tethers, each path with the text of one tether. With exact, each path that the call does not give goes. A removal after which a bind of a realm below gives no path is refused, and the message names that realm. A tether is added at any time, and each realm that takes a prefix above it gains it. A rule that is added to a tether is a change of it. A text with other white space and the same rules in the same order is no change. Without unbind, a changed text, or a path that goes, is refused while a task runs or starts in a realm, at any depth, that holds it. A word that leads to a new source gives it to each realm that holds the word, and such a call is refused while a task runs in a realm, at any depth, that holds what the word leads to through it. Once the change is recorded, the call answers with no error, and a protocol or a task that cannot be read then is not in the answer, nor, without realm, the names or the volumes that cannot be listed then. With unbind, the call takes away what unbind names, and nothing else, and stands alone but for realm. Its members bind, images, networks, devices and tethers are lists of keys: a left side of a bind, or a word, and on the host without realm a path of a tether of the root. It takes all or nothing. A key that the realm does not hold, or has only through a shorter bind, gets not_found, and the message names it. A name that a daemon or a task serves is no key, and an inward name of a named realm goes only when it serves nothing. A word is refused while a daemon in any state, or a task that runs or starts, names it. A tether is refused while a task that runs or starts has it, and the answer names in unbound each daemon whose next task has fewer tethers, or a tether with another text. A bind of a named realm is refused while something runs that reaches it. A realm below that would lose what it holds refuses the call, and the message says what to unbind there first; but a name of the root goes also while a realm holds it. A held realm, daemon or task below does not follow a change, so a call is refused with invalid_argument when it takes away a volume, a word, a tether, a bind or an attribute that a held realm takes, a word that a held daemon, or a held task that has not ended, names, or a tether that a held task that has not ended started with, while the task's realm gives the path with the text that the task started with; but a name of the root goes then too, and a record that does not parse or that holds the intent to remove refuses no call. A call that changes the text of a tether of a held task, and takes no tether away, is taken. A longer bind that goes can uncover a shorter one: unbound.uncovered says where each such path leads. It asks nothing of sealab-tether. Bind takes the members of New that say what a realm holds and how its tasks run: bind, attrs, images, networks, devices, tethers, volumes, env, workdir and the four limits, each in the form of New. A right side of bind may also be ./REALM/.../NAME2, a path from the realm that the call changes: it makes an inward name of that realm, as a task of the realm makes one without realm. For a left side that the maker bound to a local path, it stays a path of the maker. Without exact, each member sets what it names: a name, an attribute, an image word, a network word, a device word, a path of a tether, a volume (by its NAME) and a variable (by its key) are bound to what the call gives, whether the realm held it or not, and a working directory or a limit that the call gives replaces the old one. A call without exact and without unbind takes nothing away, but for a tether that a longer bind takes from a shorter one, and a limit cannot be cleared. With exact, the realm becomes what New would make with the same members, with the defaults of New, and what the call does not name goes, but for an inward name whose path leads to a name that its last realm serves or to a realm, or that a realm directly below holds. A call with exact may give an inward name another target. Its id, name, place, owned volumes, realms below and task records stay. A call that only adds names, attributes, images, networks, devices and tethers that the realm does not hold is taken at any time, but for a name that is above or below another left side of the realm, and so is one that gives a bind another source by which its path ends at the same server, or the same set, of the same realm, one that gives a word another source that leads to the same thing of the host, or a path of a tether another source with the same text. A prefix of the tethers gives each realm below what a Bind adds below it. A call that adds a name above or below another left side of the realm is refused while a task runs or starts in the realm or in a realm below that reaches the path. A daemon that waits has no task, and does not refuse such a call. A task that runs in the realm reaches a new name at its next call, and so does each task that such a task ran. A change of live_max is taken at any time, waits for no task and stops nothing. A Bind that adds an image word, a network word or a device word gives it to each task of the realm for its next Run or Spawn. After Bind, the realm may hold at most 64 image words. It may hold at most 16 network words and at most 16 device words. After Bind, the realm's tethers may hold at most 64 rules. Any other change without unbind is taken only when no task in the realm or in a realm below it runs or starts, and every task that starts after it holds the new realm. A realm below follows: each of its names, images, networks, devices and volumes, and its tethers, is resolved again through the realm above, and each of its attributes is checked against it. A realm below that is being made follows too. A change that leaves a realm below with a name, an image, a network, a device or a volume that leads nowhere, with a bind of its tethers that gives no path or with more than 64 rules of tethers, or with an attribute that the realm above it does not hold, is refused, and nothing changes. So is a change that gives a realm below the volume service and not the realm service. A call that changes nothing is no error. Errors with unbind: invalid_argument for another member beside it, for an unbind that names nothing or has a malformed key, for a name that is served, for an inward name that serves, without realm for an inward name with the empty target, when something uses what goes, when a realm below would lose what it holds, when the call gives the realm or a realm below it the volume service and not the realm service, and when a realm would hold more than 64 rules of tethers; not_found for a key that the realm does not hold. Errors: invalid_argument if a member is malformed, for a key or a value of attrs that the system does not know, if the call gives no member and no exact, for a local path that lands on a bind, for a right side below a service of the system, for a left side that is below another left side that leads to a server or goes on below one, if the merged result breaks a limit of New, for a side of tethers that is no path, if the call gives a memory_max above 1 PiB or a cpu_max above 1000000, when a task runs in the realm or below it and the call does more than add names, attributes, images, networks, devices and tethers, give a bind another source by which its path ends at the same server, or the same set, of the same realm, lead a word to the same thing of the host or a path of a tether to the same text, or change live_max, when the call adds a name above or below another left side of the realm while a task runs or starts in the realm or in a realm below that reaches the path, when the call gives a realm below the volume service and not the realm service, and when a realm below would lose what it holds; already_exists when the call gives a volume under a name that the realm owns, or binds a name that the realm holds as an inward name or as a name that one of its daemons or tasks serves, or a name above or below one of these; not_found when the caller made no realm of that name or id, when bind gives a right side that the source holds none of, or a ./REALM/.../NAME2 that is not there, when attrs gives an attribute that the source does not hold with that value, when an image, a network or a device has a source word that the realm above does not hold, when a bind of tethers gives no path, and when a volume has a source that the realm above does not hold or own; unavailable when the call changes memory_max, processes_max or cpu_max while another Bind of the realm sets these limits, or when one of them changed while the call's limits were set, and nothing changed; internal when the change cannot be recorded, and nothing changed. Without realm: invalid_argument for each member but bind, exact and unbind, and on the host images, networks, devices and tethers, for a bind that is no /PATH=./REALM/.../NAME2, for a local path that lands on a bind, for a left side that is below a path that leads to a server, for a bind that makes a server of a set above a path that a realm below holds, in a realm, for an exact that would take away a name that a realm below holds, or that moves a bind or takes one away so that a path that a realm at any depth below holds leads to no server and no set, where it led to one before, when the realm, or the root with the names of the host's services, would hold more than 128 names, for a word of the root with a source that is none of the host's, for more than 64 images, 16 networks or 16 devices, for a word that a realm below holds and that would go, for a tether of the root whose path is no path or has a path below it, for a text of a tether with no rule or an empty one, for a rule of another form or one that sealab-tether refuses, for more than 64 rules of tethers of the root, for a removal that leaves a bind of a realm below with no path, for an addition that gives a realm below more than 64 rules of tethers, and when a task runs that the change of a word or of a tether reaches; already_exists for a name that the realm holds in any kind, for one above or below a left side of the realm or of the same call, or for one that a service of the host has; unavailable on the host when the host's services cannot be listed, when a call adds or changes a tether on a host with no sealab-tether, and when another call changed the root's tethers meanwhile; not_found for a caller that no path leads to /sys/realm for, when a realm of a path is not there, and when the last realm of a path serves no name NAME2 and has no realm NAME2 below it.",
				Examples: []service.Example{{
					Input:  `{"realm":"daftpunk","bind":{"/search":"/team.search"}}`,
					Output: `{"id":"h2n6c4vr","name":"daftpunk","services":[{"name":"/anthropic","protocol":"anthropic.com/messages/v1","to":"/team.anthropic","given":"/team.anthropic"},{"name":"/search","to":"/team.search","given":"/team.search"}],"memory_max":2147483648,"processes_max":512,"images":[{"image":"client","source":"localhost/client:dev","given":"client"},{"image":"tools","source":"localhost/tools:dev","given":"tools"}]}`,
				}, {
					Input:  `{"realm":"daftpunk","unbind":{"images":["tools"]}}`,
					Output: `{"id":"h2n6c4vr","name":"daftpunk","services":[{"name":"/anthropic","protocol":"anthropic.com/messages/v1","to":"/team.anthropic","given":"/team.anthropic"}],"memory_max":2147483648,"processes_max":512,"images":[{"image":"client","source":"localhost/client:dev","given":"client"}]}`,
				}},
				Call: service.Typed(func(ctx context.Context, in bindInput) (realmOutput, error) {
					return l.bind(ctx, self, realm, in)
				}),
			},
			{
				Name:        "Remove",
				Description: "Removes a realm that the caller made: it stops every task that runs in it and in every realm below it, waits for them, and removes the realms with every ended task and what it printed. Its name is free at once. It asks nothing, and its answer counts what it stopped and removed. When the stops do not land in time, done is false: the removal goes on, and nothing of it can be named again. Errors: not_found when the caller made no realm of that name or id; internal when the removal cannot be recorded, and nothing changed.",
				Examples: []service.Example{{
					Input:  `{"realm":"daftpunk"}`,
					Output: `{"tasks_stopped":1,"tasks_removed":2,"realms":2,"done":true}`,
				}},
				Call: service.Typed(func(ctx context.Context, in realmInput) (removeOutput, error) {
					return l.removeRealm(ctx, self, in.Realm)
				}),
			},
		},
	}
}

// taskService returns TaskService bound to the calling realm: self, served by
// realm. self is nil for the host.
func (l *Linker) taskService(self *child, realm *Realm) service.Service {
	socket := realmMount + "/" + socketName
	return service.Service{
		Name:        TaskService,
		Protocol:    TaskProtocol,
		Attach:      l.controls != "",
		Description: fmt.Sprintf("Runs tasks in realms and reads them. A task is a program in a container with a read-only root and /tmp to write in. Its start gives it its network. A start that gives a word of its realm's networks starts the task on that network. A start that gives none gives the task the realm's tethers: it reaches what they lead to, and nothing else; in a realm with no tether, such a task has no network. The word states what the task is for, and is no wall inside the realm: another task of the realm may give it. It has the devices whose words its start gives. A task whose only device is /dev/kvm has a read-only root too. The root of a task with another device is not read-only: what the task writes there is on the host's disk, no limit counts it, and it goes with the task. A task holds what its realm holds, under the same names, and sees its realm's socket at %[1]s. A task runs in a realm that the caller made, and belongs to it: it holds its names, and it does not end when the caller ends. A task of Run ends with its call. With no realm named, a task runs in the caller's realm, below the caller: it holds the caller's names, and it ends when the caller ends. The host names a realm always. A task is starting, running, exited, failed or stopped. A task that ended stays, with its state, its exit status and what it printed, until a Remove of it, of a task above it or of its realm, or until a bound drops it: a realm holds at most %[2]d ended tasks that ran directly in it, a task at most %[2]d that it ran with no realm named, and the host at most %[3]d in all. The one that ended first goes when one more ends. The caller can read the tasks it ran with no realm named, the tasks in realms it made, and the tasks below them. A calling task can also read itself by id. Any other task answers not_found, exactly as one that does not exist. Inside a realm, the realms that the caller made are the realms below the caller's realm, and reading them needs /sys/realm too: two tasks directly in one realm see neither each other nor each other's tasks. The caller stops and removes the tasks that the caller ran with no realm named, and the tasks that were run in a realm that the caller made.", socket, maxEndedInRealm, l.maxEnded),
		Endpoints: []service.Endpoint{
			{
				Name:        "Run",
				Description: fmt.Sprintf("Starts a task, sends it the call's body as its standard input, and answers with frames of its standard output and standard error, and at the end its status. The call is HTTP/2, by prior knowledge: its body and its answer overlap. A call that the system forwards to a server comes on HTTP/1.1 with the header Sealab-Duplex, and that call is taken too. When the description of this service has the member attach, a caller can ask for its connection in place of that: a call on HTTP/1.1 with the header Sealab-Attach: frames, whose body is the object and a newline alone, with its Content-Length. When the task starts, the answer is 101 with Upgrade: sealab-frames and the header %[1]s. After the head, the connection carries frames both ways, and the caller can send its frames before it reads the 101: the caller sends frames of kind 5, input, bytes for the task's standard input, and an empty one ends it, and it receives the frames of the answer that are stated below. The status of this road states state and exit_code, and no other member, for a task that ran; it comes from the task's sealab-tether, so it can come before List and Wait hold the end. The bytes pass no part of the system: a restart of the system does not end the task, and the end of the connection is the caller's leave. This road has no alive frame, and no stillness cuts it. Any other call on HTTP/1.1 gets invalid_argument, before the body is read, and the message names Spawn. The body is the object that Spawn takes on its first line, up to the first newline or the end of the body, and then the task's standard input, with no bound. The end of the body is the end of the input, and a body that breaks stops the task. The task is a task as any other: Spawn's errors apply, List and Show give it, and the bounds on ended tasks count it. When the task cannot start, the answer is the error that Spawn gives, as JSON, with its status and with no header %[1]s. When the task starts, the answer has status 200, Content-Type application/octet-stream and the header %[1]s, whose value is the task's id, and it begins at once, before the task writes a byte. Its body is frames. A frame is one byte for the kind, four bytes for the length of the payload with the high byte first, and the payload, at most 1048576 bytes. The kinds are 0, alive, with no payload, which says that the call lives and counts for the stillness below; 1, output, bytes that the task wrote to standard output; 2, log, bytes that the task wrote to standard error; 3, status, the task as Wait gives it, as JSON; and 4, error, an error in the form of the contract, as JSON. All frames have one order: a caller that does not read the log holds the output back. An output frame or a log frame with no payload ends that stream. The last frame of a whole answer is the status, or an error. The status frame holds the task's id, state and exit status, and a task that failed or was stopped ends in a status: no error code stands for a task that failed. An error frame says that a service failed, and not what the task did. An answer that ends with neither is cut, with no last chunk, and a cut says only that the call broke. The output is kept as for a task of Spawn, so Show, Wait, Output and the status frame give it; the log goes to its file too, as for any task, so Output of stream stderr gives its end. The task ends with its call: when the call ends before the task has, as when the caller goes, a write fails, or the answer is cut, the task gets SIGTERM, and no write of it fails, and it is stopped; a task that runs for a caller that asked for its connection gets that SIGTERM from its sealab-tether, and ends as exited or failed, and not as stopped. A task that closes both its streams and runs on holds its call until it ends. A task whose processes have ended is running until the caller has taken its last bytes, and a stop can cut the bytes that a slow caller has not taken. A task that cannot start, as for a command that is not there or a network that does not start, has its reason in its log. When the runtime wrote words, the answer gives those words as log frames before the status. When the log stream ended with no byte, the answer gives the status alone, and Output of stream stderr gives the reason. Else the answer gives the end of the log as log frames before the status. A call on which no byte moves for 15 minutes is cut, so a caller whose own call has a shorter limit than the task's time uses Spawn, and then Wait. An alive frame comes when the task wrote nothing for one minute, so a quiet task whose caller reads the answer is not cut.", TaskHeader),
				Call:        service.Switching(l.run(self)),
			},
			{
				Name:        "Spawn",
				Description: "Starts a task and returns its id. The task is starting from the moment that the call accepts it; the call does not wait for it to run or to end: Wait does. It can write only below /tmp, /var/tmp and /dev/shm, whose bytes count against its realm's memory limit, and in each volume of its realm that is not read-only, and, when it runs as root, in /run and /dev. A task with a device other than /dev/kvm also writes on its root, wherever its user may. A task with a network or with tethers has the certificate authorities of its host at /run/sealab-certs/ca-certificates.crt, on a host that gives them. With serve, each name is a name of the realm from the accept of the start until the task has ended or a stop of it is accepted, and the task binds a socket for each at /run/sealab/serve/NAME.sock, which the system calls. Errors: invalid_argument for malformed input, a serve with no realm named, a name in serve that is neither a label nor a service name, has more than 84 bytes, is read as a path of the system, such as sealab.task, or appears twice, more names in the realm than it may hold, a label reserved as an id, a workdir in a volume that is no directory there, a part of a volume that is no directory there, an image with a link on the path of a mount of the task or of its working directory, or of no layer, or with a WORKDIR that is no absolute, clean path of at most 1024 bytes without a control character, or one below /run/sealab or a read-only volume that is no directory there, while the task and its realm give no workdir, or with a WORKDIR below /run/sealab-certs while the task has the certificates of its host and it and its realm give no workdir, on a host that mounts the image sealab, an image that the host does not have, an image that names no command while the call gives no args, an image that runs as root with a malformed label devcontainer.metadata, or a WORKDIR of the image below /run/sealab-bin while the task and its realm give no workdir, an image, a network or a device that is no word, or a device given twice; for a nonempty image string outside the word syntax, the message lists the realm's images; already_exists when another task directly below that parent has the label, or the realm holds a name in serve already; not_found when the caller made no realm of that name or id, and when the realm does not hold a word that image, network or devices gives; unavailable when the realm is being removed, when a Bind changes a network or a device of the call before the task starts, when the host's cap on live realms and tasks or on starts in flight is reached, when the bound live_max of a realm that the task would be in or below is reached, and when the task would have the realm's tethers and the host has no sealab-tether, which makes a task's network from them, and on a host that mounts the image sealab, when the system cannot read the config of the image; internal when the task cannot be recorded.",
				Examples: []service.Example{{
					Input:  `{"realm":"daftpunk","label":"build","image":"tools","args":["make","test"]}`,
					Output: `{"id":"p07dq4ze"}`,
				}, {
					Input:  `{"image":"client","args":["curl","-sS","--unix-socket","` + socket + `","http://sealab/"]}`,
					Output: `{"id":"t5n1b8wq"}`,
				}},
				Call: service.Typed(func(ctx context.Context, in runInput) (spawnOutput, error) {
					return l.spawn(ctx, self, in)
				}),
			},
			{
				Name:        "List",
				Description: "Lists tasks as a tree: each task, then the tasks below it, which name it in below. With realm, List returns the readable tasks in that realm and below it. Without realm, List returns every readable task except the caller itself. A task that started with a tether has tethered, and so does a daemon whose start names no network while its realm holds one. A task that holds /sys/task can read itself by its id with Show, and its own List omits it. Errors: not_found when the caller made no realm of that name or id; unavailable when the tasks cannot be read now.",
				Examples: []service.Example{{
					Input:  `{"realm":"daftpunk"}`,
					Output: `{"tasks":[{"id":"p07dq4ze","label":"build","realm":"daftpunk","image":"localhost/tools:dev","word":"tools","state":"running","started_at":"2026-12-12T09:14:05Z","output_kept":2048,"output_dropped":0},{"id":"t5n1b8wq","below":"p07dq4ze","realm":"daftpunk","image":"localhost/client:dev","word":"client","state":"exited","exit_code":0,"reason":"self","started_at":"2026-12-12T09:14:09Z","ended_at":"2026-12-12T09:14:11Z","output_kept":13,"output_dropped":0}]}`,
				}},
				Call: service.Typed(func(ctx context.Context, in taskListInput) (taskListOutput, error) {
					return l.listTasks(ctx, self, in.Realm, in.Usage)
				}),
			},
			{
				Name:        "Show",
				Description: "Shows one task: its realm, its image, its network, its devices, its state, its exit status and why it ended, when it started, and when it ended; the args, env, workdir, serve and local as the start gave them, and the tethers that the task started with, which List and Wait do not give. A task that holds /sys/task can read itself by its id with Show, and its own List omits it. Errors: not_found when the caller can see no task of that id or label.",
				Examples: []service.Example{{
					Input:  `{"realm":"daftpunk","task":"build"}`,
					Output: `{"id":"p07dq4ze","label":"build","realm":"daftpunk","image":"localhost/tools:dev","word":"tools","state":"failed","exit_code":2,"reason":"self","started_at":"2026-12-12T09:14:05Z","ended_at":"2026-12-12T09:15:40Z","output_kept":412,"output_dropped":0}`,
				}},
				Call: service.Typed(func(ctx context.Context, in taskShowInput) (taskOutput, error) {
					return l.showTask(ctx, self, in.Task, in.Realm, in.Usage)
				}),
			},
			{
				Name:        "Wait",
				Description: "Waits until a task has ended, for at most timeout_seconds, and answers as Show does, except that the answer has no args, env, workdir, serve, local or tethers. A state of starting or running in the answer says that the time passed first: call again. A client's own timeout must be longer than timeout_seconds. Errors: invalid_argument for a timeout_seconds out of its range; not_found when the caller can see no task of that id or label.",
				Examples: []service.Example{{
					Input:  `{"task":"p07dq4ze","timeout_seconds":60}`,
					Output: `{"id":"p07dq4ze","label":"build","realm":"daftpunk","image":"localhost/tools:dev","word":"tools","state":"exited","exit_code":0,"reason":"self","started_at":"2026-12-12T09:14:05Z","ended_at":"2026-12-12T09:15:40Z","output_kept":412,"output_dropped":0}`,
				}},
				Call: service.Typed(func(ctx context.Context, in waitInput) (taskOutput, error) {
					return l.waitTask(ctx, self, in)
				}),
			},
			{
				Name: "Output",
				Description: fmt.Sprintf("Returns what a task printed on one of its two streams, standard output or standard error, in the order of the writes, or the facts of its tethers. The body is one JSON object: task, required, the task's id or label; realm, the realm in which a label is read; stream, stdout, stderr or tether, stdout when absent; from, a count of bytes from the start of stdout, 0 when absent, and it must be 0 for stderr and tether; lines, a count of lines of stderr or of tether, 0 when absent, that bounds the end of the log to that many last lines when it is above 0, and it must be 0 for stdout; and follow, a boolean that is false when absent. When realm holds a realm name or id, a label names a task that was run with that realm named, and with an id, the task must have been run with that realm named, or a daemon of that realm must have started it. An empty string or null has the same effect as omitting realm. The answer is not JSON: on success the answer has status 200 and Content-Type application/octet-stream. Of stdout, its body contains the kept bytes at or after from, exactly as the task printed them. An answer holds at most %[1]d bytes by default. Of stdout the first bytes are kept, and the bytes after them are dropped and counted; Show, Wait and List give the counts output_kept and output_dropped. The log is what the task wrote to stderr, as it wrote it, and the host holds the last %[5]d bytes of it. It also holds what podman says when it cannot start the task, and what sealab-tether says. Of stderr the answer is the end of the log: its last bytes, at most as many as the bound. When bytes of the log lie before them, the answer starts at the first line that begins among them, and a line longer than all of them shows its end. For stdout, the header %[2]s gives the number of bytes of the stream before the first byte of the answer; an answer of stderr has no such header. With follow false, the answer has a Content-Length and holds what the task printed up to the call. With follow true, it is a stream with no Content-Length: the kept bytes, then each byte that the task prints after and that is kept, as it comes, until the task ends. For stderr, the end of the log, then each byte that the log gains, until the task has ended; a follow that falls behind what the host holds of the log jumps to the first byte that it holds. A stream can be cut, as when no byte moves for the call's stillness, and a cut does not stop the task. After a cut of stdout, call again with from at the header %[2]s of the last answer plus the bytes of its body that the caller has. After a cut of stderr, call again with no from: the answer holds the end of the log again. The stream tether is not one that the task writes: it holds the facts of the task's tethers, one line for each opening and each refusal, which say what the task reached. It is read as stderr is, with the end of the log, follow and lines, by the same callers. It is empty for a task that had no tether. For example: curl --unix-socket %[3]s -d '{\"task\":\"p07dq4ze\",\"follow\":true}' http://sealab/%[4]s/Output. Errors, each a JSON object with a code and a message: invalid_argument when the body is not that object, the stream is not stdout, stderr or tether, from is beyond the size of stdout, from is above 0 for stderr or tether, or lines is below 0 or above 0 for stdout; not_found when the caller can see no task of that id or label; internal when the output cannot be read.",
					runner.DefaultOutputLimit, runner.OutputDroppedHeader, socket, TaskService, runner.LogKeep),
				Call: service.Stream(l.output(self)),
			},
			{
				Name:        "Stop",
				Description: "Ends a task and the tasks that it ran with no realm named, and waits for the ends. The realms that it made, and the tasks that it ran in a realm, stay. The task stays, as stopped, with what it printed; a task that had ended stays with its own end. When the ends do not land in time, done is false: the stop is accepted and goes on, and Wait tells when the task has ended. Errors: not_found when no task of that id or label is one that the caller may stop; internal when the stop cannot be recorded, and nothing changed.",
				Examples: []service.Example{{
					Input:  `{"realm":"daftpunk","task":"build"}`,
					Output: `{"done":true}`,
				}},
				Call: service.Typed(func(ctx context.Context, in taskInput) (stopOutput, error) {
					return l.stopTask(ctx, self, in.Task, in.Realm)
				}),
			},
			{
				Name:        "Remove",
				Description: "Clears a task that ended, with what it printed and the tasks below it. Its label is free again. Errors: invalid_argument when the task is starting or running: stop it first, and wait for the stop to land when Stop answered done false; not_found when no task of that id or label is one that the caller may remove; unavailable when the removal is recorded and has not landed: it goes on; internal when the removal cannot be recorded, and nothing changed.",
				Examples: []service.Example{{
					Input:  `{"task":"p07dq4ze"}`,
					Output: `{}`,
				}},
				Call: service.Typed(func(ctx context.Context, in taskInput) (struct{}, error) {
					return struct{}{}, l.removeTask(ctx, self, in.Task, in.Realm)
				}),
			},
			{
				Name:        "NewDaemon",
				Description: "Makes a daemon: a standing order to run a task in a realm that the caller made. The daemon holds what its realm holds, under the same names. Without cron, it starts a task at once, and each time its task has ended, after a wait: 1 second, which doubles to at most 60 seconds, and is 1 second again after a run of 60 seconds or more. With cron, it starts no task at once, and starts one at each minute that the expression matches, in UTC: a time that comes while a task runs gives one start when that task ends, however many times passed, and the end of a task, a failure included, moves no time and brings no wait; a start that fails, as with an image that is gone, serves no time, and the daemon tries again after the wait. After a restart of the system or a reboot, a daemon with cron that missed a time starts one task at once, and one that missed none waits for its next time. It starts no task while an earlier one may still run. Each start is a task as any other, with its own id, which the daemon has as its parent: Show, Wait, Output and Stop take it, and a task that it runs with no realm named ends with it. A daemon is no service: a realm cannot call it. A daemon with serve gives its realm a name for each name in serve, and each task of the daemon binds a socket for each at /run/sealab/serve/NAME.sock, which the system calls. The system makes the directory of the sockets for each task of the daemon, empty, before the start, and removes it with what the task left there when the task ends, when a stop of it is accepted, or when it is removed. A daemon lasts across a restart of the system and a reboot. Errors: invalid_argument for a name or a workdir or a variable of no form, a cron expression of no form (the message names the field), serve with cron, a name in serve that is neither a label nor a service name, has more than 84 bytes, is read as a path of the system, such as sealab.task, or appears twice, more names in the realm than it may hold, a missing realm or image, and a realm too deep for its tasks; already_exists when the realm has a daemon of that name, or holds a name in serve already: a name that its maker bound, a name that a bind of the realm is below, an inward name that has a target, or a name that another daemon or a task of the realm serves; not_found when the caller made no realm of that name or id, and when the realm does not hold a word that image, network or devices gives; unavailable when the realm is being removed, and when the host's cap on live realms and tasks or on starts in flight is reached, or the bound live_max of a realm that the daemon would be in or below; internal when the daemon cannot be recorded.",
				Examples: []service.Example{{
					Input:  `{"name":"live","realm":"daftpunk","image":"tools","args":["python3","-m","app.live"]}`,
					Output: `{"id":"q4m8d2xk","name":"live","realm":"daftpunk","image":"localhost/tools:dev","word":"tools","args":["python3","-m","app.live"],"state":"waiting","next_at":"2026-12-12T09:14:05Z","starts":0}`,
				}},
				Call: service.Typed(func(ctx context.Context, in daemonNewInput) (daemonOutput, error) {
					return l.newDaemon(ctx, self, in)
				}),
			},
			{
				Name:        "ListDaemons",
				Description: "Lists the daemons that the caller reads, each with its state, the number of its starts and the end of its last run, and with tethered when its start names no network and its realm holds a tether: its next task gets the tethers. With realm, it lists the daemons in that realm and below it. Errors: not_found when the caller made no realm of that name or id; unavailable when the tasks cannot be read now.",
				Examples: []service.Example{{
					Input:  `{"realm":"daftpunk"}`,
					Output: `{"daemons":[{"id":"q4m8d2xk","name":"live","realm":"daftpunk","image":"localhost/tools:dev","word":"tools","state":"running","task":"w2c9s7ne","starts":3,"last_state":"failed","last_exit_code":1,"last_ended_at":"2026-12-12T09:12:40Z"}]}`,
				}},
				Call: service.Typed(func(ctx context.Context, in daemonListInput) (daemonListOutput, error) {
					return l.listDaemons(ctx, self, in.Realm)
				}),
			},
			{
				Name:        "ShowDaemon",
				Description: "Shows one daemon: what it runs, the names that it serves, its state, the id of its task while the task starts or runs, the time of its next start while it waits, the number of its starts and the end of its last run. With usage, it also gives the memory and the processor time of the daemon with all its runs. Errors: not_found when the caller made no realm of that name or id, and no daemon of that name or id is one that the caller reads; unavailable when the tasks cannot be read now.",
				Examples: []service.Example{{
					Input:  `{"daemon":"live","realm":"daftpunk"}`,
					Output: `{"id":"q4m8d2xk","name":"live","realm":"daftpunk","image":"localhost/tools:dev","word":"tools","state":"waiting","next_at":"2026-12-12T09:12:41Z","starts":3,"last_state":"failed","last_exit_code":1,"last_ended_at":"2026-12-12T09:12:40Z"}`,
				}},
				Call: service.Typed(func(ctx context.Context, in daemonShowInput) (daemonOutput, error) {
					return l.showDaemon(ctx, self, in)
				}),
			},
			{
				Name:        "StopDaemon",
				Description: "Stops a daemon: it records the stop, ends the daemon's task, and waits for the end. The stop is final until StartDaemon: the daemon starts no task, also after a restart of the system. The daemon, its ended tasks and what they printed stay. A daemon that waits is stopped as well. When the end does not land in time, done is false: the stop is accepted and goes on. A call that changes nothing is no error. Errors: not_found when the caller made no realm of that name or id, and no daemon of that name or id is one that the caller may stop; internal when the stop cannot be recorded, and nothing changed.",
				Examples: []service.Example{{
					Input:  `{"daemon":"live","realm":"daftpunk"}`,
					Output: `{"done":true}`,
				}},
				Call: service.Typed(func(ctx context.Context, in daemonInput) (daemonStopOutput, error) {
					return l.stopDaemon(ctx, self, in)
				}),
			},
			{
				Name:        "StartDaemon",
				Description: "Ends the stop of a daemon. A daemon with no cron starts its task with no wait, and the answer has the state starting. A daemon with cron starts no task: it waits for its next time, and the answer has it in next_at. With now, a daemon with cron starts its task with no wait too, and then waits for its next time. A call for a daemon that is not stopped changes nothing and is no error. Errors: not_found when the caller made no realm of that name or id, and no daemon of that name or id is one that the caller may start; internal when the start cannot be recorded, and nothing changed.",
				Examples: []service.Example{{
					Input:  `{"daemon":"live","realm":"daftpunk"}`,
					Output: `{"id":"q4m8d2xk","name":"live","realm":"daftpunk","image":"localhost/tools:dev","word":"tools","state":"starting","starts":3}`,
				}},
				Call: service.Typed(func(ctx context.Context, in daemonStartInput) (daemonOutput, error) {
					return l.startDaemon(ctx, self, in)
				}),
			},
			{
				Name:        "RemoveDaemon",
				Description: "Removes a daemon: it stops its task, waits for it, and removes the daemon with its ended tasks and what they printed. Its name is free at once. A name that the daemon served goes with it, but for a name that a realm directly below the daemon's realm holds: that name stays in the realm as a name that nothing serves, and answers unavailable until a daemon or a task serves it again. When the stop does not land in time, done is false: the removal goes on. Errors: not_found when the caller made no realm of that name or id, and no daemon of that name or id is one that the caller may remove; internal when the removal cannot be recorded, and nothing changed.",
				Examples: []service.Example{{
					Input:  `{"daemon":"live","realm":"daftpunk"}`,
					Output: `{"tasks_stopped":1,"tasks_removed":3,"done":true}`,
				}},
				Call: service.Typed(func(ctx context.Context, in daemonInput) (daemonRemoveOutput, error) {
					return l.removeDaemon(ctx, self, in)
				}),
			},
		},
	}
}

// realmNamed returns the realm that caller acts on named by ref: a name, read
// first, or an id. Every other realm answers noRealm. See base.
func (l *Linker) realmNamed(caller *child, ref string) (*child, error) {
	if err := checkRealmRef(ref); err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.realmNamedLocked(caller, ref)
}

func (l *Linker) realmNamedLocked(caller *child, ref string) (*child, error) {
	if l.closed {
		return nil, errStopping
	}
	if parts, err := splitName(ref); err == nil {
		if c := l.byNameLocked(caller, parts); c != nil {
			return c, nil
		}
	}
	if c, ok := l.realms[ref]; ok && inReach(caller, c) {
		return c, nil
	}
	return nil, noRealm(ref)
}

// byNameLocked returns the realm that caller acts on whose name has parts,
// read from the base of caller, or nil. The walk goes down from the base
// through realms alone.
func (l *Linker) byNameLocked(caller *child, parts []string) *child {
	node, ok := base(caller)
	if !ok {
		return nil
	}
	for _, part := range parts {
		var next *child
		for _, d := range l.realms {
			if d.parent == node && d.isRealm() && d.part == part {
				next = d
				break
			}
		}
		if next == nil {
			return nil
		}
		node = next
	}
	return node
}

// taskNamed returns the task that ref names for caller: a label in the realm
// that realm names, or among the tasks that caller ran with no realm named
// when realm is "", read first, or an id. With own, it must be a task that
// caller stops, see mayStop; without, a task that caller reads, see mayRead.
// Every other task answers noTask.
func (l *Linker) taskNamed(caller *child, ref, realm string, own bool) (*child, error) {
	if realm != "" {
		if err := checkRealmRef(realm); err != nil {
			return nil, err
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil, errStopping
	}
	holder := caller
	if realm != "" {
		x, err := l.realmNamedLocked(caller, realm)
		if err != nil {
			return nil, err
		}
		holder = x
	}
	if ref != "" {
		for _, d := range l.realms {
			if d.isTask() && d.parent == holder && d.label == ref {
				return d, nil
			}
		}
	}
	d, ok := l.realms[ref]
	switch {
	case !ok || !d.isTask():
		if realm != "" && !own {
			return nil, l.noTaskLocked(caller, holder, ref)
		}
		return nil, noTask(ref)
	case realm != "" && d.parent != holder && !(d.parent.isDaemon() && d.parent.parent == holder):
		return nil, noTask(ref)
	case own && !mayStop(caller, d):
		return nil, noTask(ref)
	case !own && !mayRead(caller, d):
		return nil, noTask(ref)
	}
	return d, nil
}

// noTaskLocked answers that the realm holder has no task ref. When ref is the
// name or the id of a daemon there, which caller may read, it says so and names
// the daemon's last task: the lists show that name as the label of the daemon's
// task. The caller holds l.mu.
func (l *Linker) noTaskLocked(caller, holder *child, ref string) error {
	var d, last *child
	for _, x := range l.realms {
		if x.isDaemon() && x.parent == holder && (x.part == ref || x.id == ref) && mayRead(caller, x) {
			d = x
		}
	}
	if d == nil {
		return noTask(ref)
	}
	for _, t := range l.realms {
		if t.isTask() && t.parent == d && (last == nil || t.rec.StartedAt.After(last.rec.StartedAt)) {
			last = t
		}
	}
	why := "it has no task"
	if last != nil {
		why = "its last task is " + last.id
	}
	return service.Errorf(service.NotFound, "task %s not found: %s is a daemon, and %s", ref, ref, why)
}

// newRealm makes a realm for caller, served by callerRealm. See New.
func (l *Linker) newRealm(ctx context.Context, caller *child, callerRealm *Realm, in newInput) (realmOutput, error) {
	parts, err := splitName(in.Name)
	if err != nil {
		return realmOutput{}, err
	}
	// A realm that a task makes is below the realm that the task is in,
	// and not below the task: it stays when the task ends, and every task of
	// that realm that reaches RealmService acts on it. The caller reaches
	// RealmService, as it calls New.
	parent, ok := base(caller)
	if !ok {
		return realmOutput{}, noRealm(in.Name)
	}
	if len(parts) > 1 {
		l.mu.Lock()
		parent = l.byNameLocked(caller, parts[:len(parts)-1])
		l.mu.Unlock()
		if parent == nil {
			return realmOutput{}, noRealm(strings.Join(parts[:len(parts)-1], "/"))
		}
	}
	// The checks below read where paths lead through each realm above, and
	// the root. This comes before the first of them: see the last check.
	seen := l.heldSetOf(parent).versions()
	binds := in.Bind
	if binds == nil {
		binds = boundNames{}
	}
	// The bounds on the number of names and on the environment come first,
	// so that a large body costs no lookup. The check of what the source
	// holds comes next, and its one answer does not depend on the names on
	// the left. check reads the names alone, so no answer tells a realm of a
	// name above it.
	if err := binds.checkCount(0); err != nil {
		return realmOutput{}, err
	}
	binds, err = binds.read(noName, l.heldSetOf(parent).has)
	if err != nil {
		return realmOutput{}, err
	}
	if err := checkEnv("a realm", in.Env); err != nil {
		return realmOutput{}, err
	}
	if err := checkWorkdir(in.Workdir); err != nil {
		return realmOutput{}, err
	}
	for _, name := range binds.names() {
		if belowSystem(l.heldSetOf(parent), binds[name]) {
			return realmOutput{}, errBelowSystem(name, binds[name])
		}
	}
	for _, s := range binds {
		// check refuses a side that is no path.
		if !noPath(s) && !l.holds(parent, s) {
			return realmOutput{}, l.notHeld(parent, s)
		}
	}
	binds, attrs := TakeOldName(binds, in.Attrs)
	if err := CheckAttrs(attrs); err != nil {
		return realmOutput{}, err
	}
	if !lendsAttrs(heldOf(parent), attrs) {
		return realmOutput{}, errAttrNotHeld
	}
	if err := binds.check(); err != nil {
		return realmOutput{}, err
	}
	if err := checkRealmDepth(parent.realmPath().Depth() + 1); err != nil {
		return realmOutput{}, err
	}
	vols, err := parseVolumes(in.Volumes)
	if err == nil {
		err = l.checkSources(ctx, parent, vols)
	}
	if err != nil {
		return realmOutput{}, err
	}
	memory, processes := in.MemoryMax, in.ProcessesMax
	// Only a realm below the root gets the default limits. A realm below
	// another has none of its own unless its maker names one, so that the
	// limit of the realm above binds it.
	if parent == nil {
		memory = runner.MemoryLimit(memory)
		if processes == 0 {
			processes = defaultProcesses
		}
	}
	if err := runner.CheckProcessesMax(processes); err != nil {
		return realmOutput{}, err
	}
	// This runs before the Runner's check, which names a greater value.
	if err := checkGreatest(in.MemoryMax, in.CPUMax); err != nil {
		return realmOutput{}, err
	}
	if err := runner.CheckCPUMax(in.CPUMax); err != nil {
		return realmOutput{}, err
	}
	above := l.wordSource(parent)
	src := above
	if parent == nil {
		// The names of the host are checked against no held set: see lentIn.
		src = nil
	}
	id := l.freeID()
	path, err := parent.realmPath().Child(id)
	if err != nil {
		return realmOutput{}, err
	}
	bound, err := realmHeldNames(id, record{Services: binds}, nil, src)
	if err != nil {
		// The source holds each name on the right, so a failed check does
		// not happen; a realm that it reached would hold nothing that it names.
		return realmOutput{}, service.Errorf(service.Internal, "a name of the new realm cannot be resolved")
	}
	if err := l.checkVolumeService(bound, id, l.heldSetOf(parent)); err != nil {
		return realmOutput{}, err
	}
	volumes, err := l.resolveVolumes(parent, vols)
	if err != nil {
		return realmOutput{}, err
	}
	words := heldWords{in.Images, in.Networks, in.Devices, in.Tethers}
	if parent == nil {
		if words, err = above.lend(words); err != nil {
			return realmOutput{}, err
		}
	}
	name := parts[len(parts)-1]
	// The first check of the attributes read a held set that a Bind may have
	// replaced since. This one reads above or a later set, and launch refuses a
	// set later than the one that New saw first.
	if !lendsAttrs(heldOf(parent), attrs) {
		return realmOutput{}, errAttrNotHeld
	}
	rec := record{ID: id, Parent: parent.name(), Name: name, Services: binds, Attrs: attrs, Volumes: vols, Images: words.images, Networks: words.networks, Devices: words.devices, Tethers: words.tethers, Env: in.Env, Workdir: in.Workdir, MemoryMax: memory, ProcessesMax: processes, CPUMax: in.CPUMax, LiveMax: in.LiveMax, IsRealm: true}
	w, err := resolveWords(above, parent == nil, rec)
	if err != nil {
		return realmOutput{}, err
	}
	l.mu.Lock()
	err = l.checkBelowLocked(id, l.heldSetOf(parent), bound, nil)
	l.mu.Unlock()
	if err != nil {
		return realmOutput{}, err
	}
	c := &child{id: id, path: path, dir: filepath.Join(l.dir, id), parent: parent, rec: rec, part: name, held: newHeldSet(bound, w, volumes...).withAttrs(attrs).of(id, l.heldSetOf(parent)), served: make(chan struct{})}
	if l.checked != nil {
		l.checked()
	}
	if _, err := l.launch(ctx, caller, c, nil, func(ctx context.Context) error {
		// A removal of a volume that the parent owns may have run since
		// resolveVolumes. Now the realm is in l.launching, so a removal
		// that comes later sees it as a holder.
		l.mu.Lock()
		// Each change of a realm stores a new held set, and seen keeps those
		// of before live, so the same pointers prove that no check read a set
		// that is gone. Do not compare the set of parent alone: a change
		// farther above moves where its paths lead, and leaves its set.
		if !slices.Equal(l.heldSetOf(parent).versions(), seen) {
			l.mu.Unlock()
			return service.Errorf(service.Unavailable, "a realm above, or the root, changed during the call: call again")
		}
		for _, v := range volumes {
			if parent != nil && v.Realm == parent.id && !slices.Contains(parent.rec.Owned, v.Name) {
				l.mu.Unlock()
				// resolveVolumes sorts by path, so vols[i] is not volumes[i].
				source, name := v.Name, v.Name
				for _, w := range vols {
					if volumePath(w.Name) == v.Path {
						source, name = w.Source, w.Name
					}
				}
				return service.Errorf(service.NotFound, "the realm above holds and owns no volume %q, the source of the volume %q", source, name)
			}
		}
		l.mu.Unlock()
		return l.runner.Make(ctx, parent.realmPath(), runner.MakeInput{ID: id, Label: &name, MemoryMax: memory, ProcessesMax: processes, CPUMax: in.CPUMax})
	}); err != nil {
		return realmOutput{}, err
	}
	l.log.Info("realm made",
		slog.String("realm", id),
		slog.String("name", in.Name),
		slog.String("parent", parent.name()),
		slog.Any("names", binds.logValue()),
		slog.Any("attrs", attrs),
		slog.Uint64("memory_max", memory),
		slog.Uint64("processes_max", processes),
		slog.Uint64("cpu_max", in.CPUMax),
		slog.Uint64("live_max", in.LiveMax))
	return l.describeMade(ctx, caller, callerRealm, c)
}

// describeMade answers a New or a Bind whose change is in place. A description
// that fails leaves out what it could not read, and the log says why: the
// caller must not take the change for one that failed.
func (l *Linker) describeMade(ctx context.Context, caller *child, callerRealm *Realm, x *child) (realmOutput, error) {
	out, err := l.describeRealm(ctx, caller, callerRealm, x)
	if err != nil {
		l.log.Warn("the answer of a change lacks what could not be read", slog.String("realm", x.id), slog.Any("error", err))
	}
	return out, nil
}

// checkRealmDepth refuses a realm at depth whose tasks, one level below it,
// would be below the greatest depth.
func checkRealmDepth(depth int) error {
	if tasks := depth + 1; tasks > runner.MaxDepth {
		return service.Errorf(service.InvalidArgument, "the realm would be %d levels below the root and its tasks %d, and the greatest depth is %d", depth, tasks, runner.MaxDepth)
	}
	return nil
}

// checkDaemonDepth refuses a realm at depth that holds a daemon, or that a
// daemon is made in, when the tasks of the daemon, two levels below the realm,
// would be below the greatest depth. The name of the daemon is empty when it is
// not made yet.
func checkDaemonDepth(depth int, daemon string) error {
	tasks := depth + 2
	who, verb := "its daemon "+daemon, "are"
	if daemon == "" {
		who, verb = "a daemon in it", "would be"
	}
	if tasks > runner.MaxDepth {
		return service.Errorf(service.InvalidArgument, "the realm is %d levels below the root, and the tasks of %s %s %d, and the greatest depth is %d", depth, who, verb, tasks, runner.MaxDepth)
	}
	return nil
}

// describeRealm answers Show of the realm x for caller, served by callerRealm.
// When it fails, it returns with the error the answer that it has: the names
// with no protocols when protocols fails, and no tasks when runsOf fails.
func (l *Linker) describeRealm(ctx context.Context, caller *child, callerRealm *Realm, x *child) (realmOutput, error) {
	l.mu.Lock()
	b, _ := base(caller)
	names, tos, sources, servers := l.leadsTo(x, b)
	var tasks []*child
	for _, d := range l.realms {
		if d.isTask() && d.inRealm() == x {
			tasks = append(tasks, d)
		}
	}
	realms, setTos := l.realmEntriesLocked(caller, x)
	out := realmOutput{ID: x.id, Name: x.nameFrom(b), MemoryMax: x.rec.MemoryMax, ProcessesMax: x.rec.ProcessesMax, CPUMax: x.rec.CPUMax, LiveMax: x.rec.LiveMax, Realms: realms, Attrs: x.held.load().attrs, Volumes: shownVolumes(x, true), Images: shownImages(x.held.load()), Networks: shownNetworks(x.held.load()), Devices: shownDevices(x.held.load()), Tethers: shownTethers(x.held.load().tethers), Owned: slices.Clone(x.rec.Owned), Env: x.rec.Env, Workdir: x.rec.Workdir}
	out.Services = make([]nameEntry, len(names))
	for i, name := range names {
		out.Services[i] = nameEntry{Name: "/" + name, To: written(tos[i]), Source: sources[i], Own: x.held.load().bound[name].Own}
	}
	// Further below, what the maker gave can say what no other member of Show
	// or List says to the caller: two words of the realm between can lead to
	// one source, and mode is the mode in effect.
	if x.parent == b {
		setGiven(&out, x.rec)
	}
	l.mu.Unlock()
	setTos()
	// A name that leads to a server is asked by its token, which stays here.
	asked := make([]string, len(tos))
	for i := range tos {
		// The name that the base holds can reach a server that the name of x
		// does not.
		if servers[i] != noServer {
			asked[i] = cmp.Or(tos[i], servers[i])
		}
	}
	// The Runner is read first, for the state of each daemon: an answer that
	// the protocols fail has the daemons too.
	var runs map[string]runner.Task
	var runsErr error
	if len(tasks) > 0 {
		runs, runsErr = l.runsOf(ctx, x.path, false)
	}
	l.mu.Lock()
	for _, d := range l.realms {
		if d.isDaemon() && d.parent == x {
			out.Daemons = append(out.Daemons, l.daemonAnswer(caller, d, runs))
		}
	}
	l.mu.Unlock()
	slices.SortFunc(out.Daemons, func(a, b daemonOutput) int { return strings.Compare(a.Name, b.Name) })
	protocols, err := callerRealm.protocols(ctx, asked, names)
	if err != nil {
		return out, err
	}
	for i := range out.Services {
		out.Services[i].Protocol = protocols[i]
	}
	if runsErr != nil {
		return out, runsErr
	}
	if len(tasks) > 0 {
		// A path sorts each task before the tasks below it.
		slices.SortFunc(tasks, func(a, b *child) int { return strings.Compare(a.path.String(), b.path.String()) })
		l.mu.Lock()
		defer l.mu.Unlock()
		for _, d := range tasks {
			run, ok := runOf(runs, d)
			if !ok {
				continue
			}
			e := l.taskOut(caller, d, run)
			if p := d.parent; p != x {
				e.Below = p.id
			}
			out.Tasks = append(out.Tasks, e)
		}
	}
	return out, nil
}

// setGiven sets the member given of each entry of out from r, the record of
// the realm that out is about.
func setGiven(out *realmOutput, r record) {
	// The record binds no served name and no inward name in Services.
	for i, e := range out.Services {
		out.Services[i].Given = written(r.Services[strings.TrimPrefix(e.Name, "/")])
	}
	root := r.Parent == RootRealm
	for i, e := range out.Images {
		out.Images[i].Given = givenWord(root, r.Images[e.Image])
	}
	for i, e := range out.Networks {
		out.Networks[i].Given = givenWord(root, r.Networks[e.Network])
	}
	for i, e := range out.Devices {
		out.Devices[i].Given = givenWord(root, r.Devices[e.Device])
	}
	for i, e := range out.Tethers {
		if left, ok := bindOf(r.Tethers, e.Name); ok {
			out.Tethers[i].Given = left + "=" + r.Tethers[left]
		}
	}
	for i, e := range out.Volumes {
		if j := slices.IndexFunc(r.Volumes, func(v volume) bool { return v.Name == e.Name }); j >= 0 {
			v := r.Volumes[j]
			out.Volumes[i].Given = v.Source + ":" + v.Name + ":" + v.Mode
		}
	}
}

// baseDepth is the depth of the base b, which is 0 for the host's nil.
func baseDepth(b *child) int {
	if b == nil {
		return 0
	}
	return b.path.Depth()
}

// leadsTo returns the names of the realm x, sorted, and for each the name that
// it leads to among the names of the base b: through each realm above x up to
// b. A task whose base is b holds b's names, so it reads its own names and
// none above. A name that leads to no service of the host, as an inward name
// and a served name do, leads to the empty name, and its source says where it
// leads instead, and servers[i] holds the token of the server that it leads to:
// the realm that holds the name for its daemon, or the inward name, and the
// name that this realm holds. A name that the base holds from above has neither
// a name nor a source: nothing above the base is named. Its servers[i] is the
// token that the base's name leads to, so that the caller reads the protocol of
// its server; no answer holds the token. For the host, a name that leads to an
// inward name of the root has both a name, which is the root's, and a source.
// servers[i] is noServer for a name that reaches no server of its own, whatever
// its to is. The caller holds l.mu.
func (l *Linker) leadsTo(x, b *child) (names, tos, sources, servers []string) {
	names = slices.Clone(x.held.load().names)
	tree := x.held.tree()
	base := baseDepth(b)
	line, memo := tree.line(), map[string]map[string]string{}
	for _, name := range names {
		r := tree.route(name)
		to, source, server := tree.lent(line, name, base, memo), "", ""
		if s, ok := r.local(); ok {
			switch depth := len(s.Realm); {
			case depth > base:
				source, server = l.sourceIn(x, b, s), r.target()
			case depth == 0:
				// The root binds the name, so to is a name of the caller's,
				// as for a service of the host. For the host, the source
				// says what the root binds it to.
				if b == nil {
					source = "/" + inwardTarget(s, l.rootRec.Own)
				}
				// A local path that the root lends is no bind of the
				// root's: to is empty, and the protocol is the server's.
				if !s.Bind.Own {
					server = r.target()
				}
			default:
				// The base holds the name from above, so the entry names
				// nothing above the base: it has no to and no source.
				if depth == base {
					source = l.sourceIn(x, b, s)
				}
				server = r.target()
			}
		}
		if _, _, _, hidden := l.hiddenLocked(r); hidden {
			server = noServer
		}
		tos = append(tos, to)
		sources = append(sources, source)
		servers = append(servers, server)
	}
	return names, tos, sources, servers
}

// sourceIn is sourceOf for a name of the realm x, whose bind with a local right
// side s took: at x, or at a realm above it that lends the name down. A path
// that starts at x has no leading "/". One that starts above x does not lead
// there from x, so it is absolute: "/", the realms from the base b down to the
// realm of the bind, and what that holds. The caller holds l.mu.
func (l *Linker) sourceIn(x, b *child, s paths.Step) string {
	at := x
	for at.path.Depth() > len(s.Realm) {
		at = at.parent
	}
	held, end := s.Bind.Left.Parts()[0], inwardTarget(s, l.ownLocked(at))
	if at == x {
		return l.sourceOf(at, held, end)
	}
	if end == "" {
		if l.servingLocked(at, held) == nil {
			return l.sourceOf(at, held, end)
		}
		end = held
	}
	if realm := at.nameFrom(b); realm != "" {
		end = realm + "/" + end
	}
	return "/" + end
}

// NothingServes is the source in Show of a name that nothing serves now.
const NothingServes = "nothing serves it now"

// sourceOf says where the name of the realm c leads when it leads to no
// service of the host: the target of an inward name, the daemon or the task of
// c that serves it, or that nothing serves it. The caller holds l.mu.
func (l *Linker) sourceOf(c *child, name, target string) string {
	if target != "" {
		return localPrefix + target
	}
	if d := l.servingLocked(c, name); d != nil {
		if d.isTask() {
			return "task " + d.id
		}
		return "daemon " + d.part
	}
	return NothingServes
}

// listRealms answers List of RealmService for caller. With usage, each realm
// gets the figures of its run, which the Runner reads from the realm's slice.
func (l *Linker) listRealms(ctx context.Context, caller *child, usage bool) (realmListOutput, error) {
	var runs map[string]runner.Task
	if usage {
		var err error
		if runs, err = l.runsOf(ctx, readScope(caller), true); err != nil {
			return realmListOutput{}, err
		}
	}
	l.mu.Lock()
	entries, setTos := l.realmEntriesLocked(caller, nil)
	for i, e := range entries {
		entries[i].Tethered = len(l.realms[e.ID].held.load().tethers) > 0
	}
	l.mu.Unlock()
	setTos()
	out := realmListOutput{Realms: entries}
	for i := range out.Realms {
		if run, ok := runs[out.Realms[i].ID]; ok && run.State == runner.StateOpen {
			out.Realms[i].MemoryBytes, out.Realms[i].CPUUsec = run.MemoryBytes, run.CPUUsec
		}
	}
	return out, nil
}

// realmEntriesLocked returns an entry for each realm that caller acts on,
// sorted by name: every one when top is nil, and else each one below top. The
// caller holds l.mu.
//
// The entries lack the member to of their names until the caller calls setTos.
// It resolves in trees that hold each realm's names as they are now, and reads
// nothing that l.mu guards, so a caller calls it after it unlocks l.mu: a
// listing of many names does not hold up the calls of the realms.
func (l *Linker) realmEntriesLocked(caller, top *child) (entries []realmEntry, setTos func()) {
	out := []realmEntry{}
	byRealm := map[*child]*realmEntry{}
	b, _ := base(caller)
	var mine []*child
	for _, d := range l.realms {
		if inReach(caller, d) && (top == nil || d != top && top.realmPath().Contains(d.path)) {
			mine = append(mine, d)
		}
	}
	slices.SortFunc(mine, func(x, y *child) int {
		return strings.Compare(x.nameFrom(b)+"\x00"+x.id, y.nameFrom(b)+"\x00"+y.id)
	})
	trees := make([]upTree, len(mine))
	shown := make([][]string, len(mine))
	for i, d := range mine {
		names := d.held.load().names
		shown[i] = d.held.load().shown
		trees[i] = d.held.tree()
		e := realmEntry{ID: d.id, Name: d.nameFrom(b), Services: make([]nameEntry, len(names)), Networks: shownNetworks(d.held.load()), Devices: shownDevices(d.held.load())}
		for j, name := range names {
			e.Services[j].Name = name
		}
		out = append(out, e)
	}
	depth := baseDepth(b)
	for i, d := range mine {
		byRealm[d] = &out[i]
	}
	for _, d := range l.realms {
		if !d.isTask() {
			continue
		}
		if e := byRealm[d.inRealm()]; e != nil {
			if d.ended {
				e.TasksEnded++
			} else {
				e.TasksRunning++
			}
		}
	}
	return out, func() {
		memo := map[string]map[string]string{}
		// Many realms lead to one path, so each is written once.
		tos := map[string]string{}
		for i, tree := range trees {
			line := tree.line()
			for j := range out[i].Services {
				e := &out[i].Services[j]
				to := tree.lent(line, e.Name, depth, memo)
				w, ok := tos[to]
				if !ok {
					w = written(to)
					tos[to] = w
				}
				e.To, e.Name = w, shown[i][j]
			}
		}
	}
}

// showRealm answers Show of RealmService: of the realm that ref names, or of
// caller's own realm when ref is "".
func (l *Linker) showRealm(ctx context.Context, caller *child, callerRealm *Realm, ref string, usage bool) (realmOutput, error) {
	if ref != "" {
		x, err := l.realmNamed(caller, ref)
		if err != nil {
			return realmOutput{}, err
		}
		out, err := l.describeRealm(ctx, caller, callerRealm, x)
		if err != nil || !usage {
			return out, err
		}
		getCtx, cancel := context.WithTimeout(ctx, l.callTimeout)
		defer cancel()
		run, err := l.runner.Get(getCtx, x.path, x.id, true)
		switch {
		case isNotFound(err):
		case err != nil:
			return realmOutput{}, err
		case run.State == runner.StateOpen:
			out.MemoryBytes, out.CPUUsec = run.MemoryBytes, run.CPUUsec
		}
		return out, nil
	}
	return l.showOwn(ctx, caller, callerRealm, false)
}

// showOwn answers Show of caller's own realm. With made, the answer is of a
// change that is in place, and one that cannot read the protocols leaves them
// out, as describeMade does: the caller must not take the change for one that
// failed.
func (l *Linker) showOwn(ctx context.Context, caller *child, callerRealm *Realm, made bool) (realmOutput, error) {
	names, held, err := callerRealm.holds()
	switch {
	case err != nil && made:
		l.log.Warn("the answer of a change lacks the names, which could not be listed", slog.Any("error", err))
	case err != nil:
		return realmOutput{}, service.Errorf(service.Unavailable, "%s", err.Error())
	}
	protocols, err := callerRealm.protocols(ctx, names, nil)
	switch {
	case err != nil && made:
		l.log.Warn("the answer of a change lacks the protocols, which could not be read", slog.Any("error", err))
		protocols = make([]string, len(names))
	case err != nil:
		return realmOutput{}, err
	}
	out := realmOutput{Services: make([]nameEntry, len(names))}
	l.mu.Lock()
	// Of the names of the caller's realm, the inward names alone have a source.
	// The root has no daemon, and no name of it has the empty target. A name
	// that a daemon or a task of the realm serves leads where an inward name with the
	// empty target does, and only the latter is in the record.
	tree := callerRealm.held.tree()
	own, r := l.rootRec.Own, (*child)(nil)
	if caller != nil {
		own = nil
		if r = caller.inRealm(); r != nil {
			own = r.rec.Own
		}
	}
	for i, name := range names {
		source := ""
		// The caller's realm is the last of the tree.
		// What the maker's bind leads to is above the realm.
		if s, ok := tree.route(name).step(len(tree.ids)); ok && s.Bind.Own && s.Path.Local() {
			source = inwardTarget(s, own)
			if _, kept := own[name]; source == "" && kept && r != nil && l.servingLocked(r, name) == nil {
				source = NothingServes
			}
		}
		if source != "" && source != NothingServes {
			source = localPrefix + source
		}
		out.Services[i] = nameEntry{Name: "/" + name, Protocol: protocols[i], Source: source, Own: tree.binds[name].Own}
	}
	l.mu.Unlock()
	out.Volumes, err = l.volumesOf(ctx, caller)
	switch {
	case err != nil && made:
		l.log.Warn("the answer of a change lacks the volumes, which could not be listed", slog.Any("error", err))
	case err != nil:
		return realmOutput{}, err
	}
	out.Images, out.Networks, out.Devices, out.Tethers = shownImages(held), shownNetworks(held), shownDevices(held), shownTethers(held.tethers)
	// The root holds each attribute, in no held set.
	out.Attrs = knownAttrs
	if caller != nil {
		s := l.selfOf(caller)
		out.Name, out.Task, out.Attrs, out.MemoryMax, out.ProcessesMax, out.CPUMax, out.LiveMax, out.Owned = s.Name, s.Task, s.Attrs, s.MemoryMax, s.ProcessesMax, s.CPUMax, s.LiveMax, s.Owned
	}
	return out, nil
}

// selfOf says where the task c is: the realm that it runs in, its id, and the
// limits that bind it.
func (l *Linker) selfOf(c *child) selfInfo {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := selfInfo{Task: c.id, Attrs: c.held.load().attrs}
	if r := c.inRealm(); r != nil {
		s.Name = r.fullName()
		s.Owned = r.rec.Owned // setOwnedLocked replaces the slice and never changes it.
	}
	s.CPUMax = cpuBound(c)
	// A task has no limit of its own: the realms above it hold them.
	s.MemoryMax = leastOf(c, func(r *record) uint64 { return r.MemoryMax })
	s.ProcessesMax = leastOf(c, func(r *record) uint64 { return r.ProcessesMax })
	s.LiveMax = leastOf(c, func(r *record) uint64 { return r.LiveMax })
	return s
}

// cpuBound returns the bound on CPU that binds c. The caller holds mu.
func cpuBound(c *child) uint64 { return leastOf(c, func(r *record) uint64 { return r.CPUMax }) }

// leastOf returns the limit that binds c: the least nonzero limit of c and the
// realms above it, or 0 when none has one. The caller holds mu.
func leastOf(c *child, limit func(*record) uint64) uint64 {
	var least uint64
	for d := c; d != nil; d = d.parent {
		if n := limit(&d.rec); n > 0 && (least == 0 || n < least) {
			least = n
		}
	}
	return least
}

// removeRealm removes a realm that caller made, with everything below it. See
// Remove of RealmService.
func (l *Linker) removeRealm(ctx context.Context, caller *child, ref string) (removeOutput, error) {
	x, err := l.realmNamed(caller, ref)
	if err != nil {
		return removeOutput{}, err
	}
	// The removal must be recorded before the call can answer anything but
	// a refusal: a removal that a restart forgets would let the next Linker
	// serve the realm's tasks again.
	job, err := l.beginClose(x, "removed by "+caller.name(), true)
	if err != nil {
		return removeOutput{}, err
	}
	if job == nil {
		return removeOutput{}, noRealm(ref)
	}
	out := removeOutput{TasksStopped: job.stopped, TasksRemoved: job.removed, Realms: job.realms}
	// The call is the client's, so it carries a scope of the client's.
	out.Done = l.removeNow(ctx, job, scopeOf(caller, x)) == nil
	return out, nil
}

// spawn starts a task for caller. See Spawn.
func (l *Linker) spawn(ctx context.Context, caller *child, in runInput) (spawnOutput, error) {
	c, err := l.runWith(ctx, caller, in, l.runner.Start)
	if err != nil {
		return spawnOutput{}, err
	}
	return spawnOutput{ID: c.id}, nil
}

// runWith checks in, draws the task's child and launches it, and returns the
// child. The task's start is begin: the Runner's Start, which Spawn calls, and
// which Run calls with the path of a socket. A begin that answers not_found is
// called once more after ensure.
func (l *Linker) runWith(ctx context.Context, caller *child, in runInput, begin func(context.Context, service.RealmPath, runner.StartInput) error) (*child, error) {
	if in.Image == "" {
		return nil, service.Errorf(service.InvalidArgument, "a task needs an image")
	}
	if in.Label != "" && !validNamePart(in.Label) {
		return nil, service.Errorf(service.InvalidArgument, "%q is not a label: a lower-case letter, then lower-case letters, digits or \"-\", at most %d bytes", in.Label, maxNamePart)
	}
	if err := checkEnv("a task", in.Env); err != nil {
		return nil, err
	}
	if err := checkWorkdir(in.Workdir); err != nil {
		return nil, err
	}
	if err := cmp.Or(checkLocal(in.Serve, in.Local), checkServe(in.Serve, "")); err != nil {
		return nil, err
	}
	holder := caller
	switch {
	case len(in.Serve) > 0 && in.Realm == "":
		return nil, service.Errorf(service.InvalidArgument, "serve is taken from a call that names a realm, by its maker: a task with no realm named serves no name")
	case in.Realm != "":
		x, err := l.realmNamed(caller, in.Realm)
		if err != nil {
			return nil, err
		}
		holder = x
	case caller == nil:
		return nil, service.Errorf(service.InvalidArgument, "on the host, realm is required")
	}
	return l.runIn(ctx, caller, holder, in, begin)
}

// runIn draws the task's child below holder, a realm, a task or a daemon, and
// launches it for caller, nil for the host and for a daemon's own start. See
// runWith.
func (l *Linker) runIn(ctx context.Context, caller, holder *child, in runInput, begin func(context.Context, service.RealmPath, runner.StartInput) error) (*child, error) {
	if depth := holder.realmPath().Depth() + 1; depth > runner.MaxDepth {
		return nil, service.Errorf(service.InvalidArgument, "the task would be %d levels below the root, and the greatest depth is %d", depth, runner.MaxDepth)
	}
	// A word leads to a full name through the realm that the task runs in:
	// holder, or the realm of the caller, which the caller's task shares.
	images := holder.held.load().images
	full, ok := images[in.Image]
	if !ok {
		list := imageList(images)
		if !validNamePart(in.Image) {
			return nil, service.Errorf(service.InvalidArgument, "%s is no word of the realm's images: a task runs an image by the realm's word; its images: %s", quotedImage(in.Image), list)
		}
		return nil, service.Errorf(service.NotFound, "the realm holds no image %s; its images: %s", in.Image, list)
	}
	word := in.Image
	in.Image = full
	network, devices, err := holder.held.load().use(in.Network, in.Devices)
	if err != nil {
		return nil, err
	}
	id := l.freeID()
	path, err := holder.realmPath().Child(id)
	if err != nil {
		return nil, err
	}
	var label *string
	if in.Label != "" {
		label = &in.Label
	}
	// The task has the environment of the realm that it is in: holder, or
	// for a task that a task runs with no realm named, the realm of that
	// task. It has the realm's working directory when it gives none. The
	// record holds what the caller gave, before the merge. x is always a
	// realm, so x.rec is a realm's record, and a task's recorded Env and
	// Workdir reach no task that it runs.
	x := holder
	if !x.isRealm() {
		x = x.inRealm()
	}
	own := record{Args: in.Args, Env: in.Env, Workdir: in.Workdir}
	l.mu.Lock()
	env := taskEnv(x, in.Env)
	trace, traceBy := taskTrace(ctx, env)
	life, below := lifeIn(trace)
	in.Env = tracedEnv(env, below)
	cpuMax := cpuBound(holder)
	if in.Workdir == "" && x != nil {
		in.Workdir = x.rec.Workdir
	}
	l.mu.Unlock()
	rec := record{ID: id, Parent: holder.name(), Label: label, Image: in.Image, Word: word, Network: in.Network, DeviceWords: in.Devices, Args: own.Args, Env: own.Env, Workdir: own.Workdir, Serve: slices.Clone(in.Serve), Local: in.Local, Inherits: true, StartedAt: l.clock.Now(), Trace: trace, TraceBy: traceBy, Span: life}
	c := &child{id: id, path: path, dir: filepath.Join(l.dir, id), parent: holder, rec: rec, label: in.Label, held: holder.held, served: make(chan struct{})}
	realm, err := l.realmOf(c, id, path, c.held)
	if err != nil {
		return nil, err
	}
	if len(rec.Serve) > 0 {
		begin = l.serving(begin)
	}
	early, err := l.launch(ctx, caller, c, realm, func(ctx context.Context) error {
		// The Runner places the task directly below the realm that it
		// runs in, and derives its one mount, the realm directory, from
		// the id.
		// The read and the record of the tethers are one step under l.mu: a
		// removal takes a start with no record of them to have each of the
		// realm's. A start with a network has none. An empty map records
		// that the start read none.
		l.mu.Lock()
		held := c.held.load()
		if in.Network == "" {
			c.rec.Tethers = merged(nil, held.tethers)
		}
		l.mu.Unlock()
		// From launch on, a Bind that takes the image, the network or a device
		// away, or leads one elsewhere, is refused; one before it may have done
		// so since the check above.
		if n, d, err := held.use(in.Network, in.Devices); err != nil || held.images[word] != full || n != network || !slices.Equal(d, devices) {
			return service.Errorf(service.Unavailable, "the realm changed during the call: call again")
		}
		// The tethers need no check against the first look, as the image, the
		// network and the devices do: its texts are read here alone. From
		// launch on, a Bind that changes or removes a tether is refused,
		// and an added one reaches the tasks that start later.
		var texts []string
		if network == "" && len(held.tethers) > 0 {
			for _, text := range held.tethers {
				texts = append(texts, runner.Rules(text)...)
			}
			slices.Sort(texts)
			texts = slices.Compact(texts)
			// The record holds the tethers before the Runner gets the start,
			// as each record comes before its task.
			l.mu.Lock()
			err := l.writeRecord(c.rec)
			l.mu.Unlock()
			if err != nil {
				l.log.Error("a record cannot be written", slog.String("realm", id), slog.Any("error", err))
				return errNotRecorded
			}
		}
		start := runner.StartInput{ID: id, Image: in.Image, Network: network, Tethers: texts, Devices: devices, Args: in.Args, Env: in.Env, Workdir: in.Workdir, Label: label, CPUMax: cpuMax, Volumes: held.volumes}
		// For a reader of the host's process list, where each task has rows of
		// its sealab-tether, with tethers or with none.
		who := c.label
		if who == "" && holder.isDaemon() {
			who = holder.part
		}
		start.TetherFor = strings.TrimPrefix(x.fullName()+" "+cmp.Or(who, id), " ")
		// The path ends with such a label already, as with most daemons.
		if who == x.part {
			start.TetherFor = x.fullName()
		}
		if l.controls != "" {
			if err := l.listenCalls(c); err != nil {
				return err
			}
			start.Calls, start.CallsLinker = l.controlPath(id), l.linkerPath(id)
		}
		err := begin(ctx, holder.realmPath(), start)
		if isNotFound(err) {
			// The Linker holds each realm and task on the path live, as
			// launch checked, and the Runner does not: a slice went
			// within the boot, as at a stop of the slices by hand, or a
			// make failed at the restore. ensure makes each realm of the
			// path again, and the Start is tried once more.
			l.log.Warn("the Runner does not hold the path of a new task live; the Linker makes its realms again and tries again", slog.String("realm", id), slog.String("parent", holder.name()), slog.Any("error", err))
			if err = l.ensure(ctx, holder); err == nil {
				err = begin(ctx, holder.realmPath(), start)
			}
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	l.log.Info("task started",
		slog.String("realm", id),
		labelAttr(label),
		slog.String("parent", holder.name()),
		slog.String("image", in.Image))
	if early != nil {
		l.endLater(c, "the task "+early.State, early)
	}
	return c, nil
}

// runsOf returns the Runner's tasks in scope, by id.
func (l *Linker) runsOf(ctx context.Context, scope service.RealmPath, usage bool) (map[string]runner.Task, error) {
	listCtx, cancel := context.WithTimeout(ctx, l.callTimeout)
	defer cancel()
	runs, err := l.runner.List(listCtx, scope, usage)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]runner.Task, len(runs))
	for _, r := range runs {
		byID[r.ID] = r
	}
	return byID, nil
}

// taskOut is the answer about the task c, as the Runner gives it in run, for
// caller.
func (l *Linker) taskOut(caller *child, c *child, run runner.Task) taskOutput {
	out := taskOutput{ID: c.id, Label: c.label, Image: c.rec.Image, Word: c.rec.Word, Network: c.rec.Network, Devices: c.rec.DeviceWords, State: run.State, ExitCode: run.ExitCode, Reason: run.Reason, OutputKept: run.OutputKept, OutputDropped: run.OutputDropped}
	out.StartedAt = c.rec.StartedAt
	if run.State == runner.StateRunning {
		out.MemoryBytes, out.CPUUsec = run.MemoryBytes, run.CPUUsec
	}
	if tp, ok := service.ParseTraceParent([]string{c.rec.Trace}); ok {
		out.TraceID = tp.TraceID
	}
	if runner.Ended(run.State) {
		out.EndedAt = c.rec.EndedAt
	}
	if c.parent.isDaemon() {
		out.Daemon = c.parent.part
	}
	if r := c.inRealm(); inReach(caller, r) {
		b, _ := base(caller)
		out.Realm = r.nameFrom(b)
	}
	return out
}

// readScope is the scope of a List of caller's that names no realm: the realm
// that caller is in, which holds everything that caller reads.
func readScope(caller *child) service.RealmPath {
	if b, ok := base(caller); ok {
		return b.realmPath()
	}
	return caller.realmPath()
}

// listTasks answers List of TaskService for caller.
func (l *Linker) listTasks(ctx context.Context, caller *child, ref string, usage bool) (taskListOutput, error) {
	top := caller
	// Without a realm, the list keeps the tasks that caller reads except
	// caller itself.
	scope := readScope(caller)
	if ref != "" {
		x, err := l.realmNamed(caller, ref)
		if err != nil {
			return taskListOutput{}, err
		}
		top, scope = x, x.path
	}
	runs, err := l.runsOf(ctx, scope, usage)
	if err != nil {
		return taskListOutput{}, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var tasks []*child
	for _, d := range l.realms {
		switch {
		case !d.isTask() || d == top || !mayRead(caller, d):
		case ref == "" || top.realmPath().Contains(d.path):
			tasks = append(tasks, d)
		}
	}
	// A path sorts each task before the tasks below it.
	slices.SortFunc(tasks, func(a, b *child) int { return strings.Compare(a.path.String(), b.path.String()) })
	out := taskListOutput{Tasks: []taskOutput{}}
	for _, d := range tasks {
		run, ok := runOf(runs, d)
		if !ok {
			continue
		}
		e := l.taskOut(caller, d, run)
		e.Tethered = len(d.rec.Tethers) > 0
		for p := d.parent; p != nil && p != top; p = p.parent {
			if !p.isRealm() {
				e.Below = p.id
				break
			}
		}
		out.Tasks = append(out.Tasks, e)
	}
	var ofRealm *child
	if ref != "" {
		ofRealm = top
	}
	out.Daemons = l.daemonsLocked(caller, ofRealm, runs)
	return out, nil
}

// showTask answers Show of TaskService for caller.
func (l *Linker) showTask(ctx context.Context, caller *child, ref, realm string, usage bool) (taskOutput, error) {
	c, err := l.taskNamed(caller, ref, realm, false)
	if err != nil {
		return taskOutput{}, err
	}
	run, err := l.getTask(ctx, scopeOf(caller, c), c, usage)
	if err != nil {
		return taskOutput{}, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.taskOut(caller, c, run)
	out.Args, out.Env, out.Workdir, out.Serve, out.Local = c.rec.Args, c.rec.Env, c.rec.Workdir, c.rec.Serve, c.rec.Local
	out.Tethers = shownTethers(c.rec.Tethers)
	return out, nil
}

// runOf returns the task d as runs, a listing of the Runner, gives it, or
// lostRun when d ended and runs does not hold it. ok is false for a task that
// has not ended and that runs does not hold, as one whose Start was in flight
// at the listing. The caller holds l.mu.
func runOf(runs map[string]runner.Task, d *child) (runner.Task, bool) {
	if run, ok := runs[d.id]; ok {
		return run, true
	}
	return lostRun(d.id), d.ended
}

// getTask returns the Runner's task c in scope, or lostRun when c ended and
// the Runner no longer holds it. A task that a removal took answers
// noTask.
func (l *Linker) getTask(ctx context.Context, scope service.RealmPath, c *child, usage bool) (runner.Task, error) {
	run, err := l.getRun(ctx, scope, c.id, usage)
	if isNotFound(err) {
		l.mu.Lock()
		lost := c.ended && !c.closing
		l.mu.Unlock()
		if lost {
			return lostRun(c.id), nil
		}
	}
	return run, err
}

// getRun returns the Runner's task id in scope. A task that the Runner no
// longer holds answers noTask.
func (l *Linker) getRun(ctx context.Context, scope service.RealmPath, id string, usage bool) (runner.Task, error) {
	getCtx, cancel := context.WithTimeout(ctx, l.callTimeout)
	defer cancel()
	run, err := l.runner.Get(getCtx, scope, id, usage)
	if isNotFound(err) {
		return runner.Task{}, noTask(id)
	}
	return run, err
}

// waitTask answers Wait of TaskService for caller. It reads the task, and
// while it has not ended, it holds the Runner's Wait in a scope of caller's
// that holds the task, for the time that is left, and reads the task again
// after each answer. A stop of the Linker cuts a held call.
func (l *Linker) waitTask(ctx context.Context, caller *child, in waitInput) (out taskOutput, err error) {
	if in.TimeoutSeconds < 0 || in.TimeoutSeconds > runner.MaxWaitSeconds {
		return taskOutput{}, service.Errorf(service.InvalidArgument, "timeout_seconds is %d, and it must be from 0 to %d", in.TimeoutSeconds, runner.MaxWaitSeconds)
	}
	c, err := l.taskNamed(caller, in.Task, in.Realm, false)
	if err != nil {
		return taskOutput{}, err
	}
	deadline := time.Now().Add(time.Duration(in.TimeoutSeconds) * time.Second)
	scope := scopeOf(caller, c)
	cursor := ""
	if in.TimeoutSeconds > 0 {
		var done func()
		ctx, done = endAtStop(ctx, 0, nil)
		defer done()
		defer func() {
			if err != nil && cutByStop(ctx) {
				panic(http.ErrAbortHandler)
			}
		}()
		// The cursor comes before the read, so that an end after the read
		// is an event after the cursor.
		first, err := l.runner.Wait(ctx, scope, "", 0)
		if err != nil {
			return taskOutput{}, err
		}
		cursor = first.Cursor
	}
	for {
		run, err := l.getTask(ctx, scope, c, false)
		if err != nil {
			return taskOutput{}, err
		}
		left := time.Until(deadline)
		if runner.Ended(run.State) || left <= 0 {
			l.mu.Lock()
			defer l.mu.Unlock()
			return l.taskOut(caller, c, run), nil
		}
		hold := int((left + time.Second - 1) / time.Second)
		waitCtx, cancel := context.WithTimeout(ctx, time.Duration(hold)*time.Second+l.callTimeout)
		changes, err := l.runner.Wait(waitCtx, scope, cursor, hold)
		cancel()
		if err != nil {
			return taskOutput{}, err
		}
		cursor = changes.Cursor
	}
}

// maxOutputBody bounds the body of a call of Output, which is a small JSON
// object.
const maxOutputBody = 64 << 10

// output returns the handler of Output of TaskService for caller: it finds the
// task, and passes the Runner's answer through as it arrives, in a scope of
// caller's that holds the task.
func (l *Linker) output(caller *child) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, maxOutputBody+1))
		if err != nil || len(body) > maxOutputBody {
			service.WriteError(w, service.Errorf(service.InvalidArgument, "the body cannot be read: it is one JSON object, such as {\"task\":\"p07dq4ze\"}"))
			return
		}
		if len(bytes.TrimSpace(body)) == 0 {
			body = []byte("{}")
		}
		var in struct {
			taskInput
			From   int64           `json:"from"`
			Lines  int64           `json:"lines"`
			Follow bool            `json:"follow"`
			Stream json.RawMessage `json:"stream"`
		}
		if err := service.Decode(body, &in); err != nil || in.Task == "" {
			service.WriteError(w, service.Errorf(service.InvalidArgument, "the body is one JSON object with the member task, and perhaps realm, stream, follow, from and lines, such as {\"task\":\"p07dq4ze\"}"))
			return
		}
		if in.From < 0 {
			// The Runner checks it too, but a lost task never reaches the Runner.
			service.WriteError(w, service.Errorf(service.InvalidArgument, "from is %d, and it is a count of bytes, 0 or more", in.From))
			return
		}
		if in.Lines < 0 {
			// The Runner checks it too, but a lost task never reaches the Runner.
			service.WriteError(w, service.Errorf(service.InvalidArgument, "lines is %d, and it is a count of lines, 0 or more", in.Lines))
			return
		}
		// The Runner checks it too, but a lost task never reaches the Runner.
		stream, err := runner.ParseStream(in.Stream)
		if err != nil {
			service.WriteError(w, err)
			return
		}
		c, err := l.taskNamed(caller, in.Task, in.Realm, false)
		if err != nil {
			service.WriteError(w, err)
			return
		}
		l.mu.Lock()
		ended := c.ended
		l.mu.Unlock()
		if ended {
			// What a lost task printed is gone with its unit: the answer
			// is empty, and it gives no count of dropped bytes.
			if run, err := l.getTask(r.Context(), scopeOf(caller, c), c, false); err == nil && run.Reason == reasonLost {
				w.Header().Set("Content-Type", "application/octet-stream")
				w.Header().Set("Content-Length", "0")
				w.WriteHeader(http.StatusOK)
				return
			}
		}
		ask, _ := json.Marshal(struct {
			ID     string `json:"id"`
			From   int64  `json:"from,omitempty"`
			Lines  int64  `json:"lines,omitempty"`
			Follow bool   `json:"follow,omitempty"`
			Stream string `json:"stream"`
		}{c.id, in.From, in.Lines, in.Follow, stream})
		req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, "http://"+upstreamHost+"/"+runner.ReadService+"/Output", bytes.NewReader(ask))
		if err != nil {
			service.WriteError(w, err)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(service.ScopeHeader, scopeOf(caller, c).String())
		if in.Follow {
			// A follow has no end of its own: the stop cuts it at once.
			var done func()
			req, done = cutAtStop(w, req, 0)
			defer done()
		}
		// The writer of this endpoint does not lead to the record of the
		// call.
		if rec, ok := r.Context().Value(recordKey{}).(*statusRecorder); ok {
			w = leftWriter{w, rec, service.Stopping(r.Context())}
		}
		l.read.ServeHTTP(w, req)
	})
}

// maxRunBody bounds the first line of the body of a call of Run, as
// service.Typed bounds the body of Spawn.
const maxRunBody = 1 << 20

// runCheck is the check of the body of Spawn, which Run applies to its
// body too, so that the two refuse the same bodies.
var runCheck = func() *jsonschema.Resolved {
	check, err := service.SchemaFor[runInput]().Resolve(nil)
	if err != nil {
		panic(fmt.Sprintf("linker: the schema of runInput: %v", err))
	}
	return check
}()

// run returns the handler of Run of TaskService for caller. See Run.
func (l *Linker) run(caller *child) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A Linker forwards a call of HTTP/2 to a server on HTTP/1.1: see
		// duplexHeader.
		// A caller that asks for the connection sends the object alone as its
		// body, and the input after the answer.
		asks := l.controls != "" && r.ProtoMajor == 1 && hop.Own(r.Context()).Get(attachHeader) == attachValue && r.ContentLength >= 0 && r.ContentLength <= maxRunBody+1
		if r.ProtoMajor != 2 && !asks && hop.Own(r.Context()).Get(duplexHeader) == "" {
			service.WriteError(w, service.Errorf(service.InvalidArgument, "Run takes HTTP/2 by prior knowledge alone: its body and its answer overlap; Spawn takes the same object as JSON on HTTP/1.1, starts the task, and answers with its id"))
			return
		}
		rc := http.NewResponseController(w)
		br := bufio.NewReader(r.Body)
		body, err := readFirstLine(br, maxRunBody)
		if err != nil {
			service.WriteError(w, service.Errorf(service.InvalidArgument, "the body cannot be read: its first line is the object that Spawn takes"))
			return
		}
		// Decode alone takes a null for a member that Spawn's schema refuses.
		var instance any
		if err := json.Unmarshal(body, &instance); err != nil {
			service.WriteError(w, service.Errorf(service.InvalidArgument, "the first line of the body does not fit the input of Spawn: %v", err))
			return
		}
		if err := runCheck.Validate(instance); err != nil {
			service.WriteError(w, service.Errorf(service.InvalidArgument, "the first line of the body does not fit the input of Spawn: %v", err))
			return
		}
		var in runInput
		if err := service.Decode(body, &in); err != nil {
			service.WriteError(w, err)
			return
		}
		if asks {
			readOut(br)
		}
		// The relay reads the caller's body through input.
		// The handler returns only after that read has stopped.
		ctx, cancel := context.WithCancel(r.Context())
		// A body that breaks says that the caller is gone. An HTTP/1.1
		// server does not end the context for that while the handler reads.
		input := &inputGate{src: br, lost: cancel}
		defer func() {
			cancel()
			input.stop()
			// A read of the caller's body that waits ends by a deadline
			// in the past.
			rc.SetReadDeadline(time.Unix(1, 0))
			input.wait()
		}()
		// The socket is made at the start, which knows the task's id, and made
		// anew at a second try of the start.
		// A tether with calls takes the caller's end from hand instead.
		var ln callerSocket
		var hand *handoff
		if l.controls != "" {
			hand = newHandoff()
			ln = hand
		}
		defer func() {
			if ln != nil {
				ln.Close()
			}
		}()
		c, err := l.runWith(ctx, caller, in, func(ctx context.Context, scope service.RealmPath, start runner.StartInput) error {
			if hand != nil {
				// The same path says to the tether that the caller's end comes
				// on the connection of its start.
				l.expect(start.ID, hand)
				start.Caller = start.CallsLinker
				return l.runner.Start(ctx, scope, start)
			}
			if ln != nil {
				ln.Close()
			}
			own, err := l.listenCaller(start.ID)
			if err != nil {
				return fmt.Errorf("the socket of the task %s cannot be made: %w", start.ID, err)
			}
			ln, start.Caller = own, own.Addr().String()
			return l.runner.Start(ctx, scope, start)
		})
		if err != nil {
			service.WriteError(w, err)
			return
		}
		// The watch of the task writes c.rec under l.mu when the task ends.
		l.mu.Lock()
		scope := scopeOf(caller, c)
		l.mu.Unlock()
		if asks {
			handed, ended := l.serveAsked(w, r, caller, c, scope, hand)
			if !handed && !ended {
				l.stopChild(context.WithoutCancel(r.Context()), c, scope, "its caller went")
			}
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set(TaskHeader, c.id)
		w.WriteHeader(http.StatusOK)
		rc.Flush()
		// The stop of the Linker cuts the answer as it cuts any relayed one.
		relayed, done := cutAtStop(w, r, relayStopGrace)
		defer done()
		defer context.AfterFunc(relayed.Context(), func() {
			if cutByStop(relayed.Context()) {
				cancel()
			}
		})()
		// ended is true when the task has ended: it exited, failed or was stopped, so that a Stop would add nothing.
		ended := false
		defer func() {
			// At the stop of the Linker the connection closes, and the task gets
			// SIGTERM from its tether: a Stop from here would hold the stop for
			// as long as the task takes to end.
			if !ended && !cutByStop(relayed.Context()) {
				// The call is over, so the stop has a context of its own.
				l.stopChild(context.WithoutCancel(r.Context()), c, scope, "its caller went")
			}
		}()
		// The state of the task, as Wait gives it, is the last frame.
		run, err := l.relayAttached(ctx, w, ln, input, scope, c)
		ended = runner.Ended(run.State)
		if err == nil {
			var status []byte
			status, err = l.statusOf(caller, c, run)
			if err == nil {
				err = service.WriteFrame(w, service.FrameStatus, status)
			}
			if err != nil {
				panic(http.ErrAbortHandler)
			}
		} else if service.WriteErrorFrame(w, err) != nil {
			panic(http.ErrAbortHandler)
		}
		if err := rc.Flush(); err != nil {
			panic(http.ErrAbortHandler)
		}
	})
}

// readFirstLine reads the bytes of br up to the first newline, or up to the
// end of the body, and fails when they are more than max.
func readFirstLine(br *bufio.Reader, max int) ([]byte, error) {
	var line []byte
	for {
		b, err := br.ReadByte()
		switch {
		case err == io.EOF:
			return line, nil
		case err != nil:
			return nil, err
		case b == '\n':
			return line, nil
		case len(line) == max:
			return nil, errors.New("the line is too long")
		}
		line = append(line, b)
	}
}

// inputGate is the caller's body as the request to the Runner reads it. stop
// ends every Read from now on, and wait returns when no Read is in progress.
// A Read that fails calls lost.
type inputGate struct {
	src  io.Reader
	lost func()

	mu      sync.Mutex
	reading sync.WaitGroup
	stopped bool
}

var errInputStopped = errors.New("the call ended")

func (g *inputGate) Read(p []byte) (int, error) {
	g.mu.Lock()
	if g.stopped {
		g.mu.Unlock()
		return 0, errInputStopped
	}
	g.reading.Add(1)
	g.mu.Unlock()
	defer g.reading.Done()
	n, err := g.src.Read(p)
	if err != nil && err != io.EOF {
		g.lost()
	}
	return n, err
}

func (g *inputGate) stop() {
	g.mu.Lock()
	g.stopped = true
	g.mu.Unlock()
}

func (g *inputGate) wait() { g.reading.Wait() }

// stopTask answers Stop of TaskService for caller.
func (l *Linker) stopTask(ctx context.Context, caller *child, ref, realm string) (stopOutput, error) {
	c, err := l.taskNamed(caller, ref, realm, true)
	if err != nil {
		return stopOutput{}, err
	}
	// The call is the client's, so it carries a scope of the client's.
	done, err := l.stopChild(ctx, c, scopeOf(caller, c), "stopped by "+caller.name())
	return stopOutput{Done: done}, err
}

// stopChild ends the task c for reason, and has the Runner stop it in scope. It
// reports whether the stop landed. When it did not, the Linker tries again in
// the background.
func (l *Linker) stopChild(ctx context.Context, c *child, scope service.RealmPath, reason string) (bool, error) {
	job, err := l.endTask(c, reason, nil, true, nil)
	if err != nil {
		return false, err
	}
	began := job != nil
	if !began {
		// The task ended already, or a stop of it began: the Runner says
		// whether every end landed. A stop that began clears stopPending
		// only when its own call returns, and this call can return first,
		// so this job holds those tasks too.
		job = &stopJob{c: c, pending: l.unlanded(c)}
	}
	done, err := l.tryStopTask(ctx, job, scope)
	if !done {
		if err != nil {
			l.log.Warn("the Runner did not stop a task; the Linker tries again", slog.String("realm", c.id), slog.Any("error", err))
		}
		// Only the call that began the stop tries again.
		l.mu.Lock()
		pending := began && len(job.pending) > 0
		l.mu.Unlock()
		if pending {
			l.retryStop(job, 1)
		}
	}
	return done, nil
}

// removeTask answers Remove of TaskService for caller.
func (l *Linker) removeTask(ctx context.Context, caller *child, ref, realm string) error {
	c, err := l.taskNamed(caller, ref, realm, true)
	if err != nil {
		return err
	}
	// The Runner's state decides, as it decides Wait: the watch can learn an
	// end after Wait gives it. A stop that has not landed leaves the task running there.
	//
	// end is the end that the span of the task's life states, when the
	// Linker has not seen the task end: the watch's event can come after
	// this call, and then finds the task gone. Do not let the span say
	// removed there: the task ended before, and the Runner says how.
	end := lostRun(c.id)
	run, err := l.getRun(ctx, scopeOf(caller, c), c.id, false)
	switch {
	case isNotFound(err):
		// The Runner holds nothing of it, and the removal lands.
	case err != nil:
		return err
	case !runner.Ended(run.State):
		return service.Errorf(service.InvalidArgument, "task %s has not ended", ref)
	default:
		end = run
	}
	job, err := l.beginCloseWith(c, "removed by "+caller.name(), true, &end, nil)
	if err != nil {
		return err
	}
	if job == nil {
		return noTask(ref)
	}
	if err := l.removeNow(ctx, job, scopeOf(caller, c)); err != nil {
		return service.Errorf(service.Unavailable, "the removal of task %s is recorded and has not landed", ref)
	}
	return nil
}
