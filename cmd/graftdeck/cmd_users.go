package main

import (
	"fmt"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/graftdeck/graftdeck/internal/config"
)

// cmdUsers manages accounts from the machine Graftdeck runs on: the way back in when nobody can sign in (a forgotten
// password, the only admin disabled). It works on the same file the panel uses, under its lock.
func cmdUsers(cfg config.Config, args []string) error {
	ids, err := openIdentity(cfg)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		args = []string{"list"}
	}
	find := func(email string) (string, error) {
		u, err := ids.UserByEmail(email)
		if err != nil {
			return "", fmt.Errorf("no account %s", email)
		}
		return u.ID, nil
	}
	switch args[0] {
	case "list":
		if ids.NeedsSetup() {
			fmt.Printf("No accounts yet: open %s and use the setup code in %s.\n", terminalField(cfg.Panel.PublicURL), terminalField(cfg.Panel.TokenFile))
			return nil
		}
		w := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
		fmt.Fprintln(w, "EMAIL\tNAME\tADMIN\tSTATE\tORGANIZATIONS")
		for _, u := range ids.Users() {
			var orgs []string
			for _, o := range ids.OrgsOf(u.ID) {
				orgs = append(orgs, o.Name+" ("+string(o.Role)+")")
			}
			state := "active"
			if u.Disabled {
				state = "disabled"
			}
			fmt.Fprintf(w, "%s\t%s\t%v\t%s\t%s\n", terminalField(u.Email), terminalField(u.Name), u.InstanceAdmin, state, terminalField(strings.Join(orgs, ", ")))
		}
		return w.Flush()
	case "reset":
		if len(args) < 2 {
			return fmt.Errorf("usage: users reset EMAIL")
		}
		id, err := find(args[1])
		if err != nil {
			return err
		}
		raw, err := ids.CreateReset(id)
		if err != nil {
			return err
		}
		fmt.Printf("Open this link within 24 hours to set a new password (one use):\n%s/#/reset/%s\n", cfg.Panel.PublicURL, raw)
		return nil
	case "admin":
		if len(args) < 3 || (args[2] != "on" && args[2] != "off") {
			return fmt.Errorf("usage: users admin EMAIL on|off")
		}
		id, err := find(args[1])
		if err != nil {
			return err
		}
		return ids.SetAdmin(id, args[2] == "on")
	case "enable", "disable":
		if len(args) < 2 {
			return fmt.Errorf("usage: users %s EMAIL", args[0])
		}
		id, err := find(args[1])
		if err != nil {
			return err
		}
		return ids.SetDisabled(id, args[0] == "disable")
	}
	return fmt.Errorf("unknown users command %q (list, reset, admin, enable, disable)", args[0])
}
