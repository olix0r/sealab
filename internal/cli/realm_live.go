package cli

import (
	"cmp"
	"slices"
	"strings"

	"tangled.org/olix0r.net/sealab/internal/find"
	"tangled.org/olix0r.net/sealab/internal/linker"
)

// liveInside reads the inside of the caller's realm in the form of a text, what
// Show gives of the daemons of each realm, and the inward names of the caller's
// realm with the empty target that no live daemon and no live task serves, which are no part of
// the text. It calls List and Show of /sys/realm alone. A word of an image, a
// network or a device that Show gives no source word for has the source "",
// and so has the image of a daemon with no word. The last list holds each name
// that the caller's realm holds.
func (c *client) liveInside() (*realmText, map[string]map[string]daemonOut, []string, []string, error) {
	var own realmOut
	if _, err := c.call(realmService, "Show", struct{}{}, &own); err != nil {
		return nil, nil, nil, nil, err
	}
	bind, unserved := inwardNames(&own)
	t := &realmText{Protocol: linker.RealmProtocol, Volumes: slices.Sorted(slices.Values(own.Owned)), Bind: bind, Realms: map[string]statedRealm{}, under: own.Sandbox}
	var list struct {
		Realms []realmEntry `json:"realms"`
	}
	if _, err := c.call(realmService, "List", struct{}{}, &list); err != nil {
		return nil, nil, nil, nil, err
	}
	daemons := map[string]map[string]daemonOut{}
	for _, e := range list.Realms {
		if strings.Contains(e.Name, "/") {
			continue
		}
		var out realmOut
		if _, err := c.call(realmService, "Show", map[string]string{"realm": e.Name}, &out); err != nil {
			return nil, nil, nil, nil, err
		}
		t.Realms[e.Name] = stated(&out, t.under)
		daemons[e.Name] = map[string]daemonOut{}
		for _, d := range out.Daemons {
			daemons[e.Name][d.Name] = d
		}
	}
	var held []string
	for _, s := range own.Services {
		held = append(held, find.URL(s.Name))
	}
	return t, daemons, unserved, held, nil
}

// inwardNames returns the inward names in the answer of Show about the caller's
// own realm, each with its path, and those with the empty target that no live
// daemon and no live task serves. Of the names of that realm, the inward names
// alone have a source.
func inwardNames(own *realmOut) (map[string]string, []string) {
	bind := map[string]string{}
	var unserved []string
	for _, s := range own.Services {
		switch s.Source {
		case "":
		case linker.NothingServes:
			unserved = append(unserved, s.Name)
		default:
			bind[s.Name] = s.Source
		}
	}
	return bind, unserved
}

// stated writes the answer of Show about a realm directly below the caller's
// as the members of a text. under says that the caller's realm is under
// sandbox: Show then says sandbox of each realm below, whatever its own
// member, and the members have none.
func stated(r *realmOut, under bool) statedRealm {
	out := statedRealm{
		members: members{
			Bind: map[string]string{}, Images: map[string]string{}, Networks: map[string]string{}, Devices: map[string]string{}, Tethers: map[string]string{},
			Env: r.Env, Workdir: r.Workdir, MemoryMax: r.MemoryMax, ProcessesMax: r.ProcessesMax, CPUMax: r.CPUMax, LiveMax: r.LiveMax, Sandbox: r.Sandbox && !under,
		},
		Daemons: map[string]daemonMembers{},
	}
	// A served name and an inward name of the realm have no given: no maker
	// gives them.
	for _, s := range r.Services {
		if s.Given != "" {
			out.Bind[s.Name] = s.Given
		}
	}
	for _, i := range r.Images {
		out.Images[i.Image] = i.Given
	}
	for _, n := range r.Networks {
		out.Networks[n.Network] = n.Given
	}
	for _, d := range r.Devices {
		out.Devices[d.Device] = d.Given
	}
	// Each entry that one bind gives has the whole bind, so the text takes it
	// once, and a prefix stays a prefix.
	for _, i := range r.Tethers {
		if name, source, ok := strings.Cut(i.Given, "="); ok {
			out.Tethers[name] = source
		}
	}
	for _, v := range slices.SortedFunc(slices.Values(r.Volumes), func(a, b volumeOut) int { return cmp.Compare(a.Name, b.Name) }) {
		out.Volumes = append(out.Volumes, v.Given)
	}
	for _, d := range r.Daemons {
		out.Daemons[d.Name] = d.members()
	}
	return out
}

// members writes a daemon that Show gave as the members of NewDaemon.
func (d *daemonOut) members() daemonMembers {
	return daemonMembers{Image: d.Word, Args: d.Args, Network: d.Network, Devices: slices.Sorted(slices.Values(d.Devices)),
		Env: d.Env, Workdir: d.Workdir, Serve: slices.Sorted(slices.Values(d.Serve)), Local: d.Local, Cron: d.Cron}
}
