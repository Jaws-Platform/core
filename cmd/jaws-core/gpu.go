package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Jaws-Platform/contract/gpu"
	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/record"
)

// Private credentials select a dedicated mTLS listener. Never fall back to
// a local bearer token or send a client certificate to a release gateway.
func gpuEndpoint() (string, *tls.Config, error) {
	ca, cert, key := os.Getenv("JAWS_GPU_CA"), os.Getenv("JAWS_GPU_CERT"), os.Getenv("JAWS_GPU_KEY")
	if ca == "" && cert == "" && key == "" {
		origin, err := beaconLocalOrigin()
		return origin, nil, err
	}
	raw := os.Getenv("JAWS_BEACON_URL")
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || raw != "https://"+u.Host || u.User != nil || os.Getenv("JAWS_BEACON_TOKEN") != "" {
		return "", nil, errors.New("private GPU requires a dedicated HTTPS origin without a bearer token")
	}
	pem, err := os.ReadFile(ca)
	roots := x509.NewCertPool()
	if err != nil || !roots.AppendCertsFromPEM(pem) {
		return "", nil, errors.New("invalid GPU CA")
	}
	pair, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		return "", nil, errors.New("invalid GPU client identity")
	}
	return raw, &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{pair}}, nil
}

func gpuHTTP(project, path string, body any) (*http.Response, error) {
	origin, secure, err := gpuEndpoint()
	if err != nil {
		return nil, err
	}
	token := os.Getenv("JAWS_BEACON_TOKEN")
	if secure == nil && !beaconBearerToken.MatchString(token) || !beaconLabel.MatchString(project) {
		return nil, errors.New("missing GPU identity or project")
	}
	method := "GET"
	var data []byte
	if body != nil {
		method = "POST"
		data = gpu.Bytes(body)
	}
	req, err := http.NewRequest(method, origin+"/v1/projects/"+project+"/operations"+path, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if secure == nil {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Accept", gpu.Media)
	req.Header.Set("Content-Type", gpu.Media)
	client := &http.Client{
		Transport:     &http.Transport{DisableKeepAlives: true, TLSClientConfig: secure, DisableCompression: true},
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		defer resp.Body.Close()
		var failure struct{ Error string }
		if json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&failure) == nil && beaconErrorCode.MatchString(failure.Error) {
			return nil, fmt.Errorf("GPU request refused (%s)", failure.Error)
		}
		return nil, fmt.Errorf("unexpected response %d", resp.StatusCode)
	}
	return resp, nil
}

func gpuCall(project, path string, body, out any) error {
	resp, err := gpuHTTP(project, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20+1))
	if err != nil {
		return err
	}
	return gpu.Decode(b, out)
}

func managedPlan(platform *config.Platform, r gpuReview, dir string, frozen []byte, file string, out io.Writer) error {
	if file == "" {
		return errors.New("supply a new --plan file")
	}
	root, err := os.ReadFile(os.Getenv("JAWS_GPU_ROOT"))
	if err != nil {
		return errors.New("missing protected GPU trust root")
	}
	var c gpu.Context
	if err = gpuCall(r.Project, "/context", nil, &c); err != nil {
		return err
	}
	if err = c.Enrollment.Verify(root); err != nil {
		return err
	}
	p := c.Enrollment.Policy
	b := p.Binding
	t := b.Trainer
	entry := platform.Projects[r.Project]
	if !slices.Equal(b.Optional, platform.Pipelines[entry.Jobs[b.Train].Pipeline].Optional) {
		return errors.New("GPU delegation mismatch")
	}
	if b.Project != r.Project || b.Policy != r.Policy || b.ProjectRevision != r.ProjectRevision ||
		b.Repository != r.Repository || b.Region != r.Region || b.Account != r.Account || platform.AccountByID[b.AccountID] != r.Account ||
		b.Environment != r.Environment || b.Window != r.ApprovalSeconds || p.Slots != int(r.Slots) || t.Image != r.Image ||
		!slices.Contains(entry.ImageSources, t.Source) ||
		!reflect.DeepEqual(entry.Training.Users, p.Approvers.Users) ||
		!reflect.DeepEqual(entry.Training.Groups, p.Approvers.Groups) ||
		!reflect.DeepEqual(entry.Recovery.Users, p.Reviewers.Users) || !reflect.DeepEqual(entry.Recovery.Groups, p.Reviewers.Groups) ||
		platform.Pipelines[entry.Jobs[b.Qualify].Pipeline].Issuer != b.Issuer {
		return errors.New("GPU enrollment differs from the reviewed owner and project declarations")
	}
	sel := gpu.Selection{Job: r.Job}
	proof := c.Proof
	if r.Workload == "restore-qualification" {
		proof = nil
		rev, err := exec.Command("git", "--no-replace-objects", "-C", dir, "rev-parse", "--verify", "HEAD^{commit}").Output()
		if err != nil || strings.TrimSpace(string(rev)) != b.Commit || r.Job != b.Qualify || r.Inputs["restore_test"] != t.Test ||
			r.Inputs["fixture"] != t.Fixture || r.Scratch != b.Scratch {
			return errors.New("qualification binding mismatch")
		}
	} else {
		if r.ProjectCommit != b.Commit || r.Job != b.Train || r.Qualification != b.Qualify ||
			r.QualificationProfile != b.Assigned || r.Checkpoints != b.Checkpoints || r.Inputs["output"] != b.Output ||
			r.Inputs["dataset"] != p.Dataset.Dataset || r.Inputs["entrypoint"] != t.Entry {
			return errors.New("training binding mismatch")
		}
		sel.Profile = r.Profile
		sel.Snapshot = r.Snapshot
		sel.Path = r.Config
		sel.Wall = r.Wall.Requested
		sel.Compute = r.GPU.Requested
		if r.Retries != nil {
			sel.Retries = r.Retries.Requested
		}
		// Reuse the exact bytes that matched the Git blob at the reviewed commit.
		sel.Raw = frozen
	}
	v, err := p.Resolve(sel, proof, c.Now)
	if err != nil {
		return err
	}
	if v.Kind != r.Workload || v.Profile.Name != r.Profile || v.Profile.Market != r.Market ||
		v.Profile.Instance != r.Instance || v.Profile.Wall != r.Wall.Ceiling || v.Profile.Compute != r.GPU.Ceiling ||
		v.Wall != r.Wall.Effective || v.Compute != r.GPU.Effective || r.Retries != nil && (v.Retries != r.Retries.Effective ||
		*v.Profile.Retries != r.Retries.Ceiling) {
		return errors.New("profile or limit mismatch")
	}
	if err = record.WriteNew(file, v); err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(struct {
		Plan             gpu.Plan
		SHA256           string
		Occupied, Slots  int
		ApprovalRequired bool
		Retention        string
	}{v, gpu.Hash(v), c.Occupied, p.Slots, true, "indefinite"})
}

const gpuUsage = `Usage: jaws beacon gpu <action> --project NAME [options]

  approve  --request-id KEY --plan FILE --plan-sha256 HASH --evidence GRANT
  submit   --request-id KEY --plan FILE --plan-sha256 HASH
  lookup   --request-id KEY
  status   --operation-id ID
  events   --operation-id ID [--after VERSION]
  cancel   --operation-id ID
  resume   --operation-id ID --evidence REVIEW
  fetch    --operation-id ID --output NEW_DIRECTORY

Use the SHA256 returned by jaws core job plan. Each qualification and training
campaign needs a separate signed approval and spend grant. The submit receipt
contains the operation ID. Use lookup with the same request ID after a lost reply.
Set JAWS_BEACON_URL with JAWS_GPU_CA, JAWS_GPU_CERT and JAWS_GPU_KEY for private mTLS, or JAWS_BEACON_TOKEN for loopback only.`

func runGPU(args []string, out, stderr io.Writer) error {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help") {
		fmt.Fprintln(out, gpuUsage)
		return nil
	}
	if len(args) == 0 {
		return errors.New(gpuUsage)
	}
	action := args[0]
	flags := flag.NewFlagSet("beacon gpu "+action, flag.ContinueOnError)
	flags.SetOutput(stderr)
	opts := map[string]string{}
	names := []string{"project"}
	switch action {
	case "approve", "submit":
		names = append(names, "request-id", "plan", "plan-sha256")
		if action == "approve" {
			names = append(names, "evidence")
		}
	case "lookup":
		names = append(names, "request-id")
	case "status", "cancel", "resume", "events", "fetch":
		names = append(names, "operation-id")
		if action == "resume" {
			names = append(names, "evidence")
		}
		if action == "events" {
			names = append(names, "after")
		}
		if action == "fetch" {
			names = append(names, "output")
		}
	default:
		return errors.New("unknown GPU action")
	}
	for _, name := range names {
		flags.Func(name, name, func(s string) error {
			if opts[name] != "" || s == "" {
				return fmt.Errorf("supply --%s once", name)
			}
			opts[name] = s
			return nil
		})
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	for _, name := range names {
		if opts[name] == "" && name != "after" {
			return fmt.Errorf("missing --%s", name)
		}
	}
	project, id, request := opts["project"], opts["operation-id"], opts["request-id"]
	if id != "" && !beaconOperationID.MatchString(id) || request != "" && !beaconLabel.MatchString(request) {
		return errors.New("invalid identifier")
	}
	path := "/" + id
	var body any
	var result any = &gpu.Status{}
	read := func(name string, dest any) error {
		b, err := os.ReadFile(opts[name])
		if err != nil {
			return err
		}
		return gpu.Decode(b, dest)
	}
	switch action {
	case "approve", "submit":
		var v gpu.Plan
		if err := read("plan", &v); err != nil {
			return err
		}
		if v.Binding.Project != project || gpu.Hash(v) != opts["plan-sha256"] {
			return errors.New("reviewed plan mismatch")
		}
		s := gpu.Submission{Request: request, Plan: v}
		path = ""
		body = s
		result = &gpu.Receipt{}
		if action == "approve" {
			var g gpu.Grant
			if err := read("evidence", &g); err != nil {
				return err
			}
			path = "/approval"
			body = gpu.Approval{Submission: s, Grant: g}
			result = &gpu.Decision{}
		}
	case "lookup":
		path = "/requests/by-key/" + request
	case "events":
		path += "/events"
		result = &[]gpu.Event{}
		if a := opts["after"]; a != "" {
			if _, err := strconv.ParseUint(a, 10, 63); err != nil {
				return err
			}
			path += "?after=" + a
		}
	case "cancel":
		path += "/cancel"
		body = struct{}{}
	case "resume":
		var review gpu.Review
		if err := read("evidence", &review); err != nil {
			return err
		}
		path += "/resume"
		body = review
	case "fetch":
		return fetchGPU(project, id, opts["output"], out)
	}
	if err := gpuCall(project, path, body, result); err != nil {
		return err
	}
	switch v := result.(type) {
	case *gpu.Decision:
		if !reflect.DeepEqual(*v, body.(gpu.Approval).Grant.Decision) {
			return errors.New("approval acknowledgment mismatch")
		}
	case *gpu.Receipt:
		if v.Request != request || v.Plan.Binding.Project != project || v.Digest != opts["plan-sha256"] ||
			!v.Consistent() || !beaconOperationID.MatchString(v.ID) {
			return errors.New("invalid admission receipt")
		}
	case *gpu.Status:
		if v.Receipt.Plan.Binding.Project != project || id != "" && id != v.Receipt.ID ||
			request != "" && request != v.Receipt.Request || !v.Receipt.Consistent() {
			return errors.New("invalid operation response")
		}
	}
	return json.NewEncoder(out).Encode(result)
}

func fetchGPU(project, id, dest string, out io.Writer) error {
	var result gpu.Result
	path := "/" + id + "/result"
	if err := gpuCall(project, path, nil, &result); err != nil {
		return err
	}
	r := result.Receipt
	if r.ID != id || r.Plan.Binding.Project != project || !result.Manifest.Valid(r.OutputPrefix(result.Ordinal)) || result.Manifest.Bytes > 8<<20 {
		return errors.New("wrong result scope")
	}
	if _, err := os.Lstat(dest); !errors.Is(err, os.ErrNotExist) {
		return errors.New("choose a new output directory")
	}
	temp, err := os.MkdirTemp(filepath.Dir(dest), ".verified-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	for i, obj := range append([]gpu.Object{result.Manifest}, result.Parts...) {
		resp, err := gpuHTTP(project, path+"/"+strconv.Itoa(i), nil)
		if err != nil {
			return err
		}
		name := "manifest.json"
		if i > 0 {
			name = fmt.Sprintf("%03d-%s", i, obj.Role)
		}
		local := filepath.Join(temp, name)
		f, err := os.OpenFile(local, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
		if err != nil {
			resp.Body.Close()
			return err
		}
		h := sha256.New()
		n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, obj.Bytes+1))
		if err = errors.Join(err, f.Close(), resp.Body.Close()); err != nil {
			return err
		}
		if n != obj.Bytes || obj.SHA256 != fmt.Sprintf("sha256:%x", h.Sum(nil)) || resp.Header.Get("X-Jaws-Version") != obj.Version {
			return errors.New("artifact version or digest mismatch")
		}
		if i == 0 {
			raw, err := os.ReadFile(local)
			if err != nil {
				return err
			}
			if err = result.Check(raw); err != nil {
				return err
			}
		}
	}
	if err = record.WriteNew(filepath.Join(temp, "provenance.json"), result); err != nil {
		return err
	}
	if err = os.Rename(temp, dest); err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(result)
}
