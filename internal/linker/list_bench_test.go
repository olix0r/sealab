package linker

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
)

// BenchmarkList measures List of RealmService for 40 realms of 60 names each,
// directly below the root and two realms further down: the whole listing, and
// the part of it that holds Linker.mu.
func BenchmarkList(b *testing.B) {
	for _, x := range []struct {
		name  string
		above []string
	}{{"flat", nil}, {"deep", []string{"p", "p/q"}}} {
		b.Run(x.name, func(b *testing.B) { benchmarkList(b, x.above) })
	}
}

// benchmarkList measures List for the realms of above, each directly below the
// one before, and 40 realms below the last, all with the same 60 names.
func benchmarkList(b *testing.B, above []string) {
	temp := func() string {
		dir, err := os.MkdirTemp("", "sl")
		if err != nil {
			b.Fatal(err)
		}
		b.Cleanup(func() { os.RemoveAll(dir) })
		return dir
	}
	state := temp()
	if err := writeRootRecord(state, rootRecord); err != nil {
		b.Fatal(err)
	}
	l, err := New(Config{Services: testTable(), Read: outputStandIn(), Runner: newFakeRunner(), RealmDir: temp(), SocketDir: temp(), StateDir: state, noWatch: true})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { l.Close() })
	lent, held := make([]string, 60), make([]string, 60)
	for i := range lent {
		lent[i] = fmt.Sprintf(`"n%02d":%q`, i, serviceA)
		held[i] = fmt.Sprintf(`"n%02d":"n%02d"`, i, i)
	}
	root := rootCaller(l)
	made := func(name string, bind []string) {
		body := fmt.Sprintf(`{"name":%q,"bind":{%s}}`, name, strings.Join(bind, ","))
		if a, err := root("POST", realmSvc+"/New", body); err != nil || a.status != 200 {
			b.Fatalf("New %s: %d %s %v", body, a.status, a.body, err)
		}
	}
	bind, prefix := lent, ""
	for _, name := range above {
		made(name, bind)
		bind, prefix = held, name+"/"
	}
	for i := range 40 {
		made(fmt.Sprintf("%sr%02d", prefix, i), bind)
	}
	b.Run("call", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			out, err := l.listRealms(context.Background(), nil, false)
			if err != nil {
				b.Fatal(err)
			}
			if len(out.Realms) != 40+len(above) || out.Realms[0].Services[0].To != "/"+serviceA {
				b.Fatalf("the listing is not the realms: %d", len(out.Realms))
			}
		}
	})
	b.Run("locked", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			l.mu.Lock()
			out, _ := l.realmEntriesLocked(nil, nil)
			l.mu.Unlock()
			if len(out) != 40+len(above) {
				b.Fatalf("the listing is not the realms: %d", len(out))
			}
		}
	})
}
