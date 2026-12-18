package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Jaws-Platform/contract/examples"
	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/workload/awsorganization"
	"github.com/Jaws-Platform/core/internal/workload/contacts"
)

func TestContactPreview(t *testing.T) {
	const (
		owner     = "111111111111"
		dev       = "222222222222"
		prod      = "333333333333"
		root      = "r-test"
		workloads = "ou-test-00000001"
		research  = "ou-test-00000002"
	)
	dir := filepath.Join(t.TempDir(), "owner")
	must(t, os.Mkdir(dir, 0700))
	platform := filepath.Join(dir, "platform.hcl")
	bindingPath := filepath.Join(dir, "binding.json")
	binding := contacts.Binding{
		OrganizationID: "o-1234567890", OrganizationAlias: "example", ManagementID: owner,
		Region: "us-east-1", ReaderRoleARN: "arn:aws:iam::" + owner + ":role/ContactsPreviewReader",
		Accounts:  map[string]string{"owner": owner, "dev": dev, "prod": prod},
		Ownership: map[string]map[config.ContactRole]string{prod: {config.Operations: "jaws", config.Billing: "v1"}},
	}
	raw, err := json.Marshal(binding)
	must(t, err)
	must(t, os.WriteFile(bindingPath, raw, 0600))
	example, err := fs.ReadFile(examples.Files(), "platform/platform.hcl")
	must(t, err)
	header, _, _ := strings.Cut(string(example), "\n")
	base := header + `
registries = ["contacts"]
project "example" {
  repository = "https://git.example.org/work/example"
}
account "owner" {
  aws_account_id = "111111111111"
  contacts = "inherit"
}
account "dev" {
  aws_account_id = "222222222222"
  environment = "dev"
}
application "research" {
  region = "us-west-2"
  environments = { dev = "dev", prod = "prod" }
}
account "prod" {
  aws_account_id = "333333333333"
  environment = "prod"
  unmanaged_contacts = ["operations"]
  contacts = { billing = {
    name = "Production Billing"
    title = "Finance"
    email = "prod-finance@example.org"
    phone = "+1 202 555 0101"
  } }
}
organization "example" {
  accounts = ["owner"]
  primary_contact = "office"
  contacts = { billing = "finance", operations = "finance" }
  ou "Workloads" {
    contacts = { security = "finance" }
    ou "Research" {
      applications = ["research"]
      contacts = { operations = "research-operations" }
    }
  }
}
`
	must(t, os.Mkdir(filepath.Join(dir, "registries"), 0700))
	write(t, filepath.Join(dir, "registries", "contacts.hcl"), `
primary_contact "office" {
  full_name = "Example Office"
  phone = "+1 202 555 0100"
  address = {
    line1 = "1 Example Street"
    city = "Denver"
    country_code = "US"
    postal_code = "80202"
    state_or_region = "CO"
  }
}
alternate_contact "finance" {
  name = "Example Finance"
  title = "Finance"
  email = "finance@example.org"
  phone = "+1 202 555 0101"
}
alternate_contact "research-operations" {
  name = "Example Research"
  title = "Operations"
  email = "research@example.org"
  phone = "+1 202 555 0102"
}
`)
	actual := awsorganization.Snapshot{
		OrganizationID: binding.OrganizationID, ManagementID: owner, RootID: root,
		Accounts: map[string]awsorganization.Account{
			owner: {State: "ACTIVE", Ancestors: []string{root}},
			dev:   {State: "ACTIVE", Ancestors: []string{root, workloads, research}},
			prod:  {State: "ACTIVE", Ancestors: []string{root, workloads, research}},
		},
		OUs: map[string]awsorganization.OU{
			workloads: {ParentID: root, Name: "Workloads"}, research: {ParentID: workloads, Name: "Research"},
		},
	}
	primary := config.ContactFields{"full_name": "Example Office", "phone": "+1 202 555 0100",
		"address.line1": "1 Example Street", "address.line2": "Old suite", "address.city": "Denver",
		"address.country_code": "US", "address.postal_code": "80202", "address.state_or_region": "CO"}
	finance := config.ContactFields{"name": "Example Finance", "title": "Finance", "email": "finance@example.org", "phone": "+1 202 555 0101"}
	current := contacts.Observed{}
	for _, id := range []string{dev, prod, owner} {
		current[id] = map[config.ContactRole]config.ContactFields{
			config.Primary: primary, config.Billing: finance, config.Security: nil, config.Operations: finance,
		}
	}
	var observations int
	observe := func(context.Context, string, contacts.Binding, config.WorkforcePolicy) (awsorganization.Snapshot, contacts.Observed, error) {
		observations++
		return actual, current, nil
	}
	var runs int
	run := func(hcl, expected string) (contacts.Preview, error) {
		t.Helper()
		write(t, platform, hcl)
		runs++
		out := filepath.Join(dir, fmt.Sprintf("report-%d.json", runs))
		var stdout, stderr bytes.Buffer
		args := []string{"preview", "--platform", platform, "--out", out, "--owner-binding", bindingPath, "--reader-aws-profile", "test"}
		if expected != "" {
			args = append(args, "--expect-observation", expected)
		}
		err := runContacts(t.Context(), args, &stdout, &stderr, observe)
		if stdout.Len()+stderr.Len() != 0 {
			t.Fatal("contact data should go only to the private report")
		}
		if err != nil {
			if _, statErr := os.Stat(out); !os.IsNotExist(statErr) {
				t.Fatal("rejected preview left a report")
			}
			return contacts.Preview{}, err
		}
		stat, err := os.Stat(out)
		must(t, err)
		if stat.Mode().Perm() != 0600 {
			t.Fatalf("report mode = %o", stat.Mode().Perm())
		}
		var report contacts.Preview
		must(t, json.Unmarshal([]byte(read(t, out)), &report))
		return report, nil
	}
	get := func(report contacts.Preview, alias string, role config.ContactRole) contacts.ContactPreview {
		t.Helper()
		for _, a := range report.Accounts {
			for _, c := range a.Contacts {
				if a.Alias == alias && c.Role == role {
					return c
				}
			}
		}
		t.Fatalf("no %s result for %s", role, alias)
		return contacts.ContactPreview{}
	}
	write(t, platform, base)
	_, err = config.LoadPlatform(platform)
	must(t, err)
	r, err := run(base, "")
	must(t, err)
	if len(r.Accounts) != 3 || r.Observation == "" {
		t.Fatal("expected all registered accounts and an observation fingerprint")
	}
	for _, check := range []struct {
		alias                           string
		role                            config.ContactRole
		source, email, ownership, write string
	}{
		{"dev", config.Billing, "organization.example.contacts.billing", "finance@example.org", "adopt", "none"},
		{"dev", config.Security, "organization.example.ou.Workloads.contacts.security", "finance@example.org", "unchanged", "proposed"},
		{"dev", config.Operations, "organization.example.ou.Workloads.ou.Research.contacts.operations", "research@example.org", "unchanged", "proposed"},
		{"owner", config.Billing, "organization.example.contacts.billing", "finance@example.org", "adopt", "none"},
		{"prod", config.Billing, "account.prod.contacts.billing", "prod-finance@example.org", "handoff_required", "proposed"},
		{"prod", config.Operations, "account.prod.unmanaged_contacts", "finance@example.org", "release", "none"},
	} {
		c := get(r, check.alias, check.role)
		if c.Selected == nil || c.Selected.Declaration.Field != check.source || c.Effective["email"] != check.email ||
			c.Ownership != check.ownership || c.Write != check.write {
			t.Errorf("unexpected %s %s result: %+v", check.alias, check.role, c)
		}
	}
	clear := get(r, "dev", config.Primary)
	if len(clear.Changes) != 1 || clear.Changes[0].Field != "address.line2" || clear.Changes[0].Old == nil ||
		*clear.Changes[0].Old != "Old suite" || clear.Changes[0].New != nil {
		t.Fatal("wanted exact primary optional clear")
	}
	if clear.Selected.Record == nil || !strings.HasSuffix(clear.Selected.Record.File, "/registries/contacts.hcl") || clear.Selected.Record.Line < 1 {
		t.Fatal("wanted named record declaration location")
	}

	start := strings.Index(base, "  contacts = { billing = {")
	end := strings.Index(base[start:], "  } }") + start + len("  } }")
	removed := base[:start] + base[end:]
	r2, err := run(removed, r.Observation)
	must(t, err)
	if get(r2, "prod", config.Billing).Effective["email"] != "finance@example.org" {
		t.Fatal("removing the override did not reselect organization billing")
	}
	unmanaged := strings.Replace(removed, `unmanaged_contacts = ["operations"]`, `contacts = "unmanaged"`, 1)
	r2, err = run(unmanaged, "")
	must(t, err)
	for _, role := range config.ContactRoles() {
		c := get(r2, "prod", role)
		if c.Selected == nil || !c.Selected.OptOut || c.Write != "none" {
			t.Fatal("account-wide opt-out should preserve all roles")
		}
	}
	r2, err = run(strings.Replace(base, `contacts = "inherit"`, "", 1), "")
	must(t, err)
	if c := get(r2, "owner", config.Billing); c.Selected != nil || c.Write != "none" {
		t.Fatal("management defaults require explicit opt-in")
	}
	r2, err = run(strings.Replace(base, `contacts = { billing = "finance", operations = "finance" }`, `contacts = { billing = "research-operations", operations = "finance" }`, 1), "")
	must(t, err)
	for _, alias := range []string{"owner", "dev"} {
		if get(r2, alias, config.Billing).Effective["email"] != "research@example.org" {
			t.Fatal("default edit failed to include an affected account")
		}
	}

	actual.Accounts[dev] = awsorganization.Account{State: "ACTIVE", Ancestors: []string{root, workloads}}
	if _, err := run(base, ""); err == nil {
		t.Fatal("stale declared placement passed")
	}
	moved := strings.Replace(base, `applications = ["research"]`, `accounts = ["prod"]`, 1)
	if _, err := run(moved, r.Observation); err == nil {
		t.Fatal("stale observation hash passed")
	}
	r2, err = run(moved, "")
	must(t, err)
	if get(r2, "dev", config.Operations).Effective["email"] != "finance@example.org" {
		t.Fatal("verified move did not reselect fallback")
	}
	delete(actual.Accounts, dev)
	if _, err := run(moved, ""); err == nil {
		t.Fatal("unknown AWS account passed")
	}
	before := observations
	for _, invalid := range []string{
		strings.Replace(base, header, `contract_version = "0.8.0"`, 1),
		strings.Replace(base, dev, "444444444444", 1),
		strings.Replace(base, `primary_contact = "office"`, `primary_contact = "finance"`, 1),
		strings.Replace(base, `unmanaged_contacts = ["operations"]`, `unmanaged_contacts = ["billing"]`, 1),
		header + "\nproject = \"example\"\n",
	} {
		if _, err := run(invalid, ""); err == nil {
			t.Fatal("invalid owner input passed")
		}
	}
	if observations != before {
		t.Fatal("invalid owner input reached AWS observer")
	}
}
