package releasetooling

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/Jaws-Platform/core/internal/provider/bucketengine"
)

// OnboardingSpec binds all installation roots to the same customer account.
type OnboardingSpec struct {
	AccountID                  string                    `json:"account_id"`
	Region                     string                    `json:"region"`
	Bootstrap                  map[string]any            `json:"bootstrap"`
	Foundation                 map[string]any            `json:"foundation"`
	Runtime                    map[string]any            `json:"runtime"`
	Profiles                   map[string]string         `json:"profiles"`
	RoleARNs                   map[string]string         `json:"role_arns,omitempty"`
	Worker                     WorkerRelease             `json:"worker"`
	OperatorRoles              map[string]OperatorRole   `json:"operator_roles,omitempty"`
	BoundaryPolicies           map[string]map[string]any `json:"boundary_policies,omitempty"`
	CreateECSServiceLinkedRole bool                      `json:"create_ecs_service_linked_role,omitempty"`
}

type OperatorRole struct {
	PrincipalARN string         `json:"principal_arn"`
	SessionUser  string         `json:"session_user,omitempty"`
	Policy       map[string]any `json:"policy"`
}

type WorkerRelease struct {
	Source string `json:"source"`
	Tag    string `json:"tag"`
}

type FoundationOutputs struct {
	AccountID        string   `json:"account_id"`
	Region           string   `json:"region"`
	VPCID            string   `json:"vpc_id"`
	SubnetIDs        []string `json:"subnet_ids"`
	SecurityGroupIDs []string `json:"security_group_ids"`
	RepositoryURL    string   `json:"worker_repository_url"`
	RepositoryARN    string   `json:"worker_repository_arn"`
	NetworkMode      string   `json:"network_mode"`
}

var (
	accountPattern   = regexp.MustCompile("^[0-9]{12}$")
	regionPattern    = regexp.MustCompile("^(us|eu|ap|sa|ca|me|af|il|mx)-[a-z0-9]+-[0-9]+$")
	repoPattern      = regexp.MustCompile("^[a-z0-9]+(([._]|__|-+)[a-z0-9]+)*(/[a-z0-9]+(([._]|__|-+)[a-z0-9]+)*)*$")
	stateKeyPattern  = regexp.MustCompile("^[A-Za-z0-9_=-][A-Za-z0-9_./=-]*[.]tfstate$")
	roleNamePattern  = regexp.MustCompile("^[a-zA-Z0-9_+=,.@-]{1,64}$")
	principalPattern = regexp.MustCompile("^arn:aws:iam::[0-9]{12}:role/[a-zA-Z0-9_+=,.@/-]+$")
	vpcPattern       = regexp.MustCompile("^vpc-([0-9a-f]{8}|[0-9a-f]{17})$")
	subnetPattern    = regexp.MustCompile("^subnet-([0-9a-f]{8}|[0-9a-f]{17})$")
	groupPattern     = regexp.MustCompile("^sg-([0-9a-f]{8}|[0-9a-f]{17})$")
)

// Validate checks values used across roots before interpreting module inputs.
func (s OnboardingSpec) Validate() error {
	if !accountPattern.MatchString(s.AccountID) || !regionPattern.MatchString(s.Region) {
		return errors.New("onboarding requires a commercial AWS account and region")
	}
	roles := map[string]bool{}
	bootstrapRole, _ := s.Bootstrap["bootstrap_role_arn"].(string)
	roles[strings.ToLower(bootstrapRole[strings.LastIndexByte(bootstrapRole, '/')+1:])] = true
	recovery, _ := s.Bootstrap["recovery"].(map[string]any)
	if name, ok := recovery["role_name"].(string); ok {
		roles[strings.ToLower(name)] = true
	}
	roots, _ := s.Bootstrap["roots"].(map[string]any)
	for _, raw := range roots {
		root, _ := raw.(map[string]any)
		if name, ok := root["writer_role_name"].(string); ok {
			roles[strings.ToLower(name)] = true
		}
	}
	for name, role := range s.OperatorRoles {
		key := strings.ToLower(name)
		if !roleNamePattern.MatchString(name) || roles[key] || !principalPattern.MatchString(role.PrincipalARN) ||
			strings.ContainsAny(role.SessionUser, "*?") || role.Policy["Statement"] == nil {
			return fmt.Errorf("invalid onboarding operator role %q", name)
		}
		roles[key] = true
	}
	for name, policy := range s.BoundaryPolicies {
		if !roleNamePattern.MatchString(name) || policy["Statement"] == nil {
			return fmt.Errorf("invalid permissions boundary %q", name)
		}
	}
	_, foundationKey, err := s.state("foundation")
	if err != nil {
		return err
	}
	_, runtimeKey, err := s.state("runtime")
	if err != nil {
		return err
	}
	if strings.HasPrefix(foundationKey, runtimeKey) || strings.HasPrefix(runtimeKey, foundationKey) {
		return errors.New("foundation and runtime require disjoint state key prefixes")
	}
	return nil
}

func (s OnboardingSpec) state(phase string) (bucket, key string, err error) {
	bucket, _ = s.Bootstrap["bucket_name"].(string)
	roots, _ := s.Bootstrap["roots"].(map[string]any)
	section, _ := roots[phase].(map[string]any)
	key, _ = section["key"].(string)
	suffix := "-" + s.AccountID + "-" + s.Region + "-an"
	if !strings.HasSuffix(bucket, suffix) || len(bucket) > 63 || len(bucket) <= len(suffix) ||
		!stateKeyPattern.MatchString(key) || len(key) > 1017 {
		return "", "", fmt.Errorf("invalid state bucket or %s key", phase)
	}
	for _, part := range strings.Split(key, "/") {
		if part == "" || part == "." || part == ".." {
			return "", "", fmt.Errorf("invalid segment in %s state key", phase)
		}
	}
	return bucket, key, nil
}

func (s OnboardingSpec) Profile(name string) (string, error) {
	profile := s.Profiles[name]
	if profile == "" || strings.ContainsAny(profile, "\r\n") {
		return "", fmt.Errorf("missing or invalid %s AWS profile", name)
	}
	return profile, nil
}

func (s OnboardingSpec) repositoryName() (string, error) {
	name, _ := s.Foundation["worker_repository_name"].(string)
	if len(name) < 2 || len(name) > 256 || !repoPattern.MatchString(name) {
		return "", errors.New("invalid worker_repository_name")
	}
	return name, nil
}

func (s OnboardingSpec) VerifyFoundation(f FoundationOutputs) error {
	name, err := s.repositoryName()
	if err != nil {
		return err
	}
	expectedURL := s.AccountID + ".dkr.ecr." + s.Region + ".amazonaws.com/" + name
	expectedARN := "arn:aws:ecr:" + s.Region + ":" + s.AccountID + ":repository/" + name
	if f.AccountID != s.AccountID || f.Region != s.Region || f.RepositoryURL != expectedURL ||
		f.RepositoryARN != expectedARN || !networkIDs(f.SubnetIDs, subnetPattern, 16) ||
		!networkIDs(f.SecurityGroupIDs, groupPattern, 5) || !vpcPattern.MatchString(f.VPCID) || (f.NetworkMode != "managed" && f.NetworkMode != "existing") {
		return errors.New("foundation outputs do not match the reviewed account, region, network or worker repository")
	}
	network, _ := s.Foundation["network"].(map[string]any)
	if network[f.NetworkMode] == nil {
		return errors.New("foundation output network mode differs from the operator binding")
	}
	if f.NetworkMode == "existing" {
		existing, _ := network["existing"].(map[string]any)
		if existing["vpc_id"] != f.VPCID || !matchesIDs(existing["subnet_ids"], f.SubnetIDs) ||
			!matchesIDs(existing["security_group_ids"], f.SecurityGroupIDs) {
			return errors.New("foundation outputs differ from the approved customer network IDs")
		}
	}
	return nil
}

func networkIDs(ids []string, pattern *regexp.Regexp, max int) bool {
	if len(ids) == 0 || len(ids) > max {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !pattern.MatchString(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func matchesIDs(declared any, outputs []string) bool {
	var wanted []string
	switch ids := declared.(type) {
	case []string:
		wanted = slices.Clone(ids)
	case []any:
		for _, id := range ids {
			name, ok := id.(string)
			if !ok {
				return false
			}
			wanted = append(wanted, name)
		}
	default:
		return false
	}
	slices.Sort(wanted)
	actual := slices.Clone(outputs)
	slices.Sort(actual)
	return slices.Equal(wanted, actual)
}

type ModuleSource struct {
	Directory string
	Digest    string
	Registry  *RegistryPin
}

const bootstrapEncryption = `variable "bootstrap_passphrase" {
  type = string
  sensitive = true
}

terraform {
  encryption {
    key_provider "pbkdf2" "bootstrap" {
      passphrase = var.bootstrap_passphrase
    }
    method "aes_gcm" "bootstrap" {
      keys = key_provider.pbkdf2.bootstrap
    }
    state {
      method = method.aes_gcm.bootstrap
      enforced = true
    }
    plan {
      method = method.aes_gcm.bootstrap
      enforced = true
    }
  }
}
`

// PrepareOnboarding writes one immutable review root. The runtime caller must
// provide the worker URI returned by live digest verification.
func (s OnboardingSpec) PrepareOnboarding(ctx context.Context, phase, dir string, source ModuleSource, inputs map[string]any, review any) error {
	if err := s.Validate(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	profile, err := s.Profile(phase)
	if err != nil {
		return err
	}
	terraform := map[string]any{
		"required_version":   "= " + bucketengine.Version,
		"required_providers": map[string]any{"aws": map[string]string{"source": "hashicorp/aws", "version": "= " + bucketengine.ProviderVersion}},
	}
	provider := map[string]any{"region": s.Region, "profile": literal(profile), "allowed_account_ids": []string{s.AccountID}}
	root := map[string]any{"terraform": terraform, "provider": map[string]any{"aws": provider}}
	inputs = maps.Clone(inputs)
	if inputs == nil {
		return errors.New("missing module inputs")
	}
	for _, reserved := range []string{"source", "version", "providers", "count", "for_each", "depends_on", "account_id", "tooling_account", "region"} {
		if _, found := inputs[reserved]; found {
			return fmt.Errorf("module input %s is supplied by Core", reserved)
		}
	}
	modulePath := "./module"
	var outputNames []string
	switch phase {
	case "bootstrap":
		inputs["account_id"] = s.AccountID
		terraform["backend"] = map[string]any{"local": map[string]string{"path": "bootstrap.tfstate"}}
		outputNames = []string{"bucket_name", "bucket_arn", "roots", "recovery_role_arn"}
		s.addBootstrapIAM(root)
	case "foundation", "runtime":
		bucket, key, err := s.state(phase)
		if err != nil {
			return err
		}
		writer, err := s.Profile(phase + "_state")
		if err != nil {
			return err
		}
		terraform["backend"] = map[string]any{"s3": map[string]any{
			"bucket": bucket, "key": key, "region": s.Region, "profile": literal(writer),
			"encrypt": true, "use_lockfile": true, "allowed_account_ids": []string{s.AccountID}, "workspace_key_prefix": "env:",
		}}
		if phase == "foundation" {
			inputs["account_id"] = s.AccountID
			modulePath += "/modules/foundation"
			outputNames = []string{"vpc_id", "subnet_ids", "security_group_ids", "worker_repository_url", "worker_repository_arn", "network_mode"}
		} else {
			inputs["tooling_account"] = s.AccountID
			if tags, present := inputs["tags"]; present {
				provider["default_tags"] = map[string]any{"tags": terraformInput(tags)}
				delete(inputs, "tags")
			}
			outputNames = []string{"release_table_name", "release_table_arn", "worker_function_arns", "beacon_cluster_name", "beacon_service_name", "qualification"}
		}
	default:
		return fmt.Errorf("unknown onboarding phase %q", phase)
	}
	inputs["region"] = s.Region

	inputs["source"] = modulePath
	root["module"] = map[string]any{"tooling": terraformInput(inputs)}
	outputs := map[string]any{
		"account_id": map[string]string{"value": s.AccountID},
		"region":     map[string]string{"value": s.Region},
	}
	for _, name := range outputNames {
		outputs[name] = map[string]string{"value": "${module.tooling." + name + "}"}
	}
	root["output"] = outputs
	return writeBundle(dir, func(bundle *os.Root) error {
		if err := snapshotModule(source, bundle); err != nil {
			return err
		}
		lock, err := moduleFiles.ReadFile("module/.terraform.lock.hcl")
		if err != nil {
			return err
		}
		if err := bundle.WriteFile(".terraform.lock.hcl", lock, 0600); err != nil {
			return err
		}
		if phase == "bootstrap" {
			if err := bundle.WriteFile("encryption.tf", []byte(bootstrapEncryption), 0600); err != nil {
				return err
			}
		}
		if err := writeJSON(bundle, "main.tf.json", root); err != nil {
			return err
		}
		reviewDocument := map[string]any{
			"format": "jaws.tooling-onboarding.v1", "phase": phase, "account_id": s.AccountID, "region": s.Region,
			"module_sha256": source.Digest, "enrollment": review,
		}
		if source.Registry != nil {
			reviewDocument["registry_module"] = source.Registry
		}
		if err := writeJSON(bundle, "onboarding-review.json", reviewDocument); err != nil {
			return err
		}
		return ctx.Err()
	})
}

func (s OnboardingSpec) addBootstrapIAM(root map[string]any) {
	roles := map[string]any{}
	policies := map[string]any{}
	boundaries := map[string]any{}
	for name, role := range s.OperatorRoles {
		stmt := map[string]any{"Effect": "Allow", "Action": "sts:AssumeRole", "Principal": map[string]string{"AWS": role.PrincipalARN}}
		if role.SessionUser != "" {
			stmt["Condition"] = map[string]any{"StringLike": map[string]string{"aws:userid": "*:" + role.SessionUser}}
		}
		trust, _ := json.Marshal(map[string]any{"Version": "2012-10-17", "Statement": []any{stmt}})
		policy, _ := json.Marshal(role.Policy) // Values were decoded from JSON.
		id := terraformLabel(name)
		roles[id] = map[string]any{"name": literal(name), "assume_role_policy": literal(string(trust))}
		policies[id] = map[string]any{"name": "ToolingOperator", "role": "${aws_iam_role." + id + ".name}", "policy": literal(string(policy))}
	}
	for name, policy := range s.BoundaryPolicies {
		doc, _ := json.Marshal(policy) // Values were decoded from JSON.
		boundaries[terraformLabel(name)] = map[string]any{"name": literal(name), "policy": literal(string(doc))}
	}
	resources := map[string]any{}
	if len(roles) > 0 {
		resources["aws_iam_role"] = roles
		resources["aws_iam_role_policy"] = policies
	}
	if len(boundaries) > 0 {
		resources["aws_iam_policy"] = boundaries
	}
	if s.CreateECSServiceLinkedRole {
		resources["aws_iam_service_linked_role"] = map[string]any{"ecs": map[string]string{"aws_service_name": "ecs.amazonaws.com"}}
	}
	if len(resources) > 0 {
		root["resource"] = resources
	}
}

// IRSA or identity policy variables in an operator document are IAM syntax,
// not OpenTofu template expressions.
func literal(s string) string {
	return strings.NewReplacer("${", "$${", "%{", "%%{").Replace(s)
}

func terraformLabel(name string) string {
	sum := sha256.Sum256([]byte(name))
	return fmt.Sprintf("iam_%x", sum[:8])
}

func terraformInput(value any) any {
	switch current := value.(type) {
	case string:
		return literal(current)
	case map[string]any:
		result := make(map[string]any, len(current))
		for key, item := range current {
			result[literal(key)] = terraformInput(item)
		}
		return result
	case []any:
		result := make([]any, len(current))
		for i, item := range current {
			result[i] = terraformInput(item)
		}
		return result
	default:
		return value
	}
}
