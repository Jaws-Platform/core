// Package gpuinstall prepares private service directories. It has no cloud
// clients, signing operations, activation switches or submission path.
package gpuinstall

import (
	"bytes"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	api "github.com/Jaws-Platform/contract/gpu"
)

const mount = "/mnt/jaws/"

var invalid = errors.New("private GPU installation refused")
var hash = regexp.MustCompile("^sha256:[0-9a-f]{64}$")
var account = regexp.MustCompile("^[0-9]{12}$")
var functionName = regexp.MustCompile("^[A-Za-z0-9_-]{1,64}$")
var definition = regexp.MustCompile("^[A-Za-z0-9_-]+:[1-9][0-9]*$")
var number = regexp.MustCompile("^[1-9][0-9]*$")

// Site is private operator input. The digest is supplied independently.
type Site struct {
	Project, Account, Region, ToolingAccount                                string
	Origin, CertificateSHA, AuthoritySHA                                    string
	EnrollmentSHA, Controls, WorkerImage, GuardSHA, TransferSHA, CheckerSHA string
	WorkloadRole, AuditRole, JournalBucket, PermitBucket, MeasurementBucket string
	Functions                                                               map[string]string
	Observer                                                                []byte
	Queues                                                                  map[string]Placement
}

type Placement struct {
	Repository, PullRole, GuardChannel string
	Pools                              map[string]Template
}
type Template struct {
	ID, Version, Runtime string
	DiskGiB              int
}
type Report struct {
	Project, Region, Role, SiteSHA, WorkerImage, Config string
	Account, Function, Mode                             string
	PackageSHA, GuardSHA, TransferSHA                   string
	Dispatchable                                        bool
	Files                                               []string
}

func (s Site) validate(e api.Enrollment, root []byte, now int64) error {
	p := e.Policy
	b := p.Binding
	if e.Verify(root) != nil || s.Project != b.Project || s.Account != b.AccountID || s.Region != b.Region ||
		!api.Label.MatchString(s.Region) || s.ToolingAccount == s.Account || !account.MatchString(s.ToolingAccount) {
		return fmt.Errorf("%w: enrollment or identity", invalid)
	}
	if _, err := p.Resolve(api.Selection{Job: b.Qualify}, nil, now); err != nil {
		return fmt.Errorf("%w: qualification limits", invalid)
	}
	if CompatiblePlacements([]api.Policy{p}) != nil {
		return fmt.Errorf("%w: conflicting placements", invalid)
	}
	if !validSnapshot(p) {
		return fmt.Errorf("%w: dataset", invalid)
	}
	u, err := url.Parse(s.Origin)
	if err != nil || u.Hostname() == "" || u.User != nil || s.Origin != "https://"+u.Host {
		return fmt.Errorf("%w: origin", invalid)
	}
	for _, v := range []string{s.CertificateSHA, s.AuthoritySHA, s.EnrollmentSHA, s.Controls, s.WorkerImage, s.GuardSHA, s.TransferSHA, s.CheckerSHA} {
		if !hash.MatchString(v) {
			return fmt.Errorf("%w: artifact pin", invalid)
		}
	}
	if s.GuardSHA == s.TransferSHA || s.CheckerSHA == s.GuardSHA || s.CheckerSHA == s.TransferSHA {
		return fmt.Errorf("%w: tool separation", invalid)
	}
	if len(s.Observer) != ed25519.PublicKeySize || bytes.Equal(s.Observer, root) || bytes.Equal(s.Observer, p.SpendKey) ||
		bytes.Equal(s.Observer, p.ProofKey) || bytes.Equal(s.Observer, make([]byte, 32)) {
		return fmt.Errorf("%w: observer authority", invalid)
	}
	worker := false
	for _, who := range p.People {
		worker = worker || (who.Worker && !who.Human)
		if bytes.Equal(s.Observer, who.Key) {
			return fmt.Errorf("%w: observer separation", invalid)
		}
	}
	if !worker {
		return fmt.Errorf("%w: enrolled Worker", invalid)
	}
	stores := map[string]bool{}
	for _, bucket := range []string{b.Bucket, s.JournalBucket, s.PermitBucket, s.MeasurementBucket} {
		if !api.Label.MatchString(bucket) || stores[bucket] {
			return fmt.Errorf("%w: storage", invalid)
		}
		stores[bucket] = true
	}
	if len(s.Functions) != 4 {
		return fmt.Errorf("%w: functions", invalid)
	}
	identities := map[string]bool{}
	for _, role := range []string{"worker", "verifier", "inspector", "watchdog"} {
		owner := s.ToolingAccount
		if role == "watchdog" {
			owner = s.Account
		}
		arn := s.Functions[role]
		prefix := "arn:aws:lambda:" + s.Region + ":" + owner + ":function:"
		name, revision, ok := strings.Cut(strings.TrimPrefix(arn, prefix), ":")
		if !strings.HasPrefix(arn, prefix) || !ok || !functionName.MatchString(name) || !number.MatchString(revision) || identities[prefix+name] {
			return fmt.Errorf("%w: function placement", invalid)
		}
		identities[prefix+name] = true
	}
	if len(p.Profiles) == 0 || strings.EqualFold(s.WorkloadRole, s.AuditRole) || !api.Label.MatchString(s.WorkloadRole) || !api.Label.MatchString(s.AuditRole) {
		return fmt.Errorf("%w: roles", invalid)
	}
	roles := map[string]bool{strings.ToLower(s.WorkloadRole): true, strings.ToLower(s.AuditRole): true}
	profiles := []api.Profile{p.TestProfile}
	for name, a := range p.Profiles {
		price := p.Prices[name]
		if a.Name != name || a.Definition == p.TestProfile.Definition || strings.EqualFold(a.Role, p.TestProfile.Role) || !trainingLimits(a, price, now) {
			return fmt.Errorf("%w: profile price or identity", invalid)
		}
		profiles = append(profiles, a)
	}
	used := map[string]bool{}
	pools := map[string]string{}
	for _, a := range profiles {
		if roles[strings.ToLower(a.Role)] || !api.Label.MatchString(a.Role) || a.NativeAttempts != 1 || a.GPUs != 1 || a.Image != b.Trainer.Image ||
			a.Runtime != b.Trainer.Runtime || a.DiskGiB <= 0 || len(a.Environments) == 0 {
			return fmt.Errorf("%w: profile", invalid)
		}
		q, ok := s.Queues[a.Queue]
		if !ok || !api.Label.MatchString(a.Queue) || q.GuardChannel != "isolated-host-v1" || !api.Path(q.Repository) ||
			!api.Label.MatchString(q.PullRole) || roles[strings.ToLower(q.PullRole)] || len(q.Pools) != len(a.Environments) {
			return fmt.Errorf("%w: queue", invalid)
		}
		used[a.Queue] = true
		for _, other := range profiles {
			if strings.EqualFold(q.PullRole, other.Role) {
				return fmt.Errorf("%w: pull role", invalid)
			}
		}
		for _, v := range a.Environments {
			if v != "ec2/"+a.Market+"/"+a.Instance {
				return fmt.Errorf("%w: environment", invalid)
			}
		}
		prefix := "arn:aws:batch:" + s.Region + ":" + s.Account + ":compute-environment/"
		for arn, t := range q.Pools {
			if !strings.HasPrefix(arn, prefix) || !api.Label.MatchString(strings.TrimPrefix(arn, prefix)) || !strings.HasPrefix(t.ID, "lt-") ||
				!api.Label.MatchString(t.ID) || !number.MatchString(t.Version) || t.Runtime != a.Runtime || t.DiskGiB != a.DiskGiB {
				return fmt.Errorf("%w: pool template", invalid)
			}
			if prior := pools[arn]; prior != "" && prior != a.Queue {
				return fmt.Errorf("%w: pool separation", invalid)
			}
			pools[arn] = a.Queue
		}
	}
	if len(used) != len(s.Queues) {
		return fmt.Errorf("%w: queue inventory", invalid)
	}
	return nil
}

// Qualification alone does not exercise the training snapshot. Enforce
// the same inventory and manifest invariants as the training resolver.
func validSnapshot(p api.Policy) bool {
	d := p.Dataset
	prefix := d.Dataset + "/"
	return d.ID != "" && d.Split == "train" && d.Rows > 0 && d.Producer != "" && hash.MatchString(d.Audit) &&
		p.Manifest.Role == "data-manifest" && p.Manifest.Valid(prefix) && p.Manifest.SHA256 == api.Hash(d) &&
		p.Manifest.Bytes == int64(len(api.Bytes(d))) && api.Inventory(d.Members, p.Binding.Trainer.Inputs, prefix) == nil
}

// Check unselected profiles as well. Only the signed qualification
// can be resolved directly without a restore pass.
func trainingLimits(a api.Profile, r api.Price, now int64) bool {
	if !api.Label.MatchString(a.Name) || a.Revision == "" || !api.Label.MatchString(a.Instance) || !definition.MatchString(a.Definition) ||
		a.CPU <= 0 || a.MemoryMiB <= 0 || a.Wall <= 0 || a.Wall > 31536000 || a.Compute <= 0 || a.Compute > 1<<30 {
		return false
	}
	switch a.Market {
	case "on-demand":
		if a.Retries != nil {
			return false
		}
	case "spot":
		if a.Retries == nil || *a.Retries < 0 || *a.Retries > 1<<30 {
			return false
		}
	default:
		return false
	}
	if r.Currency != "USD" || r.Source == "" || r.Exclusions == "" || r.At <= 0 || r.At > now || r.Until <= now ||
		r.Hourly <= 0 || r.Conservative < r.Hourly || r.Conservative > 1e9 || r.Hosts < 1 || r.Hosts > 10 || r.Drain < 0 ||
		r.Drain > 86400 {
		return false
	}
	return max(api.Cost(a.Compute, r.Hourly), api.Cost((a.Wall+r.Drain)*r.Hosts, r.Conservative)) <= r.Allowance
}

// tls.X509KeyPair and CertPool accept the first usable material even
// when other credentials have been concatenated to the same file. Never
// copy extra keys or hidden payloads into the Worker directory.
func rolePEM(data []byte, key, authority bool) bool {
	count := 0
	for rest := bytes.TrimSpace(data); len(rest) > 0; {
		if !bytes.HasPrefix(rest, []byte("-----BEGIN ")) {
			return false
		}
		block, next := pem.Decode(rest)
		if block == nil || len(block.Headers) != 0 || bytes.Count(rest[:len(rest)-len(next)], []byte("-----BEGIN ")) != 1 {
			return false
		}
		count++
		if key {
			if count != 1 || (block.Type != "PRIVATE KEY" && block.Type != "RSA PRIVATE KEY" && block.Type != "EC PRIVATE KEY") {
				return false
			}
		} else {
			if block.Type != "CERTIFICATE" {
				return false
			}
			cert, err := x509.ParseCertificate(block.Bytes)
			if err != nil || ((authority || count > 1) && !cert.IsCA) {
				return false
			}
		}
		rest = bytes.TrimSpace(next)
	}
	return count > 0
}

func (s Site) files(source *os.File, role string, root, enrollment []byte, e api.Enrollment) (map[string][]byte, error) {
	files := map[string][]byte{}
	b := e.Policy.Binding
	base := map[string]any{"Project": b.Project,
		"Account":        b.AccountID,
		"Region":         b.Region,
		"ToolingAccount": s.ToolingAccount,
		"WorkloadRole":   s.WorkloadRole,
		"Verifier":       s.Functions["verifier"],
		"Root":           root,
		"Enrollment":     mount + "enrollment",
		"JournalBucket":  s.JournalBucket,
		"PermitBucket":   s.PermitBucket,
		"Bucket":         b.Bucket,
		"DatasetBucket":  b.Bucket,
		"DatasetAccount": b.AccountID,
		"DatasetPrefix":  e.Policy.Dataset.Dataset,
		"Queues":         s.Queues}
	if role != "inspector" && role != "observer" {
		files["enrollment"] = enrollment
	}
	var cfg any = base
	switch role {
	case "worker":
		ca, err := read(source, "ca", 1<<20)
		if err != nil || api.Sum(ca) != s.AuthoritySHA || !rolePEM(ca, false, true) {
			return nil, invalid
		}
		cert, err := read(source, "certificate", 1<<20)
		if err != nil || api.Sum(cert) != s.CertificateSHA || !rolePEM(cert, false, false) {
			return nil, invalid
		}
		key, err := read(source, "key", 1<<20)
		if err != nil || !rolePEM(key, true, false) {
			return nil, invalid
		}
		pair, err := tls.X509KeyPair(cert, key)
		if err != nil || pair.Leaf == nil || pair.Leaf.IsCA || time.Now().Before(pair.Leaf.NotBefore) || !time.Now().Before(pair.Leaf.NotAfter) ||
			len(pair.Leaf.ExtKeyUsage) > 0 && !slices.Contains(pair.Leaf.ExtKeyUsage, x509.ExtKeyUsageClientAuth) && !slices.Contains(pair.Leaf.ExtKeyUsage, x509.ExtKeyUsageAny) {
			return nil, invalid
		}
		// A client key must never double as a signing authority.
		if k, ok := pair.Leaf.PublicKey.(ed25519.PublicKey); ok {
			if bytes.Equal(k, root) || bytes.Equal(k, s.Observer) || bytes.Equal(k, e.Policy.SpendKey) || bytes.Equal(k, e.Policy.ProofKey) {
				return nil, invalid
			}
			for _, who := range e.Policy.People {
				if bytes.Equal(k, who.Key) {
					return nil, invalid
				}
			}
		}
		base["Origin"] = s.Origin
		for name, data := range map[string][]byte{"CA": ca, "Certificate": cert, "Key": key} {
			files[strings.ToLower(name)] = data
			base[name] = mount + strings.ToLower(name)
		}
	case "inspector":
		data, err := read(source, "checker", 256<<20)
		if err != nil || api.Sum(data) != s.CheckerSHA {
			return nil, invalid
		}
		files["checker"] = data
		cfg = map[string]any{"Project": b.Project,
			"Account": b.AccountID,
			"Region":  b.Region,
			"Bucket":  b.Bucket,
			"Image":   b.Trainer.Image,
			"Program": mount + "checker",
			"Digest":  s.CheckerSHA}
	case "verifier", "observer":
		expected := e.Policy.ProofKey
		if role == "observer" {
			expected = s.Observer
		}
		seed, err := read(source, role+".seed", 32)
		if err != nil || len(seed) != 32 || !bytes.Equal(ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey), expected) {
			return nil, invalid
		}
		files["seed"] = seed
		if role == "verifier" {
			cfg = map[string]any{"Base": base,
				"AuditRole":         s.AuditRole,
				"MeasurementBucket": s.MeasurementBucket,
				"Controls":          s.Controls,
				"Inspector":         s.Functions["inspector"],
				"Observer":          s.Observer,
				"SeedFile":          mount + "seed"}
		} else {
			cfg = map[string]any{"Project": b.Project,
				"Account":        b.AccountID,
				"Region":         b.Region,
				"ToolingAccount": s.ToolingAccount,
				"Bucket":         s.MeasurementBucket,
				"Observer":       s.Observer,
				"SeedFile":       mount + "seed",
				"SampleFile":     "/run/jaws-observer/sample.json"}
		}
	case "guard":
		files["host.json"] = api.Bytes(map[string]any{"Observer": s.Observer,
			"GuardSHA":      s.GuardSHA,
			"Controls":      s.Controls,
			"EnrollmentSHA": s.EnrollmentSHA,
			"ConfigSHA":     api.Hash(base)})
	case "watchdog":
	default:
		return nil, invalid
	}
	files[role+".json"] = api.Bytes(cfg)
	return files, nil
}

// Prepare writes a new role directory only after validating every input.
// The separately supplied hash pins the site. No role has activation power.
func Prepare(source, expected, role, dest string, root []byte) (Report, error) {
	var zero Report
	if source != filepath.Clean(source) || dest != filepath.Clean(dest) || dest == "." || dest == ".." {
		return zero, fmt.Errorf("%w: unclean path", invalid)
	}
	src, err := privateDir(source)
	if err != nil {
		return zero, fmt.Errorf("%w: source directory", invalid)
	}
	defer src.Close()
	raw, err := read(src, "site.json", 1<<20)
	var s Site
	if err != nil || api.Sum(raw) != expected || api.Decode(raw, &s) != nil {
		return zero, fmt.Errorf("%w: site pin or schema", invalid)
	}
	raw, err = read(src, "enrollment", 8<<20)
	var e api.Enrollment
	if err != nil || api.Sum(raw) != s.EnrollmentSHA || api.Decode(raw, &e) != nil {
		return zero, fmt.Errorf("%w: enrollment pin or schema", invalid)
	}
	if err := s.validate(e, root, time.Now().Unix()); err != nil {
		return zero, err
	}
	files, err := s.files(src, role, root, raw, e)
	if err != nil {
		return zero, fmt.Errorf("%w: role inputs", invalid)
	}
	d, err := privateDir(filepath.Dir(dest))
	if err != nil {
		return zero, fmt.Errorf("%w: destination parent", invalid)
	}
	defer d.Close()
	result := Report{Project: s.Project, Region: s.Region, Role: role, SiteSHA: expected, WorkerImage: s.WorkerImage, Config: mount + role + ".json"}
	result.Account = s.ToolingAccount
	if role == "watchdog" || role == "guard" {
		result.Account = s.Account
	}
	result.Function = s.Functions[role]
	if result.Function != "" {
		result.Mode = "private-gpu"
		if role != "worker" {
			result.Mode += "-" + role
		}
	}
	if role == "guard" {
		result.PackageSHA = api.Sum(files["host.json"])
		result.GuardSHA = s.GuardSHA
		result.TransferSHA = s.TransferSHA
	}
	for name := range files {
		result.Files = append(result.Files, name)
	}
	slices.Sort(result.Files)
	if err := publish(d, filepath.Base(dest), files); err != nil {
		return zero, fmt.Errorf("cannot publish GPU role directory: %w", err)
	}
	return result, nil
}
