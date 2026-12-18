package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"text/tabwriter"

	"github.com/Jaws-Platform/core/internal/userconfig"
)

const configureUsage = `Usage: jaws configure [--profile NAME]
       jaws configure set <beacon_url|aws_profile> VALUE [--profile NAME]
       jaws configure unset <beacon_url|aws_profile> [--profile NAME]
       jaws configure list [--profile NAME]
       jaws configure profiles

Saves the Beacon address, and the AWS profile that signs requests to it, for jaws beacon.
Without a subcommand, it asks for both. list shows the values in use and where each comes from.

The profile is --profile, else JAWS_PROFILE, else "default". The file is ~/.jaws/config.hcl,
or the one that JAWS_CONFIG_FILE names. It holds no secrets, and nothing here contacts Beacon or AWS.`

// runConfigure keeps the settings of jaws beacon in the user's own file.
func runConfigure(args []string, in io.Reader, out, stderr io.Writer) int {
	err := configureCommand(args, in, out, stderr)
	switch {
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprintln(out, configureUsage)
		return 0
	case err != nil:
		fmt.Fprintf(stderr, "configure failed: %v\n", err)
		return 2
	}
	return 0
}

func configureCommand(args []string, in io.Reader, out, stderr io.Writer) error {
	f := flag.NewFlagSet("jaws configure", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.Usage = func() {}
	var chosen beaconFlags
	requiredValue(f, "profile", "", &chosen.profile)
	// The flag package stops at the first word, and the flag may follow it.
	var words []string
	for {
		if err := f.Parse(args); err != nil {
			return err
		}
		if f.NArg() == 0 {
			break
		}
		words = append(words, f.Arg(0))
		args = f.Args()[1:]
	}
	command := ""
	if len(words) > 0 {
		command, words = words[0], words[1:]
	}
	wanted, known := map[string]int{"": 0, "help": 0, "set": 2, "unset": 1, "list": 0, "profiles": 0}[command]
	switch {
	case command == "help":
		return flag.ErrHelp
	case !known:
		return fmt.Errorf("unknown subcommand %q. Run jaws configure --help", command)
	case len(words) != wanted:
		return fmt.Errorf("%s takes %d arguments. Run jaws configure --help", strings.TrimSpace("configure "+command), wanted)
	case command == "list":
		return listSettings(chosen, out)
	}

	path, explicit, err := userconfig.Path()
	if err != nil {
		return err
	}
	file, err := userconfig.Load(path)
	missing := errors.Is(err, fs.ErrNotExist)
	switch {
	case missing && explicit && (command == "profiles" || command == "unset"):
		return missingConfigFile(path)
	case err != nil && !missing:
		return err
	}
	if command == "profiles" {
		for _, p := range file.Profiles {
			fmt.Fprintln(out, p.Name)
		}
		if len(file.Profiles) == 0 {
			fmt.Fprintln(stderr, "No profiles yet. Run jaws configure to save one.")
		}
		return nil
	}

	name := chosen.profileSetting().value
	if !userconfig.ValidName(name) {
		return fmt.Errorf("%q cannot be the name of a profile", name)
	}
	current, exists := file.Profile(name)
	var changes map[string]string
	switch command {
	case "set":
		if words[1] == "" {
			return errors.New("set needs a value. To remove one, use jaws configure unset")
		}
		changes = map[string]string{words[0]: words[1]}
	case "unset":
		if !exists {
			return fmt.Errorf("no profile %q in %s", name, path)
		}
		changes = map[string]string{words[0]: ""}
	default:
		fmt.Fprintf(out, "Profile %q in %s\nPress Enter to keep a value, or type - to remove it.\n", name, path)
		if changes, err = askSettings(in, out, current); err != nil {
			return err
		}
		if len(changes) == 0 {
			fmt.Fprintln(out, "Nothing changed.")
			return nil
		}
	}
	if err := userconfig.Update(path, name, changes); err != nil {
		return err
	}
	fmt.Fprintf(out, "Saved profile %q in %s\n", name, path)
	return nil
}

func askSettings(in io.Reader, out io.Writer, current userconfig.Profile) (map[string]string, error) {
	lines := bufio.NewReader(in)
	changes := map[string]string{}
	for _, question := range []struct{ key, label, current string }{
		{userconfig.BeaconURL, "Beacon address", current.BeaconURL},
		{userconfig.AWSProfile, "AWS profile", current.AWSProfile},
	} {
		shown := question.current
		if shown == "" {
			shown = "none"
		}
		fmt.Fprintf(out, "%s [%s]: ", question.label, shown)
		line, err := lines.ReadString('\n')
		answer := strings.TrimSpace(line)
		if err != nil && answer == "" {
			fmt.Fprintln(out)
			if errors.Is(err, io.EOF) {
				return nil, errors.New("the input ended before the last answer. Nothing was saved")
			}
			return nil, err
		}
		switch answer {
		case "":
		case "-":
			changes[question.key] = ""
		default:
			changes[question.key] = answer
		}
	}
	return changes, nil
}

func listSettings(chosen beaconFlags, out io.Writer) error {
	s, err := chosen.settings(true)
	if err != nil {
		return err
	}
	table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "SETTING\tVALUE\tSOURCE")
	for _, row := range []struct {
		name string
		setting
	}{{"profile", s.profile}, {userconfig.BeaconURL, s.url}, {userconfig.AWSProfile, s.awsProfile}} {
		if row.value == "" {
			row.value = "-"
		}
		if row.source == "" {
			row.source = "not set"
		}
		fmt.Fprintf(table, "%s\t%s\t%s\n", row.name, row.value, row.source)
	}
	return table.Flush()
}
