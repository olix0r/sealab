package top

import "testing"

// The column IMAGE holds the word of the image of a task and of a daemon,
// and "-" for one whose image the lists do not say.
func TestTheTreeNamesTheImageOfALine(t *testing.T) {
	h := netHost()
	h.tasks = `{"tasks":[{"id":"tttt0001","realm":"team","label":"on","state":"running","network":"inet","image":"localhost/sealab-work-claude:dev","word":"claude"},{"id":"tttt0002","realm":"team","label":"off","state":"running"}],
	 "daemons":[{"id":"dddd0001","name":"bot","realm":"team","state":"stopped","image":"localhost/sealab-svc-bsky:dev","word":"svc"}]}`
	sim, _ := topScreen(t, serveHost(t, h), 160)
	for name, want := range map[string][]string{
		"tttt0001   on":  {"run", "claude", "task", "inet"},
		"tttt0002   off": {"run", "-", "task", "-"},
		"dddd0001   bot": {"stop", "svc", "daemon", "-"},
	} {
		wantCells(t, sim, name, want...)
	}
}
