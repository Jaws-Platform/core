package bucketengine

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Jaws-Platform/core/internal/workload/bucket"
	"github.com/Jaws-Platform/core/internal/workload/images"
)

const imageBinding = "0123456789abcdef0123456789abcdef"

func imagePlanFixture(kind string) images.Plan {
	p := images.Plan{Binding: bucket.Binding{ID: imageBinding, Project: "gateway", Kind: images.Kind, Name: "gateway",
		PhysicalName: "gateway", Account: "444444444444", Region: "us-west-2", ProvisionRole: "arn:aws:iam::444444444444:role/provision"}}
	switch kind {
	case "public":
		p.Spec.Public, p.Binding.Region = true, "us-east-1"
	case "publisher":
		p.Binding.Kind, p.Binding.PhysicalName = images.PublisherKind, "jaws-publish-gateway-publish"
		p.Spec = images.Spec{Subject: "repo:example/gateway:environment:publish", PublicTargets: "arn:aws:ecr-public::444444444444:repository/gateway"}
	}
	return p
}

func planJSON(actions map[string][]string) []byte {
	var changes []map[string]any
	for address, a := range actions {
		changes = append(changes, map[string]any{"mode": "managed", "address": address, "change": map[string]any{"actions": a}})
	}
	changes = append(changes, map[string]any{"mode": "data", "address": "data.aws_iam_openid_connect_provider.github[0]", "change": map[string]any{"actions": []string{"read"}}})
	raw, _ := json.Marshal(map[string]any{"format_version": "1.2", "resource_changes": changes})
	return raw
}

func TestImagePlanCreatesUpdatesAndNeverReplaces(t *testing.T) {
	for _, tc := range []struct {
		name, kind    string
		keep          int
		tracked       []string
		actions       map[string][]string
		write, denied bool
	}{
		{name: "new public repository", kind: "public", actions: map[string][]string{publicRepositoryAddr: {"create"}}, write: true},
		{name: "ready repository is unchanged", kind: "public", tracked: []string{publicRepositoryAddr}, actions: map[string][]string{publicRepositoryAddr: {"no-op"}}},
		{name: "replacement", kind: "public", tracked: []string{publicRepositoryAddr}, actions: map[string][]string{publicRepositoryAddr: {"delete", "create"}}, denied: true},
		{name: "delete", kind: "private", tracked: []string{privateRepositoryAddr}, actions: map[string][]string{privateRepositoryAddr: {"delete"}}, denied: true},
		{name: "create over tracked", kind: "private", tracked: []string{privateRepositoryAddr}, actions: map[string][]string{privateRepositoryAddr: {"create"}}, denied: true},
		{name: "private repository starts pruning", kind: "private", keep: 20, tracked: []string{privateRepositoryAddr},
			actions: map[string][]string{privateRepositoryAddr: {"no-op"}, keepImagesAddr: {"create"}}, write: true},
		{name: "private repository stops pruning", kind: "private", tracked: []string{privateRepositoryAddr, keepImagesAddr},
			actions: map[string][]string{privateRepositoryAddr: {"no-op"}, keepImagesAddr: {"delete"}}, write: true},
		{name: "pruning cannot be removed while requested", kind: "private", keep: 20, tracked: []string{privateRepositoryAddr, keepImagesAddr},
			actions: map[string][]string{privateRepositoryAddr: {"no-op"}, keepImagesAddr: {"delete"}}, denied: true},
		{name: "missing lifecycle policy", kind: "private", keep: 20, actions: map[string][]string{privateRepositoryAddr: {"create"}}, denied: true},
		{name: "publisher gains a repository", kind: "publisher", tracked: []string{publisherRoleAddr, publisherPushAddr},
			actions: map[string][]string{publisherRoleAddr: {"no-op"}, publisherPushAddr: {"update"}}, write: true},
		{name: "publisher plan with a repository", kind: "publisher",
			actions: map[string][]string{publisherRoleAddr: {"create"}, publisherPushAddr: {"create"}, publicRepositoryAddr: {"create"}}, denied: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := imagePlanFixture(tc.kind)
			p.Spec.KeepImages = tc.keep
			tracked := map[string]bool{}
			for _, address := range tc.tracked {
				tracked[address] = true
			}
			writes, err := checkImagePlan(planJSON(tc.actions), p, tracked)
			if (err != nil) != tc.denied || writes != tc.write {
				t.Fatalf("writes=%t error=%v", writes, err)
			}
		})
	}
}

func stateJSON(resources ...map[string]any) []byte {
	raw, _ := json.Marshal(map[string]any{"format_version": "1.0", "values": map[string]any{"root_module": map[string]any{"resources": resources}}})
	return raw
}

func TestImageStateBelongsToItsBinding(t *testing.T) {
	owned := map[string]any{"JAWSBinding": imageBinding}
	repository := func(name string, tags map[string]any) map[string]any {
		return map[string]any{"mode": "managed", "address": privateRepositoryAddr, "values": map[string]any{"name": name, "tags": tags}}
	}
	keep := map[string]any{"mode": "managed", "address": keepImagesAddr, "values": map[string]any{"repository": "gateway"}}
	p := imagePlanFixture("private")

	if tracked, err := inspectImageState([]byte(`{"format_version":"1.0"}`), p); err != nil || len(tracked) != 0 {
		t.Fatalf("empty state: %v %v", tracked, err)
	}
	if tracked, err := inspectImageState(stateJSON(repository("gateway", owned), keep), p); err != nil || !tracked[privateRepositoryAddr] || !tracked[keepImagesAddr] {
		t.Fatalf("own state: %v %v", tracked, err)
	}
	for name, raw := range map[string][]byte{
		"another repository":  stateJSON(repository("other", owned)),
		"another binding":     stateJSON(repository("gateway", map[string]any{"JAWSBinding": strings.Repeat("f", 32)})),
		"policy alone":        stateJSON(keep),
		"unexpected resource": stateJSON(repository("gateway", owned), map[string]any{"mode": "managed", "address": "aws_s3_bucket.private", "values": map[string]any{"name": "gateway"}}),
		"publisher state":     stateJSON(map[string]any{"mode": "managed", "address": publisherRoleAddr, "values": map[string]any{"name": "gateway", "tags": owned}}),
	} {
		if _, err := inspectImageState(raw, p); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}

func TestImageInputsAndOutput(t *testing.T) {
	for _, kind := range []string{"private", "public", "publisher"} {
		inputs, err := imageInputs(imagePlanFixture(kind))
		if err != nil || inputs["kind"] != kind || inputs["session"] != "jaws-"+imageBinding {
			t.Fatalf("%s inputs: %v %v", kind, inputs, err)
		}
	}
	for name, change := range map[string]func(*images.Plan){
		"public outside us-east-1":  func(p *images.Plan) { p.Spec.Public = true },
		"public pruning":            func(p *images.Plan) { p.Spec.Public, p.Binding.Region, p.Spec.KeepImages = true, "us-east-1", 5 },
		"repository with a subject": func(p *images.Plan) { p.Spec.Subject = "repo:example/gateway:environment:publish" },
		"foreign provisioning role": func(p *images.Plan) { p.Binding.ProvisionRole = "arn:aws:iam::555555555555:role/provision" },
		"uppercase repository name": func(p *images.Plan) { p.Binding.PhysicalName = "Gateway" },
		"publisher without subject": func(p *images.Plan) { *p = imagePlanFixture("publisher"); p.Spec.Subject = "" },
		"publisher with a long name": func(p *images.Plan) {
			*p = imagePlanFixture("publisher")
			p.Binding.PhysicalName = strings.Repeat("a", 65)
		},
	} {
		p := imagePlanFixture("private")
		change(&p)
		if _, err := imageInputs(p); err == nil {
			t.Errorf("accepted %s", name)
		}
	}

	p := imagePlanFixture("public")
	out, err := imageOutput([]byte(`{"arn":{"value":"arn:aws:ecr-public::444444444444:repository/gateway"},"uri":{"value":"public.ecr.aws/example/gateway"}}`), p)
	if err != nil || out.Registry != "public.ecr.aws/example" || out.URI != "public.ecr.aws/example/gateway" || out.Kind != images.Kind {
		t.Fatalf("output: %+v %v", out, err)
	}
	if _, err := imageOutput([]byte(`{"arn":{"value":"arn:aws:ecr-public::555555555555:repository/gateway"},"uri":{"value":"public.ecr.aws/example/gateway"}}`), p); err == nil {
		t.Fatal("accepted a repository in another account")
	}
	if _, err := imageOutput([]byte(`{"arn":{"value":"arn:aws:ecr-public::444444444444:repository/gateway"},"uri":{"value":"public.ecr.aws/example/other"}}`), p); err == nil {
		t.Fatal("accepted another repository's address")
	}
}

func TestImageDigestCoversRootAndProviderLock(t *testing.T) {
	if len(ImageDigest()) != 64 || ImageDigest() == HostingDigest() {
		t.Fatal("image root requires its own pin")
	}
}
