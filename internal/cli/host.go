package cli

import (
	"encoding/json"
	"io"

	"tangled.org/olix0r.net/sealab/internal/host"
)

// The verbs of host act on the host's side, and on no realm. host unit prints:
// it asks no socket, writes no file, keeps no state and calls no systemctl.
// install.go holds the verbs that set the host up.

func hostVerbs() []*verb {
	return []*verb{
		{command{noun: "host", verb: "unit", flags: map[string]kind{"image": valueFlag, "also": valueFlag, "calls": valueFlag, "secret": valueFlag, "network": boolFlag, "host-network": boolFlag, "state": boolFlag, "gpu": boolFlag, "data": valueFlag}, hints: map[string]string{"realm": "a unit runs a service of the host, outside every realm"}}, hostUnitHelp, hostUnit},
	}
}

// hostUnit prints the unit of the arguments. Every argument after the first
// "--" is the program's, also one that reads as a flag of this command.
func hostUnit(c *client, a *args) error {
	switch {
	case len(a.pos) != 1:
		return usagef("\"sealab host unit\" takes one NAME")
	case a.vals["image"] == "":
		return usagef("\"sealab host unit\" needs --image")
	}
	program := a.rest
	if program == nil {
		program = []string{}
	}
	unit, err := host.Unit(host.UnitSpec{Name: a.pos[0], Also: a.vals["also"], Calls: a.vals["calls"], Image: a.vals["image"], Secret: a.vals["secret"], Network: a.bools["network"], HostNetwork: a.bools["host-network"], State: a.bools["state"], GPU: a.bools["gpu"], Data: a.vals["data"], Args: program, Programs: host.ProgramDir(installRoot)})
	if err != nil {
		return usagef("%v", err)
	}
	if c.json {
		b, _ := json.Marshal(struct {
			Name string `json:"name"`
			File string `json:"file"`
			Unit string `json:"unit"`
		}{a.pos[0], "sealab-svc-" + a.pos[0] + ".container", unit})
		return c.write(printRaw(c.stdout, b))
	}
	_, err = io.WriteString(c.stdout, unit)
	return c.write(err)
}
