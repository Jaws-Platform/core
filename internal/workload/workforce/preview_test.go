package workforce

import (
	"slices"
	"strings"
	"testing"

	"github.com/Jaws-Platform/core/internal/config"
)

const (
	dev      = "101010101010"
	prod     = "202020202020"
	other    = "480000000091"
	manager  = "444444444444"
	instance = "ssoins-1234567890abcdef"
	readSet  = "arn:aws:sso:::permissionSet/" + instance + "/ps-1010101010101111"
	adminSet = "arn:aws:sso:::permissionSet/" + instance + "/ps-2020202020202222"
)

var team = PrincipalKey{GroupPrincipal, "team-id"}
var audit = PrincipalKey{GroupPrincipal, "audit-id"}
var casey = PrincipalKey{UserPrincipal, "casey-id"}

func initialPreview() (config.WorkforcePolicy, Binding, Snapshot) {
	policy := config.WorkforcePolicy{
		Accounts: map[string]config.WorkforceAccount{
			"dev":  {ID: dev, Access: map[string]config.AccessGrant{"administrator": {Users: []string{"casey@example.com"}}}},
			"prod": {ID: prod},
		},
		Organizations: map[string]config.WorkforceScope{
			"example": {
				Access: map[string]config.AccessGrant{"read_only": {Groups: []string{"Audit"}}},
				OUs: map[string]config.WorkforceScope{"Engineering": {
					Accounts: []string{"dev"},
					Access:   map[string]config.AccessGrant{"read_only": {Groups: []string{"Team"}}},
					OUs:      map[string]config.WorkforceScope{"Services": {Accounts: []string{"prod"}}},
				}},
			},
		},
		ManagedGroups: map[string]config.ManagedGroup{"team": {DisplayName: "Team", Members: []string{"casey@example.com"}}},
	}
	b := Binding{
		OrganizationAlias: "example", OrganizationID: "o-1234567890", ManagementID: manager,
		Region: "us-east-1", InstanceARN: "arn:aws:sso:::instance/" + instance, StoreID: "d-1234567890",
		ReaderRoleARN: "arn:aws:iam::" + manager + ":role/WorkforceReview",
		PermissionSets: map[string]PermissionBinding{
			"read_only":     {readSet, "ReadOnlyAccess", "PT4H", V1Owner},
			"administrator": {adminSet, "AdministratorAccess", "PT1H", V1Owner},
		},
		ManagedGroups: map[string]string{"team": team.ID},
		Users:         map[string]string{"casey@example.com": casey.ID},
	}
	actual := Snapshot{
		OrganizationID: b.OrganizationID, ManagementID: manager, InstanceARN: b.InstanceARN, StoreID: b.StoreID, RootID: "root",
		Accounts: map[string]Account{
			dev:     {State: "ACTIVE", Ancestors: []string{"root", "engineering"}},
			prod:    {State: "ACTIVE", Ancestors: []string{"root", "engineering", "services"}},
			manager: {State: "ACTIVE", Ancestors: []string{"root"}},
			other:   {State: "ACTIVE", Ancestors: []string{"root"}},
		},
		OUs: map[string]OU{
			"engineering": {ParentID: "root", Name: "Engineering"},
			"services":    {ParentID: "engineering", Name: "Services"},
		},
		Users:          map[string]User{casey.ID: {"casey@example.com"}},
		Groups:         map[string]Group{team.ID: {DisplayName: "Team", Members: map[string]string{}}, audit.ID: {DisplayName: "Audit", Members: map[string]string{}, External: true}},
		PermissionSets: b.PermissionSets,
		Assignments: []AssignmentKey{
			{dev, readSet, team}, {prod, readSet, team}, {dev, adminSet, casey}, {dev, readSet, audit}, {prod, readSet, audit},
		},
	}
	b.Assignments = []RecordedAssignment{{AssignmentKey{dev, adminSet, casey}, V1Owner, []Source{{Scope: "account", Alias: "dev"}}}}
	return policy, b, actual
}

func runPreview(t *testing.T, p config.WorkforcePolicy, b Binding, a Snapshot) *Report {
	t.Helper()
	report, err := Preview(p, "policy", b, a, "")
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func TestRosterOnlyPreviewAndFreshness(t *testing.T) {
	p, b, a := initialPreview()
	r := runPreview(t, p, b, a)
	if len(r.MembershipChanges) != 1 || r.MembershipChanges[0].Action != "add" || len(r.AssignmentChanges) != 0 || len(r.People) != 1 {
		t.Fatalf("unexpected diff %+v", r)
	}
	person := r.People[0]
	if len(person.Gains) != 2 || len(person.Losses) != 0 || len(person.Retained) != 1 ||
		person.Retained[0].PermissionLabel != "administrator" || person.Retained[0].After[0].Owner != V1Owner {
		t.Fatalf("unexpected personal access %+v", person)
	}
	for i, alias := range []string{"dev", "prod"} {
		gain := person.Gains[i]
		if gain.AccountAlias != alias || gain.PermissionLabel != "read_only" ||
			gain.After[0].PrincipalKey != team || gain.After[0].Sources[0].OU[0] != "Engineering" {
			t.Fatalf("unexpected gain %+v", gain)
		}
	}
	slices.Reverse(a.Assignments)
	if retry, err := Preview(p, "policy", b, a, r.Observation); err != nil || retry.Observation != r.Observation {
		t.Fatalf("order changed the observation: %v", err)
	}
	a.Groups[team.ID].Members[casey.ID] = "membership-1"
	if _, err := Preview(p, "policy", b, a, r.Observation); err == nil || !strings.Contains(err.Error(), "changed since review") {
		t.Fatalf("stale membership observation accepted: %v", err)
	}
	fresh := runPreview(t, p, b, a)
	if len(fresh.MembershipChanges) != 0 || len(fresh.AssignmentChanges) != 0 {
		t.Fatalf("already observed change was proposed again: %+v", fresh)
	}
}

func TestOUAndAccountOverlapThenAccountMove(t *testing.T) {
	p, b, a := initialPreview()
	a.Groups[team.ID].Members[casey.ID] = "membership-1"
	company := p.Organizations["example"]
	company.Access["administrator"] = config.AccessGrant{Users: []string{"casey@example.com"}}
	devAccount := p.Accounts["dev"]
	devAccount.Access["read_only"] = config.AccessGrant{Groups: []string{"Team"}}
	initial := runPreview(t, p, b, a)
	if len(initial.AssignmentChanges) != 1 || initial.AssignmentChanges[0].AccountID != prod {
		t.Fatalf("overlap proposed duplicate assignments: %+v", initial.AssignmentChanges)
	}
	for _, grant := range initial.Retained {
		if grant.AccountID == dev && grant.PrincipalKey != audit && len(grant.Sources) != 2 {
			t.Fatalf("missing overlapping source: %+v", grant)
		}
	}
	key := AssignmentKey{prod, readSet, team}
	b.Assignments = append(b.Assignments, RecordedAssignment{key, JawsOwner, []Source{{"ou", "example", []string{"Engineering"}}}})
	a.Accounts[prod] = Account{State: "ACTIVE", Ancestors: []string{"root", "sales"}}
	a.OUs["sales"] = OU{ParentID: "root", Name: "Sales"}
	if _, err := Preview(p, "policy", b, a, ""); err == nil || !strings.Contains(err.Error(), "declared placement") {
		t.Fatalf("stale placement accepted: %v", err)
	}
	company.OUs["Engineering"].OUs["Services"] = config.WorkforceScope{}
	company.OUs["Sales"] = config.WorkforceScope{Accounts: []string{"prod"}}
	moved := runPreview(t, p, b, a)
	if len(moved.AssignmentChanges) != 2 || len(moved.People) != 1 || len(moved.People[0].Losses) != 1 ||
		moved.People[0].Losses[0].Before[0].AssignmentKey != key || len(moved.People[0].Losses[0].Before[0].Sources) != 1 {
		t.Fatalf("move failed to remove only the inherited owned access: %+v", moved)
	}
}

func TestVisibleOutsideUsesAndEmptyRoster(t *testing.T) {
	p, b, a := initialPreview()
	p.ManagedGroups["team"] = config.ManagedGroup{DisplayName: "Team", Members: []string{}}
	a.Groups[team.ID].Members[casey.ID] = "membership-1"
	a.Groups[audit.ID].Members[casey.ID] = "external-membership"
	a.Assignments = append(a.Assignments, AssignmentKey{manager, readSet, team}, AssignmentKey{other, readSet, team})
	a.Applications = map[string][]string{team.ID: {"arn:aws:sso::444444444444:application/example"}}
	a.Uncertainty = map[string][]string{team.ID: {"other uses are not fully visible"}}
	result := runPreview(t, p, b, a)
	g := result.ManagedGroups[0]
	if len(g.Outside) != 2 || len(g.Applications) != 1 || len(g.Uncertainty) != 1 || !g.RosterHold ||
		len(result.MembershipChanges) != 1 || result.MembershipChanges[0].MembershipID != "membership-1" ||
		len(result.AssignmentChanges) != 0 || len(result.People[0].Retained) != 3 || len(result.People[0].Losses) != 2 {
		t.Fatalf("wrong roster/outside impact: %+v", result)
	}
	for _, loss := range result.People[0].Losses {
		if !loss.OutsideScope {
			t.Fatalf("external access should preserve in-scope equivalent grants: %+v", loss)
		}
	}
	delete(p.ManagedGroups, "team")
	retired := runPreview(t, p, b, a)
	if len(retired.MembershipChanges) != 0 {
		t.Fatalf("retirement proposed roster edits: %+v", retired.MembershipChanges)
	}
}

func TestPreviewRejectsUnverifiedBindings(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		change        func(*Binding, *Snapshot)
	}{
		{"organization", "does not match", func(_ *Binding, a *Snapshot) { a.OrganizationID = "o-other" }},
		{"store", "does not match", func(_ *Binding, a *Snapshot) { a.StoreID = "d-other" }},
		{"adoption", "native ownership binding", func(b *Binding, _ *Snapshot) { delete(b.ManagedGroups, "team") }},
		{"principal drift", "different stable ID", func(b *Binding, _ *Snapshot) { b.Users["casey@example.com"] = "stale" }},
		{"ambiguous principal", "missing or ambiguous", func(_ *Binding, a *Snapshot) { a.Groups["duplicate"] = Group{DisplayName: "Audit"} }},
		{"missing permission", "requires a verified ARN", func(_ *Binding, a *Snapshot) { a.PermissionSets = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, b, a := initialPreview()
			tc.change(&b, &a)
			if _, err := Preview(p, "policy", b, a, ""); err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("expected %q, got %v", tc.message, err)
			}
		})
	}
}

func TestEnrollmentChangesOrganizationGrantScope(t *testing.T) {
	p, b, a := initialPreview()
	p.Accounts["new-member"] = config.WorkforceAccount{ID: other}
	a.Accounts[other] = Account{State: "ACTIVE", Ancestors: []string{"root"}}
	r := runPreview(t, p, b, a)
	if len(r.AssignmentChanges) != 1 || r.AssignmentChanges[0].AccountID != other ||
		r.AssignmentChanges[0].PrincipalKey != audit || r.AssignmentChanges[0].Sources[0].Scope != "organization" {
		t.Fatalf("enrollment did not inherit the organization grant: %+v", r.AssignmentChanges)
	}
	b.Assignments = append(b.Assignments, RecordedAssignment{AssignmentKey: r.AssignmentChanges[0].AssignmentKey, Owner: JawsOwner})
	delete(p.Accounts, "new-member")
	r = runPreview(t, p, b, a)
	if len(r.AssignmentChanges) != 0 || len(r.OutsideOwnership) != 1 || r.OutsideOwnership[0].AccountID != other {
		t.Fatalf("unenrollment obscured ownership or proposed an out-of-scope change: %+v", r)
	}
}
