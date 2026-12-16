package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"

	templates "github.com/Jaws-Platform/contract/pipeline"
)

var (
	beaconLabel        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	beaconECRSource    = regexp.MustCompile(`^[0-9]{12}\.dkr\.ecr\.[a-z0-9-]+\.amazonaws\.com/[a-z0-9]+([._/-][a-z0-9]+)*$`)
	beaconDigest       = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	beaconOperationID  = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	beaconLegacyID     = regexp.MustCompile(`^r-[0-9a-f]{64}$`)
	beaconErrorCode    = regexp.MustCompile(`^[a-z][a-z0-9_]{0,127}$`)
	beaconBearerToken  = regexp.MustCompile(`^[!-~]+$`)
	beaconGatewayHost  = regexp.MustCompile(`^[a-z0-9]+\.execute-api\.([a-z0-9-]+)\.amazonaws\.com$`)
	beaconGatewayStage = regexp.MustCompile(`^/[A-Za-z0-9_-]{1,128}/?$`)
)

// beaconTimeout bounds one request. Beacon's proxy may take 12 seconds to
// answer, after a cold start that its own limit leaves out. submitPause is the
// wait before a submission is repeated. The publish-image action allows for two
// requests and the pause. Tests shorten both.
var beaconTimeout, submitPause = 20 * time.Second, 2 * time.Second

type beaconOperationInput struct {
	project, operationID string
	requestID, digest    string
	publication          beaconPublication
	pipelineFile         string
	pipeline             *templates.Project
	json                 bool // print the body of a release too
}

type beaconPublication struct {
	SourceRepository string `json:"source_repository"`
	Deployment       string `json:"deployment"`
	PolicyRevision   string `json:"policy_revision"`
	EvidenceDigest   string `json:"evidence_digest,omitempty"`
}

func (p beaconPublication) valid() bool {
	return len(p.SourceRepository) <= 350 && beaconECRSource.MatchString(p.SourceRepository) &&
		beaconLabel.MatchString(p.Deployment) && beaconLabel.MatchString(p.PolicyRevision) &&
		(p.EvidenceDigest == "" || beaconDigest.MatchString(p.EvidenceDigest))
}

func beaconOperationCommand(command string, args []string, out, stderr io.Writer) error {
	f := flag.NewFlagSet("jaws beacon "+command, flag.ContinueOnError)
	f.SetOutput(stderr)
	var input beaconOperationInput
	f.StringVar(&input.project, "project", "", "enrolled project of the operation")
	if command != "submit" {
		f.BoolVar(&input.json, "json", false, "print Beacon's answer as JSON")
	}
	if command == "submit" {
		f.StringVar(&input.requestID, "request-id", "", "stable request ID to reuse when retrying")
		f.StringVar(&input.digest, "digest", "", "immutable image digest as sha256:HEX")
		f.StringVar(&input.publication.SourceRepository, "source-repository", "", "owner-bound publishing repository URI")
		f.StringVar(&input.publication.Deployment, "deployment", "", "enrolled container deployment")
		f.StringVar(&input.publication.PolicyRevision, "policy-revision", "", "approved CI enrollment revision")
		f.StringVar(&input.publication.EvidenceDigest, "evidence-digest", "", "SHA-256 of optional build evidence")
		f.StringVar(&input.pipelineFile, "pipeline", "", "JSON file with the pipeline that jaws core inputs printed")
	} else {
		f.StringVar(&input.operationID, "operation-id", "", "ID returned by jaws beacon submit")
	}
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("beacon %s takes no positional arguments", command)
	}
	return runBeaconOperation(command, input, out, stderr)
}

func validBeaconOperationID(command, id string) bool {
	return beaconOperationID.MatchString(id) || command == "status" && beaconLegacyID.MatchString(id)
}

func beaconLocalOrigin() (string, error) {
	origin, err := url.Parse(os.Getenv("JAWS_BEACON_URL"))
	if err == nil && origin.Scheme == "http" && origin.Hostname() == "127.0.0.1" && origin.User == nil &&
		(origin.Path == "" || origin.Path == "/") && origin.RawPath == "" && !origin.ForceQuery &&
		origin.RawQuery == "" && origin.Fragment == "" && origin.RawFragment == "" {
		port, err := strconv.Atoi(origin.Port())
		if err == nil && port >= 1 && port <= 65535 {
			return "http://" + origin.Host, nil
		}
	}
	return "", errors.New("JAWS_BEACON_URL must be an HTTP origin on 127.0.0.1 with an explicit port")
}

func beaconOrigin() (origin, region string, err error) {
	if raw := os.Getenv("JAWS_BEACON_URL"); strings.HasPrefix(raw, "https://") {
		endpoint, parseError := url.Parse(raw)
		if parseError == nil && endpoint.User == nil && endpoint.RawPath == "" && endpoint.RawQuery == "" &&
			!endpoint.ForceQuery && endpoint.Fragment == "" && beaconGatewayStage.MatchString(endpoint.Path) {
			if host := beaconGatewayHost.FindStringSubmatch(endpoint.Host); len(host) == 2 {
				return strings.TrimSuffix(raw, "/"), host[1], nil
			}
		}
		return "", "", errors.New("JAWS_BEACON_URL must be an HTTPS execute-api stage URL")
	}
	origin, err = beaconLocalOrigin()
	return origin, "", err
}

func runBeaconOperation(command string, input beaconOperationInput, out, stderr io.Writer) error {
	if !beaconLabel.MatchString(input.project) {
		return errors.New("--project must be a valid enrolled project label")
	}
	method := http.MethodGet
	path := "/v1/projects/" + input.project + "/operations"
	var body []byte
	if command == "submit" {
		if !beaconLabel.MatchString(input.requestID) || !beaconDigest.MatchString(input.digest) {
			return errors.New("submit requires --request-id and --digest with 64 lowercase SHA-256 hex digits")
		}
		var pipeline json.RawMessage
		if input.pipelineFile != "" {
			if input.publication == (beaconPublication{}) {
				return errors.New("--pipeline needs --source-repository, --deployment and --policy-revision")
			}
			raw, err := os.ReadFile(input.pipelineFile)
			if err != nil {
				return err
			}
			written, err := templates.DecodeProject(raw)
			if err != nil {
				return fmt.Errorf("%s: %w", input.pipelineFile, err)
			}
			input.pipeline, pipeline = &written, raw
		}
		var publication *beaconPublication
		if input.publication != (beaconPublication{}) {
			if !input.publication.valid() {
				return errors.New("CI submission requires a valid --source-repository, --deployment and --policy-revision")
			}
			publication = &input.publication
		}
		payload, err := json.Marshal(struct {
			RequestID   string             `json:"request_id"`
			Digest      string             `json:"digest"`
			Publication *beaconPublication `json:"publication,omitempty"`
			Pipeline    json.RawMessage    `json:"pipeline,omitempty"`
		}{RequestID: input.requestID, Digest: input.digest, Publication: publication, Pipeline: pipeline})
		if err != nil {
			return err
		}
		method, body = http.MethodPost, payload
	} else {
		if !validBeaconOperationID(command, input.operationID) {
			if command == "status" {
				return errors.New("--operation-id must be a Beacon operation ID or legacy release ID")
			}
			return errors.New("--operation-id must be the ID returned by jaws beacon submit")
		}
		path += "/" + input.operationID
		if command == "cancel" || command == "retry" {
			path += "/" + command
			method, body = http.MethodPost, []byte("{}")
		}
	}
	code, data, err := beaconRequest(method, path, body)
	if command == "submit" && answerLost(code, err) {
		// Beacon may have the submission. It answers a repeated request ID with
		// the original operation, which no other command can count on.
		reason := err
		if reason == nil {
			reason = beaconFailure(code, data)
		}
		fmt.Fprintf(stderr, "No answer about the submission: %v. Sending it once more with the same request ID.\n", reason)
		time.Sleep(submitPause)
		code, data, err = beaconRequest(method, path, body)
	}
	if err != nil {
		return err
	}
	return writeBeaconOperation(out, command, input, code, data)
}

// lostAnswer is the error of a request that was sent and not answered in full.
type lostAnswer struct{ error }

func (e lostAnswer) Unwrap() error { return e.error }

// answerLost reports whether Beacon may have acted on a request without the
// caller learning of it. The proxy and the API gateway answer 502 to 504 when
// Beacon did not answer them.
func answerLost(code int, err error) bool {
	var lost lostAnswer
	return errors.As(err, &lost) || err == nil && code >= http.StatusBadGateway && code <= http.StatusGatewayTimeout
}

// beaconRequest signs and sends one request, and returns Beacon's answer.
func beaconRequest(method, path string, body []byte) (int, []byte, error) {
	origin, region, err := beaconOrigin()
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequest(method, origin+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if region == "" {
		token := os.Getenv("JAWS_BEACON_TOKEN")
		if !beaconBearerToken.MatchString(token) {
			return 0, nil, errors.New("JAWS_BEACON_TOKEN must contain a valid local bearer token")
		}
		req.Header.Set("Authorization", "Bearer "+token)
	} else {
		ctx := req.Context()
		cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
		if err != nil {
			return 0, nil, err
		}
		credentials, err := cfg.Credentials.Retrieve(ctx)
		if err != nil {
			return 0, nil, err
		}
		hash := sha256.Sum256(body)
		if err := v4.NewSigner().SignHTTP(ctx, credentials, req, hex.EncodeToString(hash[:]), "execute-api", region, time.Now()); err != nil {
			return 0, nil, err
		}
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport,
		Timeout:   beaconTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, lostAnswer{fmt.Errorf("contact Beacon: %w", err)}
	}
	defer resp.Body.Close()
	const maxResponse = 64 << 10
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return 0, nil, lostAnswer{fmt.Errorf("read Beacon response: %w", err)}
	}
	if len(data) > maxResponse {
		return 0, nil, errors.New("Beacon response exceeded 64 KiB")
	}
	return resp.StatusCode, data, nil
}

func writeBeaconOperation(out io.Writer, command string, input beaconOperationInput, code int, data []byte) error {
	success := code == http.StatusOK || (command == "submit" && code == http.StatusCreated) ||
		(command == "cancel" && code == http.StatusAccepted)
	if !success {
		return beaconFailure(code, data)
	}
	release, err := decodeRelease(data, input.project)
	if err != nil {
		return err
	}
	if release != nil {
		return writeBeaconRelease(out, command, input, release, data)
	}
	if command == "retry" || input.pipeline != nil {
		return errNoRelease
	}
	var operation struct {
		Project     string             `json:"project"`
		OperationID string             `json:"operation_id"`
		RequestID   string             `json:"request_id"`
		Digest      string             `json:"digest"`
		Status      string             `json:"status"`
		ReadOnly    bool               `json:"read_only"`
		Publication *beaconPublication `json:"publication"`
	}
	if json.Unmarshal(data, &operation) != nil || operation.Project != input.project ||
		!validBeaconOperationID(command, operation.OperationID) || !beaconDigest.MatchString(operation.Digest) || operation.Status == "" ||
		beaconLegacyID.MatchString(operation.OperationID) && !operation.ReadOnly {
		return errors.New("invalid Beacon operation response")
	}
	if command == "submit" && (input.requestID != operation.RequestID || input.digest != operation.Digest) ||
		command != "submit" && input.operationID != operation.OperationID {
		return errors.New("Beacon returned a different operation")
	}
	if command == "submit" && input.publication != (beaconPublication{}) &&
		(operation.Publication == nil || *operation.Publication != input.publication) {
		return errors.New("Beacon acknowledged different image publication evidence")
	}
	if command == "cancel" && (code == http.StatusOK && operation.Status != "cancelled" ||
		code == http.StatusAccepted && operation.Status != "cancelling") {
		return errors.New("Beacon returned an unexpected cancellation state")
	}
	return writeJSON(out, data)
}

func writeJSON(out io.Writer, data []byte) error {
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(json.RawMessage(data))
}

// writeBeaconRelease prints a release for a person, and for a program after a
// submission.
func writeBeaconRelease(out io.Writer, command string, input beaconOperationInput, r *beaconRelease, data []byte) error {
	switch {
	case command != "submit" && input.operationID != r.OperationID,
		command == "submit" && (input.requestID != r.RequestID || input.digest != r.Digest):
		return errors.New("Beacon returned a different release")
	case command == "submit" && (r.Publication == nil || *r.Publication != input.publication):
		return errors.New("Beacon acknowledged different image publication evidence")
	case command == "submit" && (input.pipeline == nil || !r.runs(*input.pipeline)):
		return errors.New("Beacon acknowledged a different pipeline")
	case command == "submit" || input.json:
		return writeJSON(out, data)
	}
	return r.write(out)
}
