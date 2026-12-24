package cli

import (
	"fmt"
	"io"
	"slices"
	"strings"
)

// The verbs of volume are a plain mapping of the endpoints of sealab.volume.
// Each takes --realm, a realm that the caller made, and acts on the volumes
// that it owns; without it, new makes a volume of the caller's own realm, or
// of the host.

func volumeVerbs() []*verb {
	return []*verb{
		{command{noun: "volume", verb: "new", flags: map[string]kind{"dir": valueFlag}}, volumeNewHelp, volumeNew},
		{command{noun: "volume", verb: "list"}, volumeListHelp, volumeList},
		{command{noun: "volume", verb: "show"}, volumeShowHelp, volumeShow},
		{command{noun: "volume", verb: "remove"}, volumeRemoveHelp, volumeRemove},
	}
}

// heldVolume is a volume in an answer of sealab.volume.
type heldVolume struct {
	Name      string `json:"name"`
	Owner     string `json:"owner"`
	Directory string `json:"directory"`
	Realms    []struct {
		Realm string `json:"realm"`
		Name  string `json:"name"`
		Mode  string `json:"mode"`
		Part  string `json:"part"`
	} `json:"realms"`
}

// volumeName reads the one NAME of a verb that takes one.
func volumeName(c *client, a *args) (string, error) {
	if err := c.cmd.noRest(a); err != nil {
		return "", err
	}
	if len(a.pos) != 1 {
		return "", usagef("\"sealab %s\" takes one NAME", c.cmd.name())
	}
	return a.pos[0], nil
}

// volumeBody returns the body of a call about the volume name, with the member
// realm when --realm gave one, and directory when --dir did, also an empty one:
// that is a mistake for the service to refuse, and no wish for a fresh volume.
func volumeBody(a *args, name string) map[string]string {
	body := map[string]string{"name": name}
	if a.realm != "" {
		body["realm"] = a.realm
	}
	if dir, ok := a.vals["dir"]; ok {
		body["directory"] = dir
	}
	return body
}

func printVolume(w io.Writer, v *heldVolume) error {
	head := "volume " + v.Name + "\n"
	if v.Owner != "" {
		head += "owner " + v.Owner + "\n"
	}
	if v.Directory != "" {
		head += "directory " + v.Directory + "\n"
	}
	if _, err := fmt.Fprintf(w, "%s\n", head); err != nil {
		return err
	}
	var rows [][]string
	for _, r := range v.Realms {
		rows = append(rows, []string{r.Realm, r.Name, r.Mode, dash(r.Part)})
	}
	return table(w, 0, []string{"REALM", "NAME", "MODE", "PART"}, rows)
}

// volumeCall calls endpoint with the name, and prints the volume that it
// answers.
func volumeCall(c *client, a *args, endpoint string) error {
	name, err := volumeName(c, a)
	if err != nil {
		return err
	}
	var out heldVolume
	answer, err := c.call(volumeService, endpoint, volumeBody(a, name), &out)
	if err != nil {
		return err
	}
	return c.print(answer, func(w io.Writer) error { return printVolume(w, &out) })
}

func volumeNew(c *client, a *args) error  { return volumeCall(c, a, "New") }
func volumeShow(c *client, a *args) error { return volumeCall(c, a, "Show") }

func volumeList(c *client, a *args) error {
	if err := c.cmd.noRest(a); err != nil {
		return err
	}
	if len(a.pos) > 0 {
		return usagef("\"sealab volume list\" takes no argument")
	}
	body := map[string]string{}
	if a.realm != "" {
		body["realm"] = a.realm
	}
	var out struct {
		Volumes []heldVolume `json:"volumes"`
	}
	answer, err := c.call(volumeService, "List", body, &out)
	if err != nil {
		return err
	}
	return c.print(answer, func(w io.Writer) error {
		head := []string{"VOLUME", "OWNER", "REALMS"}
		// Only the host reads a directory, and only of some volumes.
		dirs := slices.ContainsFunc(out.Volumes, func(v heldVolume) bool { return v.Directory != "" })
		if dirs {
			head = append(head, "DIRECTORY")
		}
		var rows [][]string
		for _, v := range out.Volumes {
			var realms []string
			for _, r := range v.Realms {
				realms = append(realms, r.Realm)
			}
			row := []string{v.Name, dash(v.Owner), dash(strings.Join(realms, ","))}
			if dirs {
				row = append(row, dash(v.Directory))
			}
			rows = append(rows, row)
		}
		return table(w, columnsOf(w), head, rows)
	})
}

func volumeRemove(c *client, a *args) error {
	name, err := volumeName(c, a)
	if err != nil {
		return err
	}
	answer, err := c.call(volumeService, "Remove", volumeBody(a, name), nil)
	if err != nil {
		return err
	}
	return c.print(answer, func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "volume %s removed\n", name)
		return err
	})
}
