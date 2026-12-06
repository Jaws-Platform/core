package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"regexp"
	"strings"

	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/provider/releasetooling"
	"github.com/Jaws-Platform/core/internal/record"
	ctyjson "github.com/zclconf/go-cty/cty/json"
)

const (
	onboardingModuleUsage    = "usage: jaws-core service onboarding-module-digest --module DIR"
	prepareOnboardingUsage   = "usage: jaws-core service prepare-onboarding --phase bootstrap|foundation|runtime --spec FILE --out NEW_DIR (--tofu PATH | --module DIR --module-sha256 SHA256) [--foundation-output FILE] [--platform FILE]"
	onboardingPreflightUsage = "usage: jaws-core service onboarding-preflight --phase bootstrap|foundation|runtime --spec FILE"
	mirrorWorkerUsage        = "usage: jaws-core service mirror-worker --spec FILE --foundation-output FILE"
)

var (
	moduleSHA256             = regexp.MustCompile("^[0-9a-f]{64}$")
	qualificationProjectName = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$")
)

type workerMirrorOperation func(releasetooling.OnboardingSpec, context.Context, releasetooling.FoundationOutputs) (releasetooling.ImageReceipt, error)
type onboardingPreflightOperation func(releasetooling.OnboardingSpec, context.Context, string) (releasetooling.PreflightReceipt, error)

type tofuOutput struct {
	Value     json.RawMessage `json:"value"`
	Type      json.RawMessage `json:"type"`
	Sensitive *bool           `json:"sensitive"`
}

func onboardingModuleDigest(args []string, out, stderr io.Writer) error {
	flags := flag.NewFlagSet("service onboarding-module-digest", flag.ContinueOnError)
	flags.SetOutput(stderr)
	module := flags.String("module", "", "local OpenTofu module directory")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *module == "" || flags.NArg() != 0 {
		return errors.New(onboardingModuleUsage)
	}
	digest, err := releasetooling.ModuleDigest(*module)
	if err != nil {
		return fmt.Errorf("hash onboarding module: %w", err)
	}
	_, err = fmt.Fprintln(out, digest)
	return err
}

func prepareToolingOnboarding(ctx context.Context, args []string, out, stderr io.Writer, verify workerMirrorOperation) error {
	flags := flag.NewFlagSet("service prepare-onboarding", flag.ContinueOnError)
	flags.SetOutput(stderr)
	phase := flags.String("phase", "", "bootstrap, foundation, or runtime")
	specPath := flags.String("spec", "", "private onboarding settings JSON")
	module := flags.String("module", "", "local source of the reviewed OpenTofu module")
	tofu := flags.String("tofu", "", "OpenTofu executable for a pinned Registry module")
	digest := flags.String("module-sha256", "", "exact SHA-256 of the reviewed module tree")
	dir := flags.String("out", "", "new private directory for the prepared root")
	foundationPath := flags.String("foundation-output", "", "runtime only: reviewed tofu output -json from the foundation root")
	platform := flags.String("platform", "", "runtime only: registered platform with ordinary release projects")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	registry := *tofu != "" && *module == "" && *digest == ""
	local := *tofu == "" && *module != "" && moduleSHA256.MatchString(*digest)
	if *specPath == "" || (!registry && !local) || *dir == "" || flags.NArg() != 0 {
		return errors.New(prepareOnboardingUsage)
	}
	switch *phase {
	case "bootstrap", "foundation":
		if *foundationPath != "" || *platform != "" {
			return errors.New("--foundation-output and --platform are runtime-only")
		}
	case "runtime":
		if *foundationPath == "" {
			return errors.New("runtime requires --foundation-output from the applied foundation")
		}
	default:
		return errors.New(prepareOnboardingUsage)
	}

	spec, err := readOnboardingSpec(*specPath)
	if err != nil {
		return err
	}
	source := releasetooling.ModuleSource{Directory: *module, Digest: *digest}
	if registry {
		var cleanup func()
		source, cleanup, err = releasetooling.ResolvePublishedModule(ctx, *phase, *tofu)
		if err != nil {
			return err
		}
		defer cleanup()
	}
	var inputs map[string]any
	var review any
	switch *phase {
	case "bootstrap":
		inputs = spec.Bootstrap
	case "foundation":
		if err := verifyOnboardingNetwork(spec); err != nil {
			return err
		}
		inputs = spec.Foundation
	case "runtime":
		foundation, err := readFoundationOutputs(*foundationPath, spec)
		if err != nil {
			return err
		}
		inputs, review, err = onboardingRuntime(ctx, spec, foundation, *platform, verify)
		if err != nil {
			return err
		}
	}
	if err := spec.PrepareOnboarding(ctx, *phase, *dir, source, inputs, review); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "Prepared private %s onboarding root in %s\n", *phase, *dir)
	return err
}

func preflightToolingOnboarding(ctx context.Context, args []string, out, stderr io.Writer, preflight onboardingPreflightOperation) error {
	flags := flag.NewFlagSet("service onboarding-preflight", flag.ContinueOnError)
	flags.SetOutput(stderr)
	phase := flags.String("phase", "", "bootstrap, foundation, or runtime")
	specPath := flags.String("spec", "", "private onboarding settings JSON")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *specPath == "" || flags.NArg() != 0 || (*phase != "bootstrap" && *phase != "foundation" && *phase != "runtime") {
		return errors.New(onboardingPreflightUsage)
	}
	spec, err := readOnboardingSpec(*specPath)
	if err != nil {
		return err
	}
	if *phase != "bootstrap" {
		if err := verifyOnboardingNetwork(spec); err != nil {
			return err
		}
	}
	receipt, err := preflight(spec, ctx, *phase)
	if err != nil {
		return fmt.Errorf("preflight %s onboarding: %w", *phase, err)
	}
	return showOnboardingReceipt(out, receipt)
}

func mirrorToolingWorker(ctx context.Context, args []string, out, stderr io.Writer, copyWorker workerMirrorOperation) error {
	flags := flag.NewFlagSet("service mirror-worker", flag.ContinueOnError)
	flags.SetOutput(stderr)
	specPath := flags.String("spec", "", "private onboarding settings JSON")
	foundationPath := flags.String("foundation-output", "", "reviewed tofu output -json from the foundation root")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *specPath == "" || *foundationPath == "" || flags.NArg() != 0 {
		return errors.New(mirrorWorkerUsage)
	}
	spec, err := readOnboardingSpec(*specPath)
	if err != nil {
		return err
	}
	foundation, err := readFoundationOutputs(*foundationPath, spec)
	if err != nil {
		return err
	}
	receipt, err := copyWorker(spec, ctx, foundation)
	if err != nil {
		return fmt.Errorf("mirror worker release: %w", err)
	}
	return showOnboardingReceipt(out, receipt)
}

func showOnboardingReceipt(out io.Writer, receipt any) error {
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(receipt)
}

func readOnboardingSpec(path string) (releasetooling.OnboardingSpec, error) {
	var spec releasetooling.OnboardingSpec
	if err := record.Read(path, &spec); err != nil {
		return spec, fmt.Errorf("read onboarding settings: %w", err)
	}
	return spec, spec.Validate()
}

func verifyOnboardingNetwork(spec releasetooling.OnboardingSpec) error {
	for _, pair := range [][2]string{{"beacon_role_name", "beacon_role_name"}, {"release_table_name", "table_name"}} {
		foundation, _ := spec.Foundation[pair[0]].(string)
		runtime, _ := spec.Runtime[pair[1]].(string)
		if foundation == "" || foundation != runtime {
			return fmt.Errorf("foundation %s must match runtime %s", pair[0], pair[1])
		}
	}
	network, ok := spec.Foundation["network"].(map[string]any)
	if !ok {
		return errors.New("foundation requires a network configuration")
	}
	var mode string
	for name, value := range network {
		if name != "managed" && name != "existing" {
			return fmt.Errorf("unsupported foundation network mode %s", name)
		}
		if value == nil {
			continue
		}
		_, ok := value.(map[string]any)
		if !ok || mode != "" {
			return errors.New("foundation requires exactly one managed or existing network")
		}
		mode = name
	}
	if mode == "" {
		return errors.New("foundation requires exactly one managed or existing network")
	}
	return nil
}

func readFoundationOutputs(path string, spec releasetooling.OnboardingSpec) (releasetooling.FoundationOutputs, error) {
	var foundation releasetooling.FoundationOutputs
	var outputs map[string]tofuOutput
	if err := record.Read(path, &outputs); err != nil {
		return foundation, fmt.Errorf("read foundation outputs: %w", err)
	}
	fields := []struct {
		name   string
		target any
	}{
		{"account_id", &foundation.AccountID},
		{"region", &foundation.Region},
		{"vpc_id", &foundation.VPCID},
		{"subnet_ids", &foundation.SubnetIDs},
		{"security_group_ids", &foundation.SecurityGroupIDs},
		{"worker_repository_arn", &foundation.RepositoryARN},
		{"worker_repository_url", &foundation.RepositoryURL},
		{"network_mode", &foundation.NetworkMode},
	}
	for _, field := range fields {
		value := outputs[field.name]
		if !value.read(field.target) {
			return foundation, fmt.Errorf("invalid, missing, or sensitive foundation output %s", field.name)
		}
	}
	if err := verifyOnboardingNetwork(spec); err != nil {
		return foundation, err
	}
	return foundation, spec.VerifyFoundation(foundation)
}

func (out tofuOutput) read(target any) bool {
	if out.Sensitive == nil || *out.Sensitive {
		return false
	}
	typ, err := ctyjson.UnmarshalType(out.Type)
	if err != nil {
		return false
	}
	value, err := ctyjson.Unmarshal(out.Value, typ)
	return err == nil && !value.IsNull() && json.Unmarshal(out.Value, target) == nil
}

type onboardingRuntimeReview struct {
	Enrollment    *config.ToolingReview            `json:"platform_enrollment,omitempty"`
	Foundation    releasetooling.FoundationOutputs `json:"foundation"`
	WorkerMirror  releasetooling.ImageReceipt      `json:"worker_mirror"`
	Qualification map[string]any                   `json:"qualification,omitempty"`
}

func onboardingRuntime(ctx context.Context, spec releasetooling.OnboardingSpec, foundation releasetooling.FoundationOutputs, platform string, verify workerMirrorOperation) (map[string]any, onboardingRuntimeReview, error) {
	review := onboardingRuntimeReview{Foundation: foundation}
	inputs := maps.Clone(spec.Runtime)
	if inputs == nil {
		return nil, review, errors.New("missing runtime settings")
	}
	legacy := map[string]any{
		"region":             spec.Region,
		"subnet_ids":         stringJSONList(foundation.SubnetIDs),
		"security_group_ids": stringJSONList(foundation.SecurityGroupIDs),
	}
	for key, value := range inputs {
		switch key {
		case "cluster_name", "service_name", "table_name", "task_execution_role_name", "beacon_role_name", "beacon_image", "projects":
			legacy[key] = value
		case "qualification", "permissions_boundaries", "tags":
		default:
			return nil, review, fmt.Errorf("unsupported or derived runtime field %s", key)
		}
	}
	projects := map[string]any{}
	if raw, provided := inputs["projects"]; provided {
		var ok bool
		projects, ok = raw.(map[string]any)
		if !ok {
			return nil, review, errors.New("runtime projects must be an object")
		}
	}
	if platform != "" && len(projects) == 0 {
		return nil, review, errors.New("--platform is only used for ordinary release projects")
	}
	enrolled := map[string]config.ReleaseProject{}
	var hub *config.Platform
	if len(projects) != 0 {
		if platform == "" {
			return nil, review, errors.New("runtime requires --platform for ordinary release projects")
		}
		var err error
		hub, err = config.LoadPlatform(platform)
		if err != nil {
			return nil, review, fmt.Errorf("validate runtime platform: %w", err)
		}
		enrollment, err := hub.ToolingEnrollment()
		if err != nil {
			return nil, review, err
		}
		if enrollment.ToolingAccount != spec.AccountID {
			return nil, review, errors.New("runtime platform Tooling account differs from the onboarding account")
		}
		enrolled, review.Enrollment = enrollment.Projects, &enrollment
	}

	validatedProjects := maps.Clone(projects)
	if raw := inputs["qualification"]; raw != nil {
		qualification, ok := raw.(map[string]any)
		if !ok {
			return nil, review, errors.New("qualification must be an object")
		}
		name, _ := qualification["project_name"].(string)
		if !qualificationProjectName.MatchString(name) {
			return nil, review, errors.New("qualification requires a valid isolated project_name")
		}
		_, enrolledName := enrolled[name]
		_, providedName := projects[name]
		registeredName := false
		if hub != nil {
			_, registeredName = hub.Onboarding[name]
		}
		if enrolledName || providedName || registeredName {
			return nil, review, errors.New("qualification project must be independent of ordinary release projects")
		}
		validatedProjects[name] = map[string]any{"function_name": qualification["function_name"], "role_name": qualification["role_name"]}
		enrolled = maps.Clone(enrolled)
		enrolled[name] = config.ReleaseProject{}
		review.Qualification = qualification
	}
	if len(validatedProjects) == 0 {
		return nil, review, errors.New("runtime requires an enrolled project or an isolated qualification project")
	}

	source, digest, joined := strings.Cut(spec.Worker.Source, "@sha256:")
	if !joined || !strings.HasPrefix(source, "public.ecr.aws/") || !moduleSHA256.MatchString(digest) || spec.Worker.Tag == "" {
		return nil, review, errors.New("worker requires a digest-pinned ECR Public reference and an explicit release tag")
	}
	expectedImage := foundation.RepositoryURL + "@sha256:" + digest
	legacy["projects"], legacy["worker_image"] = validatedProjects, expectedImage
	if err := validateServiceOperator(legacy, enrolled); err != nil {
		return nil, review, err
	}
	if err := checkRuntimeRoleNames(spec, legacy, validatedProjects); err != nil {
		return nil, review, err
	}

	mirror, err := verify(spec, ctx, foundation)
	if err != nil {
		return nil, review, fmt.Errorf("verify private worker manifest: %w", err)
	}
	if mirror.Mirror != expectedImage || mirror.Digest != "sha256:"+digest || mirror.AccountID != spec.AccountID ||
		mirror.Region != spec.Region || mirror.Source != spec.Worker.Source || mirror.Tag != spec.Worker.Tag {
		return nil, review, errors.New("verified worker receipt differs from the approved release or private repository")
	}
	review.WorkerMirror = mirror
	inputs["projects"] = projects
	inputs["subnet_ids"] = foundation.SubnetIDs
	inputs["security_group_ids"] = foundation.SecurityGroupIDs
	inputs["worker_image"] = mirror.Mirror
	return inputs, review, nil
}

func stringJSONList(values []string) []any {
	list := make([]any, len(values))
	for i, value := range values {
		list[i] = value
	}
	return list
}

func checkRuntimeRoleNames(spec releasetooling.OnboardingSpec, legacy, projects map[string]any) error {
	used := map[string]bool{}
	for name := range spec.OperatorRoles {
		used[strings.ToLower(name)] = true
	}
	for _, arn := range spec.RoleARNs {
		parts := strings.Split(arn, "/")
		used[strings.ToLower(parts[len(parts)-1])] = true
	}
	if bootstrap, _ := spec.Bootstrap["bootstrap_role_arn"].(string); bootstrap != "" {
		parts := strings.Split(bootstrap, "/")
		used[strings.ToLower(parts[len(parts)-1])] = true
	}
	if roots, ok := spec.Bootstrap["roots"].(map[string]any); ok {
		for _, value := range roots {
			if root, ok := value.(map[string]any); ok {
				if name, _ := root["writer_role_name"].(string); name != "" {
					used[strings.ToLower(name)] = true
				}
			}
		}
	}
	if recovery, ok := spec.Bootstrap["recovery"].(map[string]any); ok {
		if name, _ := recovery["role_name"].(string); name != "" {
			used[strings.ToLower(name)] = true
		}
	}
	names := []string{legacy["beacon_role_name"].(string), legacy["task_execution_role_name"].(string)}
	for _, project := range projects {
		names = append(names, project.(map[string]any)["role_name"].(string))
	}
	for _, name := range names {
		if used[strings.ToLower(name)] {
			return fmt.Errorf("runtime IAM role %s overlaps an onboarding or state access role", name)
		}
	}
	return nil
}
