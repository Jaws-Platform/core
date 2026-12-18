package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/workload/awsorganization"
	"github.com/Jaws-Platform/core/internal/workload/contacts"
)

const contactOwner = "111111111111"
const contactMember = "222222222222"
const contactPlatform = `contract_version = "0.18.0"
environment "dev" {}
environment "admin" { kind = "management" }
application "demo" {
  region = "us-east-1"
  supported_environments = [environment.dev]
  environments = [account.dev]
  projects = { example = { repository = "https://git.example.org/work/example", environments = [environment.dev] } }
}
account "owner" {
  environment = environment.admin
  aws_account_id = "111111111111"
  contacts = "inherit"
}
account "dev" {
  aws_account_id = "222222222222"
  environment = environment.dev
  unmanaged_contacts = ["billing"]
  primary_contact = {
    full_name = "Office"
    phone = "+12025550100"
    address = {
      line1 = "1 Example Street"
      city = "Denver"
      country_code = "US"
      postal_code = "80202"
      state_or_region = "CO"
    }
  }
  contacts = { security = {
    name = "Example Team"
    title = "Duty Lead"
    email = "team@example.org"
    phone = "+12025550101"
  } }
}
organization "example" {
  accounts = ["dev", "owner"]
}
`

type memberFixture struct {
	t                                   *testing.T
	dir, platform, path, plan, approval string
	binding                             contacts.Binding
	topology                            awsorganization.Snapshot
	live                                contacts.Observed
	reads, writes                       int
	onRead                              func() error
	onPut                               func(config.ContactFields) error
}

func memberTest(t *testing.T) *memberFixture {
	t.Helper()
	d := filepath.Join(t.TempDir(), "private")
	must(t, os.Mkdir(d, 0700))
	m := &memberFixture{t: t, dir: d, path: filepath.Join(d, "owner.json"), platform: filepath.Join(d, "platform.hcl"), plan: filepath.Join(d, "plan.json"), approval: filepath.Join(d, "approval")}
	write(t, m.platform, contactPlatform)
	_, err := config.LoadPlatform(m.platform)
	must(t, err)
	m.binding = contacts.Binding{
		OrganizationID: "o-1234567890", OrganizationAlias: "example", ManagementID: contactOwner, Region: "us-east-1",
		ReaderRoleARN: "arn:aws:iam::111111111111:role/Reader", Accounts: map[string]string{"owner": contactOwner, "dev": contactMember},
		Ownership: map[string]map[config.ContactRole]string{contactMember: {config.Billing: "jaws", config.Operations: "external"}},
		Operation: &contacts.Authority{AccountID: contactMember, Role: config.Security, PreviousOwner: "none", WriterRoleARN: "arn:aws:iam::111111111111:role/Writer", ExclusiveWriter: strings.Repeat("a", 64), Recovery: strings.Repeat("b", 64)},
	}
	m.topology = awsorganization.Snapshot{OrganizationID: m.binding.OrganizationID, ManagementID: contactOwner, AllFeatures: true, RootID: "r-test", Accounts: map[string]awsorganization.Account{}}
	m.live = contacts.Observed{}
	for _, id := range []string{contactOwner, contactMember} {
		m.topology.Accounts[id] = awsorganization.Account{State: "ACTIVE", Ancestors: []string{"r-test"}}
		m.live[id] = map[config.ContactRole]config.ContactFields{
			config.Primary:  {"full_name": "Office", "phone": "+12025550100", "address.line1": "1 Example Street", "address.line2": "Suite 5", "address.city": "Denver", "address.country_code": "US", "address.postal_code": "80202", "address.state_or_region": "CO"},
			config.Security: {"name": "Example Team", "title": "Duty", "email": "team@example.org", "phone": "+12025550101"},
			config.Billing:  {"name": "Billing", "title": "Finance", "email": "billing@example.org", "phone": "+12025550102"}, config.Operations: nil,
		}
	}
	m.save()
	return m
}

func (m *memberFixture) save() {
	raw, err := json.Marshal(m.binding)
	must(m.t, err)
	must(m.t, os.WriteFile(m.path, raw, 0600))
}

func (m *memberFixture) inventory() contacts.Binding {
	var b contacts.Binding
	must(m.t, json.Unmarshal([]byte(read(m.t, m.path)), &b))
	return b
}

func (m *memberFixture) observe(_ context.Context, profile string, _ contacts.Binding, _ config.WorkforcePolicy) (awsorganization.Snapshot, contacts.Observed, error) {
	if profile != "reader" {
		m.t.Fatal("must independently read as owner reader")
	}
	m.reads++
	if m.onRead != nil {
		if err := m.onRead(); err != nil {
			return awsorganization.Snapshot{}, nil, err
		}
	}
	return m.topology, m.live, nil
}

func (m *memberFixture) open(_ context.Context, profile string, b contacts.Binding) (func(context.Context, config.ContactFields) error, error) {
	if profile != "writer" || b.Operation.AccountID != contactMember || b.Operation.Role != m.binding.Operation.Role {
		m.t.Fatal("wrong writer scope")
	}
	return func(_ context.Context, desired config.ContactFields) error {
		m.writes++
		if m.inventory().Pending == "" {
			m.t.Fatal("Put without durable recovery state")
		}
		if m.onPut != nil {
			return m.onPut(desired)
		}
		m.live[contactMember][b.Operation.Role] = maps.Clone(desired)
		return nil
	}, nil
}

func (m *memberFixture) prepare() error {
	m.save()
	var output bytes.Buffer
	err := runContacts(m.t.Context(), []string{"plan", "--platform", m.platform, "--owner-binding", m.path, "--reader-aws-profile", "reader", "--out", m.plan}, &output, &output, m.observe)
	if output.Len() != 0 {
		m.t.Fatal("plan wrote to routine logs")
	}
	return err
}

func (m *memberFixture) approve() {
	raw := read(m.t, m.plan)
	must(m.t, os.WriteFile(m.approval, fmt.Appendf(nil, "%x\n", sha256.Sum256([]byte(raw))), 0600))
}

func (m *memberFixture) apply() error {
	return applyContact(m.t.Context(), []string{"--platform", m.platform, "--owner-binding", m.path, "--reader-aws-profile", "reader", "--writer-aws-profile", "writer", "--plan", m.plan, "--approval", m.approval}, io.Discard, m.observe, m.open)
}

func TestMemberContactReconcile(t *testing.T) {
	for _, scenario := range []string{"title", "absent", "clear", "adopt", "release", "handoff", "lost-response", "interrupted", "retry-baseline", "partial", "unrelated-readback", "failed-clear"} {
		t.Run(scenario, func(t *testing.T) {
			m := memberTest(t)
			a := m.binding.Operation
			records := m.live[contactMember]
			writes := 1
			switch scenario {
			case "absent":
				records[config.Security] = nil
			case "clear", "failed-clear":
				a.Role = config.Primary
				a.ClearQualification = strings.Repeat("c", 64)
			case "adopt":
				records[a.Role]["title"] = "Duty Lead"
				writes = 0
			case "release":
				a.Role = config.Billing
				a.PreviousOwner = "jaws"
				writes = 0
			case "handoff":
				m.binding.Ownership[contactMember][a.Role] = "v1"
				if m.prepare() == nil || m.reads != 0 {
					t.Fatal("active V1 reached planning")
				}
				// Owner records external writer retirement and recovery evidence.
				delete(m.binding.Ownership[contactMember], a.Role)
				a.ExclusiveWriter = strings.Repeat("d", 64)
			}
			before := maps.Clone(records[a.Role])
			must(t, m.prepare())
			m.approve()
			switch scenario {
			case "lost-response":
				m.onPut = func(f config.ContactFields) error { records[a.Role] = f; return errors.New("lost response") }
			case "interrupted":
				m.onRead = func() error {
					if m.writes > 0 {
						return errors.New("private read error")
					}
					return nil
				}
			case "retry-baseline":
				m.onPut = func(config.ContactFields) error { return errors.New("no response") }
				writes = 2
			case "partial":
				m.onPut = func(f config.ContactFields) error { f["name"] = "Unexpected"; records[a.Role] = f; return nil }
			case "unrelated-readback":
				m.onPut = func(f config.ContactFields) error {
					records[a.Role] = f
					records[config.Billing]["title"] = "Unexpected"
					return nil
				}
			case "failed-clear":
				m.onPut = func(config.ContactFields) error { return nil }
			}
			err := m.apply()
			switch scenario {
			case "partial", "unrelated-readback", "failed-clear", "interrupted", "retry-baseline":
				b := m.inventory()
				if err == nil || strings.Contains(err.Error(), "private read error") || b.Pending == "" || b.Ownership[contactMember][a.Role] != "" || m.writes != 1 {
					t.Fatalf("failed to hold uncertain result: %v", err)
				}
				if scenario == "failed-clear" {
					return
				}
				if scenario == "partial" || scenario == "unrelated-readback" {
					if m.apply() == nil || m.writes != 1 {
						t.Fatal("unexpected drift retried")
					}
					return
				}
				m.onPut = nil
				m.onRead = nil
				must(t, m.apply())
			default:
				must(t, err)
			}
			committed := read(t, m.path)
			must(t, m.apply())
			if read(t, m.path) != committed || m.writes != writes {
				t.Fatal("completed plan changed state on replay")
			}
			b := m.inventory()
			expected := "jaws"
			if scenario == "release" {
				expected = ""
			}
			if b.Pending != "" || b.LastApplied == "" || b.Operation != nil || b.Ownership[contactMember][a.Role] != expected || b.Ownership[contactMember][config.Operations] != "external" {
				t.Fatal("incorrect ownership")
			}
			if scenario == "clear" {
				delete(before, "address.line2")
			} else if writes != 0 && scenario != "absent" {
				before["title"] = "Duty Lead"
			}
			if scenario != "absent" && !maps.Equal(before, records[a.Role]) {
				t.Fatal("unexpected fields changed")
			}
			if m.live[contactOwner][config.Security]["title"] != "Duty" {
				t.Fatal("changed management contact")
			}
			if scenario == "title" {
				records[a.Role]["title"] = "Duty"
				if m.apply() == nil || m.writes != 1 {
					t.Fatal("completed approval allowed rollback drift")
				}
			}
		})
	}
}

func TestMemberContactPlanningHolds(t *testing.T) {
	for _, scenario := range []string{"management", "external", "v1", "no-evidence", "no-recovery", "shared-role", "outside-management", "unregistered", "primary-phone", "unqualified-clear", "pending", "no-action", "project", "features"} {
		t.Run(scenario, func(t *testing.T) {
			m := memberTest(t)
			a := m.binding.Operation
			switch scenario {
			case "management":
				a.AccountID = contactOwner
			case "v1", "external":
				m.binding.Ownership[contactMember][a.Role] = scenario
				a.PreviousOwner = scenario
			case "no-evidence":
				a.ExclusiveWriter = ""
			case "no-recovery":
				a.Recovery = ""
			case "shared-role":
				a.WriterRoleARN = "arn:aws:iam::111111111111:role/another/Reader"
			case "outside-management":
				a.WriterRoleARN = "arn:aws:iam::222222222222:role/Project"
			case "unregistered":
				a.AccountID = "333333333333"
			case "primary-phone":
				a.Role = config.Primary
				a.ClearQualification = strings.Repeat("c", 64)
				m.live[contactMember][a.Role]["phone"] = "+12025550109"
			case "unqualified-clear":
				a.Role = config.Primary
			case "pending":
				m.binding.Pending = strings.Repeat("c", 64)
			case "no-action":
				a.Role = config.Operations
				delete(m.binding.Ownership[contactMember], a.Role)
			case "project":
				write(t, m.platform, "contract_version = \"0.18.0\"\nproject = \"example\"\n")
			case "features":
				m.topology.AllFeatures = false
			}
			if m.prepare() == nil {
				t.Fatal("unsafe plan generated")
			}
			if _, err := os.Stat(m.plan); !os.IsNotExist(err) {
				t.Fatal("held plan persisted")
			}
		})
	}
}

func TestMemberContactHoldsBeforePut(t *testing.T) {
	for _, scenario := range []string{"missing", "wrong", "public", "edited", "rehashed", "expired", "future", "policy", "authority", "ownership", "organization", "management", "suspended", "placement", "contact", "already-desired", "unrelated", "pending", "revoked", "concurrent", "inventory-during-read", "reader-denied", "plan-during-read", "ambiguous", "symlink"} {
		t.Run(scenario, func(t *testing.T) {
			m := memberTest(t)
			must(t, m.prepare())
			m.approve()
			switch scenario {
			case "missing":
				m.approval += ".missing"
			case "wrong":
				must(t, os.WriteFile(m.approval, []byte(strings.Repeat("0", 64)), 0600))
			case "public":
				must(t, os.Chmod(m.approval, 0644))
			case "edited", "rehashed":
				raw := strings.ReplaceAll(read(t, m.plan), "Duty Lead", "Other")
				must(t, os.WriteFile(m.plan, []byte(raw), 0600))
				if scenario == "rehashed" {
					m.approve()
				}
			case "expired", "future":
				var p contacts.Plan
				must(t, json.Unmarshal([]byte(read(t, m.plan)), &p))
				delta := -2 * time.Hour
				if scenario == "future" {
					delta = time.Hour
				}
				p.Created = p.Created.Add(delta)
				raw, err := p.Bytes()
				must(t, err)
				must(t, os.WriteFile(m.plan, raw, 0600))
				m.approve()
			case "policy":
				write(t, m.platform, strings.ReplaceAll(contactPlatform, "Duty Lead", "New"))
			case "authority":
				m.binding.Operation.WriterRoleARN += "2"
				m.save()
			case "ownership":
				m.binding.Ownership[contactMember][config.Security] = "v1"
				m.save()
			case "organization":
				m.topology.OrganizationID = "o-9999999999"
			case "management":
				m.topology.ManagementID = contactMember
			case "suspended":
				m.topology.Accounts[contactMember] = awsorganization.Account{State: "SUSPENDED", Ancestors: []string{"r-test"}}
			case "placement":
				m.topology.RootID = "r-new"
				for id := range m.topology.Accounts {
					m.topology.Accounts[id] = awsorganization.Account{State: "ACTIVE", Ancestors: []string{"r-new"}}
				}
			case "contact":
				m.live[contactMember][config.Security]["name"] = "Drift"
			case "already-desired":
				m.live[contactMember][config.Security]["title"] = "Duty Lead"
			case "unrelated":
				m.live[contactMember][config.Billing]["name"] = "Drift"
			case "pending":
				m.binding.Pending = strings.Repeat("c", 64)
				m.save()
			case "revoked":
				m.onRead = func() error { return os.WriteFile(m.approval, nil, 0600) }
			case "concurrent":
				m.onRead = func() error {
					m.onRead = nil
					if err := m.apply(); err == nil || !strings.Contains(err.Error(), "exclusive") {
						t.Fatal("second executor admitted")
					}
					return errors.New("held")
				}
			case "inventory-during-read":
				m.onRead = func() error { m.binding.Operation.Recovery = ""; m.save(); return nil }
			case "ambiguous":
				body := strings.Replace(read(t, m.path), "{", `{"CONTACT_OWNERSHIP":{"222222222222":{"security":"v1"}},`, 1)
				must(t, os.WriteFile(m.path, []byte(body), 0600))
			case "symlink":
				must(t, os.Symlink(m.approval, m.approval+"-link"))
				m.approval += "-link"
			case "plan-during-read":
				m.onRead = func() error { return os.WriteFile(m.plan, nil, 0600) }
			case "reader-denied":
				m.onRead = func() error { return errors.New("private data") }
			}
			before := read(t, m.path)
			if err := m.apply(); err == nil || strings.Contains(err.Error(), "private data") || m.writes != 0 {
				t.Fatalf("hold failed: %v", err)
			}
			if scenario != "inventory-during-read" && before != read(t, m.path) {
				t.Fatal("hold changed inventory")
			}
		})
	}
}

func TestMemberContactRecoveryPlan(t *testing.T) {
	m := memberTest(t)
	before := maps.Clone(m.live[contactMember][config.Security])
	must(t, m.prepare())
	m.approve()
	must(t, m.apply())
	previous := m.binding.Operation
	m.binding = m.inventory()
	previous.PreviousOwner = "jaws"
	m.binding.Operation = previous
	write(t, m.platform, strings.ReplaceAll(contactPlatform, "Duty Lead", before["title"]))
	m.plan = filepath.Join(m.dir, "restore.json")
	must(t, m.prepare())
	if m.apply() == nil || m.writes != 1 {
		t.Fatal("earlier approval authorized rollback")
	}
	m.approve()
	must(t, m.apply())
	if m.writes != 2 || !maps.Equal(before, m.live[contactMember][config.Security]) {
		t.Fatal("fresh recovery failed to restore prior fields")
	}
}
