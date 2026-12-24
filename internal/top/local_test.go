package top

import (
	"reflect"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/rex/rextest"
)

// A daemon whose names are local has no bind of them in its realm: d opens its
// task for a name whose source names it, and for no other name of the realm
// that is spelled alike.
func TestDOpensALocalDaemonOnlyForASourceThatNamesIt(t *testing.T) {
	for what, c := range map[string]struct {
		entry string
		opens bool
	}{
		"a bind of the maker": {`{"name":"/other"}`, false},
		"a bind to ./other":   {`{"name":"/other","source":"./other"}`, true},
	} {
		t.Run(what, func(t *testing.T) {
			h := serviceHost()
			h.realmShow = func(id string) (int, string) {
				return 200, `{"id":"` + id + `","name":"team","services":[` + c.entry + `]}`
			}
			h.tasks = strings.Replace(fourTasks, "]}", `],"daemons":[{"id":"dddd0001","name":"web","realm":"team","state":"running","serve":["other"],"local":true,"task":"tttt0009"}]}`, 1)
			s := rextest.New(t, "")
			socket := serveHost(t, h)
			view := rex.View{Kind: rex.Service, ID: "other", Realm: "rrrr0001"}
			sim, _ := sizedView(t, socket, view, 140, 30, WithRex(stubRex(t, s, socket)))
			wait(t, sim, "service   other")
			wait(t, sim, "protocol  ")
			rune_(sim, 'd')
			if !c.opens {
				wait(t, sim, "no daemon and no task of this realm serves other")
				return
			}
			waitFor(t, "the call", func() bool { return len(s.Calls()) == 1 })
			if got, want := s.Calls()[0], open(socket, "below", ownBlock, "tttt0009"); !reflect.DeepEqual(got, want) {
				t.Errorf("rex got\n%q\nwant\n%q", got, want)
			}
		})
	}
}

// The detail of a daemon and the line of one in the view of a realm show a
// local name as ./NAME.
func TestALocalNameOfADaemonShowsWithItsPath(t *testing.T) {
	d := daemon{State: "running", Serve: []string{"inbox", "admin"}, Local: true}
	if got, want := d.detail(d.NextAt), "running, serve ./inbox, ./admin"; got != want {
		t.Errorf("the detail is %q, want %q", got, want)
	}
	r := realmShow{Daemons: []holdDaemon{{Name: "web", State: "running", Serve: []string{"inbox"}, Local: true}}}
	sections := r.holds()
	rows := sections[len(sections)-1].rows
	if len(rows) != 1 || rows[0].cells[len(rows[0].cells)-1] != "./inbox" {
		t.Errorf("the daemons are %+v", rows)
	}
}
