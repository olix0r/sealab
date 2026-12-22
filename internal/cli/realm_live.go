package cli

import (
	"cmp"
	"slices"
	"strings"

	"sealab/internal/linker"
)

// liveInside reads the inside of the caller's realm in the form of a text, the
// daemons of each realm that are stopped, and the inward names of the caller's
// realm with the empty target that no live daemon serves, which are no part of
// the text. It calls List and Show of sealab.realm alone. A word of an image, a
// network or a device that Show gives no source word for has the source "",
// and so has the image of a daemon with no word.
func (c *client) liveInside() (*realmText, map[string]map[string]bool, []string, error) {
	var own realmOut
	if _, err := c.call(realmService, "Show", struct{}{}, &own); err != nil {
		return nil, nil, nil, err
	}
	t := &realmText{Protocol: linker.RealmProtocol, Volumes: slices.Sorted(slices.Values(own.Owned)), Bind: map[string]string{}, Realms: map[string]statedRealm{}}
	// Of the names of the caller's realm, the inward names alone have a source.
	var unserved []string
	for _, s := range own.Services {
		switch s.Source {
		case "":
		case linker.NothingServes:
			unserved = append(unserved, s.Name)
		default:
			t.Bind[s.Name] = s.Source
		}
	}
	var list struct {
		Realms []realmEntry `json:"realms"`
	}
	if _, err := c.call(realmService, "List", struct{}{}, &list); err != nil {
		return nil, nil, nil, err
	}
	stopped := map[string]map[string]bool{}
	for _, e := range list.Realms {
		if strings.Contains(e.Name, "/") {
			continue
		}
		var out realmOut
		if _, err := c.call(realmService, "Show", map[string]string{"realm": e.Name}, &out); err != nil {
			return nil, nil, nil, err
		}
		t.Realms[e.Name] = stated(&out)
		stopped[e.Name] = map[string]bool{}
		for _, d := range out.Daemons {
			stopped[e.Name][d.Name] = d.State == "stopped"
		}
	}
	return t, stopped, unserved, nil
}

// stated writes the answer of Show about a realm directly below the caller's
// as the members of a text.
func stated(r *realmOut) statedRealm {
	out := statedRealm{
		members: members{
			Bind: map[string]string{}, Images: map[string]string{}, Networks: map[string]string{}, Devices: map[string]string{},
			Env: r.Env, Workdir: r.Workdir, MemoryMax: r.MemoryMax, ProcessesMax: r.ProcessesMax, CPUMax: r.CPUMax,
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
	for _, v := range slices.SortedFunc(slices.Values(r.Volumes), func(a, b volumeOut) int { return cmp.Compare(a.Name, b.Name) }) {
		out.Volumes = append(out.Volumes, v.Given)
	}
	for _, d := range r.Daemons {
		out.Daemons[d.Name] = daemonMembers{Image: d.Word, Args: d.Args, Network: d.Network, Devices: slices.Sorted(slices.Values(d.Devices)),
			Env: d.Env, Workdir: d.Workdir, Serve: slices.Sorted(slices.Values(d.Serve)), Cron: d.Cron}
	}
	return out
}
