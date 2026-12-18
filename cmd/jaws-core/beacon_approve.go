package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	templates "github.com/Jaws-Platform/contract/pipeline"
)

const (
	minApproval = 5 * time.Minute
	maxApproval = 7 * 24 * time.Hour
)

// runBeaconApprove shows what a waiting release will change, and signs its
// approval when the person says yes. The key is read only then, and neither
// it nor anything derived from it but its public half is ever printed.
func runBeaconApprove(args []string, in io.Reader, out, stderr io.Writer) int {
	approved, err := beaconApprove(args, in, out, stderr)
	switch {
	case errors.Is(err, flag.ErrHelp):
		return 0
	case err != nil:
		fmt.Fprintf(stderr, "beacon approve failed: %v\n", err)
		return 2
	case !approved:
		fmt.Fprintln(out, "Not approved. Nothing was signed.")
		return 1
	}
	return 0
}

func beaconApprove(args []string, in io.Reader, out, stderr io.Writer) (bool, error) {
	f := flag.NewFlagSet("jaws beacon approve", flag.ContinueOnError)
	f.SetOutput(stderr)
	project := f.String("project", "", "enrolled project of the release")
	id := f.String("operation-id", "", "ID of the release")
	file := f.String("key-file", "", "the approver's Ed25519 private key, in a file that only its owner can read")
	item := f.String("keychain", "", "name of the macOS keychain item that holds the key")
	var flags beaconFlags
	flags.register(f)
	valid := f.Duration("expires-in", 24*time.Hour, "how long the deploy may wait to begin")
	if err := f.Parse(args); err != nil {
		return false, err
	}
	switch {
	case f.NArg() != 0 || !beaconLabel.MatchString(*project) || !beaconOperationID.MatchString(*id):
		return false, errors.New("--project and --operation-id must name one release")
	case (*file == "") == (*item == ""):
		return false, errors.New("use --key-file or --keychain to name the approver's key")
	case *valid < minApproval || *valid > maxApproval:
		return false, errors.New("--expires-in must be from 5m to 168h")
	}

	path := "/v1/projects/" + *project + "/operations/" + *id
	beacon, err := flags.connect()
	if err != nil {
		return false, err
	}
	r, err := readRelease(beacon, path, *project, *id)
	if err != nil {
		return false, err
	}
	a, err := r.approval(time.Now(), *valid)
	if err != nil {
		return false, err
	}
	r.askFor(out, a)
	answer, _ := bufio.NewReader(in).ReadString('\n')
	fmt.Fprintln(out)
	if answer = strings.ToLower(strings.TrimSpace(answer)); answer != "y" && answer != "yes" {
		return false, nil
	}

	key, err := readSigningKey(*file, *item)
	if err != nil {
		return false, err
	}
	envelope, err := templates.Sign(a, key)
	if err != nil {
		return false, err
	}
	body, err := json.Marshal(envelope)
	if err != nil {
		return false, err
	}
	status, data, err := beacon.request(http.MethodPost, path+"/approval", body)
	if err != nil {
		return false, fmt.Errorf("%w. Beacon may have the approval: look with jaws beacon status", err)
	}
	if status != http.StatusAccepted {
		return false, beacon.explain(beaconFailure(status, data))
	}
	var accepted struct {
		Status string `json:"status"`
	}
	if json.Unmarshal(data, &accepted) != nil || accepted.Status != "awaiting_verification" {
		return false, errors.New("Beacon gave an unknown answer. It may have the approval: look with jaws beacon status")
	}
	// Beacon cannot check the signature. Only the Worker can, a few seconds later.
	fmt.Fprintf(out, "Beacon has the approval. Signed with %s\n", templates.FormatPublicKey(key.Public().(ed25519.PublicKey)))
	fmt.Fprintf(out, "The Worker checks the signature before it deploys. If it is not %s's, the release waits again.\n\n", a.Approver)
	if r, err = readRelease(beacon, path, *project, *id); err != nil {
		fmt.Fprintln(out, "Beacon did not show the release. Follow it with jaws beacon status.")
		return true, nil
	}
	return true, r.write(out)
}

var errNoRelease = errors.New("Beacon answered with an operation that is not a release")

// readRelease asks Beacon for one release.
func readRelease(beacon beaconClient, path, project, id string) (*beaconRelease, error) {
	status, data, err := beacon.request(http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, beacon.explain(beaconFailure(status, data))
	}
	r, err := decodeRelease(data, project)
	switch {
	case err != nil:
		return nil, err
	case r == nil:
		return nil, errNoRelease
	case r.OperationID != id:
		return nil, errors.New("Beacon returned a different release")
	}
	return r, nil
}

// approval is what the person would sign. The pipeline that they were shown
// must be the one whose digest they sign.
func (r *beaconRelease) approval(now time.Time, valid time.Duration) (templates.Approval, error) {
	stage := r.current()
	approver := ""
	for _, steps := range r.Pipeline.Stages {
		if steps.Name == r.Stage {
			approver = steps.Approval
		}
	}
	a := templates.Approval{Schema: templates.ApprovalSchema, Project: r.Project, Deployment: r.Deployment, Release: r.OperationID,
		Stage: r.Stage, Attempt: stage.Attempt, Approver: approver, Image: r.Digest, Pipeline: r.PipelineDigest, Enrollment: r.Enrollment,
		ReplacesImage: stage.ReplacesImage, ReplacesRevision: stage.ReplacesRevision, ApprovedAt: now.Unix(), ExpiresAt: now.Add(valid).Unix()}
	switch {
	case r.Status != "waiting" || r.Step != "approval":
		return a, errors.New("the release does not wait for an approval")
	case r.Pipeline.Project != r.Project || r.Pipeline.Deployment != r.Deployment:
		return a, errors.New("the release's pipeline belongs to another project or deployment")
	case templates.Digest(r.Pipeline) != r.PipelineDigest:
		return a, errors.New("the release's pipeline is not the one that its digest names")
	}
	return a, a.Check()
}

// askFor shows what the approval would change, and asks.
func (r *beaconRelease) askFor(out io.Writer, a templates.Approval) {
	_ = r.table(out)
	if r.Reason != "approval_required" {
		fmt.Fprintf(out, "\n%s\n", r.reason())
	}
	fmt.Fprintf(out, "\n%s: %s\n%s-> %s\n", r.Stage, a.ReplacesImage, strings.Repeat(" ", max(0, len(r.Stage)-1)), a.Image)
	for i, stage := range r.Stages {
		if stage.Name != r.Stage {
			continue
		}
		after := strings.Join(r.steps(i)[1:], ", ")
		fmt.Fprintf(out, "  approval by %s, then %s\n", a.Approver, after)
		if stage.WasStopped {
			fmt.Fprintf(out, "  Nothing runs in %s now. Approving starts it.\n", r.Stage)
		}
	}
	fmt.Fprintf(out, "  The deploy may begin until %s. If it fails, the stage may go back to the first image.\n\n",
		time.Unix(a.ExpiresAt, 0).Format("2 January 2006 15:04 MST"))
	fmt.Fprintf(out, "Approve this release for %s? [y/N] ", r.Stage)
}

// readSigningKey reads the key from a protected file or the macOS keychain.
func readSigningKey(file, item string) (ed25519.PrivateKey, error) {
	if item != "" {
		if runtime.GOOS != "darwin" {
			return nil, errors.New("--keychain works on macOS only; use --key-file")
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		// The person may have to allow this. The error says nothing about the key.
		raw, err := exec.CommandContext(ctx, "/usr/bin/security", "find-generic-password", "-s", item, "-w").Output()
		if err != nil {
			return nil, errors.New("the keychain did not give the key: check the item's name and allow the access")
		}
		return parseSigningKey(raw)
	}
	before, err := os.Lstat(file)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || before.Size() > 4096 {
		return nil, fmt.Errorf("%s: expected a regular file with one key", file)
	}
	if before.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s: others can read this key; run chmod 600 on it", file)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	key, err := parseSigningKey(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return key, nil
}

// parseSigningKey reads a PKCS #8 key in PEM, as OpenSSL writes it, or the
// key's 32 bytes in base64. No error repeats any of it.
func parseSigningKey(raw []byte) (ed25519.PrivateKey, error) {
	wrong := errors.New("expected an Ed25519 private key, as PEM from openssl genpkey or as 32 bytes in base64")
	raw = bytes.TrimSpace(raw)
	// The security command prints a secret of several lines as hexadecimal.
	if text, err := hex.DecodeString(string(raw)); err == nil && bytes.HasPrefix(text, []byte("-----BEGIN")) {
		raw = bytes.TrimSpace(text)
	}
	if block, rest := pem.Decode(raw); block != nil {
		parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		key, ok := parsed.(ed25519.PrivateKey)
		if err != nil || !ok || len(bytes.TrimSpace(rest)) != 0 {
			return nil, wrong
		}
		return key, nil
	}
	seed, err := base64.StdEncoding.Strict().DecodeString(string(raw))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, wrong
	}
	return ed25519.NewKeyFromSeed(seed), nil
}
