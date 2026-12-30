package cli

import (
	"reflect"
	"testing"
)

// eachMember runs f once for each field of T, with a T whose only field that is
// not zero is that one. realm apply reads a text's members by reflection, and
// what reads them after it names each by hand.
func eachMember[T any](t *testing.T, f func(t *testing.T, one T)) {
	t.Helper()
	typ := reflect.TypeFor[T]()
	for i := range typ.NumField() {
		field := typ.Field(i)
		t.Run(field.Name, func(t *testing.T) {
			var one T
			switch p := reflect.ValueOf(&one).Elem().Field(i).Addr().Interface().(type) {
			case *map[string]string:
				*p = map[string]string{"x": "y"}
			case *[]string:
				*p = []string{"x"}
			case *string:
				*p = "x"
			case *bool:
				*p = true
			case *uint64:
				*p = 1
			default:
				t.Fatalf("%s.%s: this test sets no value of the type %s", typ.Name(), field.Name, field.Type)
			}
			f(t, one)
		})
	}
}

func TestEveryMemberOfARealmMakesADifference(t *testing.T) {
	eachMember(t, func(t *testing.T, m members) {
		if len(realmDifferences(statedRealm{members: m}, statedRealm{}, false)) == 0 {
			t.Errorf("realmDifferences finds none for %+v", m)
		}
	})
}

func TestEveryMemberOfADaemonMakesADifference(t *testing.T) {
	eachMember(t, func(t *testing.T, m daemonMembers) {
		if len(daemonDifferences(m, daemonMembers{})) == 0 {
			t.Errorf("daemonDifferences finds none for %+v", m)
		}
	})
}

func TestARealmWithOneMemberIsNotEmpty(t *testing.T) {
	eachMember(t, func(t *testing.T, m members) {
		if m.empty() {
			t.Errorf("empty() is true for %+v", m)
		}
	})
}
