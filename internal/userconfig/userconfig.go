// Package userconfig reads and changes the settings that one person keeps for
// the jaws command, in named profiles. It holds no secrets and contacts nothing.
package userconfig

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// The settings of a profile, as the file and jaws configure name them.
const (
	BeaconURL  = "beacon_url"
	AWSProfile = "aws_profile"
)

var (
	profileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	fileSchema  = &hcl.BodySchema{Blocks: []hcl.BlockHeaderSchema{{Type: "profile", LabelNames: []string{"name"}}}}
	blockSchema = &hcl.BodySchema{Attributes: []hcl.AttributeSchema{{Name: BeaconURL}, {Name: AWSProfile}}}
)

// Profile names a Beacon and the AWS profile that signs requests to it. Either
// may be empty.
type Profile struct{ Name, BeaconURL, AWSProfile string }

// File is a valid configuration file, with its profiles in written order.
type File struct {
	Path     string
	Profiles []Profile
}

// Profile finds a profile by name.
func (f File) Profile(name string) (Profile, bool) {
	for _, p := range f.Profiles {
		if p.Name == name {
			return p, true
		}
	}
	return Profile{}, false
}

// ValidName reports whether a profile can have this name.
func ValidName(name string) bool { return profileName.MatchString(name) }

// Path is where the file belongs. It is explicit when JAWS_CONFIG_FILE names it.
func Path() (path string, explicit bool, err error) {
	if path = os.Getenv("JAWS_CONFIG_FILE"); path != "" {
		return path, true, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", false, err
	}
	return filepath.Join(home, ".jaws", "config.hcl"), false, nil
}

// Load reads the file and refuses anything in it that it does not know.
func Load(path string) (File, error) {
	source, err := os.ReadFile(path)
	if err != nil {
		return File{}, err
	}
	return parse(path, source)
}

func parse(path string, source []byte) (File, error) {
	file, diags := hclsyntax.ParseConfig(source, path, hcl.InitialPos)
	if diags.HasErrors() {
		return File{}, problem(path, diags)
	}
	content, diags := file.Body.Content(fileSchema)
	if diags.HasErrors() {
		return File{}, problem(path, diags)
	}
	f := File{Path: path}
	for _, block := range content.Blocks {
		p := Profile{Name: block.Labels[0]}
		at := func(r hcl.Range, format string, args ...any) error {
			return fmt.Errorf("%s:%d: profile %q: %s", path, r.Start.Line, p.Name, fmt.Sprintf(format, args...))
		}
		if !ValidName(p.Name) {
			return File{}, at(block.DefRange, "use letters, digits, dots, dashes and underscores in a name, and start with a letter or digit")
		}
		if _, exists := f.Profile(p.Name); exists {
			return File{}, at(block.DefRange, "declared twice")
		}
		body, diags := block.Body.Content(blockSchema)
		if diags.HasErrors() {
			return File{}, problem(path, diags)
		}
		for _, key := range []string{BeaconURL, AWSProfile} {
			attribute := body.Attributes[key]
			if attribute == nil {
				continue
			}
			value, diags := attribute.Expr.Value(nil)
			if diags.HasErrors() {
				return File{}, problem(path, diags)
			}
			if value.IsNull() || !value.IsKnown() || value.Type() != cty.String {
				return File{}, at(attribute.Range, "%s must be a string", key)
			}
			if err := check(key, value.AsString()); err != nil {
				return File{}, at(attribute.Range, "%s %v", key, err)
			}
			if key == BeaconURL {
				p.BeaconURL = value.AsString()
			} else {
				p.AWSProfile = value.AsString()
			}
		}
		f.Profiles = append(f.Profiles, p)
	}
	return f, nil
}

// check tests one value. Its error reads on from the name of the setting.
func check(key, value string) error {
	if key == BeaconURL {
		_, _, err := ParseAddress(value)
		return err
	}
	if strings.TrimSpace(value) == "" || strings.ContainsFunc(value, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return errors.New("must be the name of an AWS profile")
	}
	return nil
}

// problem reports the first error the way other JAWS files do.
func problem(path string, diags hcl.Diagnostics) error {
	for _, d := range diags {
		if d.Severity != hcl.DiagError {
			continue
		}
		line := 1
		if d.Subject != nil {
			line = d.Subject.Start.Line
		}
		return fmt.Errorf("%s:%d: %s: %s", path, line, d.Summary, d.Detail)
	}
	return nil
}
