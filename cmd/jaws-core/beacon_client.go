package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"

	"github.com/Jaws-Platform/core/internal/userconfig"
)

// awsIdentityVariables each name an AWS identity, in the AWS SDK's order. CI and
// a person's own session set one of them, and a profile that nobody asked for
// must not replace it.
var awsIdentityVariables = []string{"AWS_ACCESS_KEY_ID", "AWS_ACCESS_KEY", "AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_PROFILE", "AWS_DEFAULT_PROFILE",
	"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", "AWS_CONTAINER_CREDENTIALS_FULL_URI"}

// environmentIdentity is the identity that the AWS SDK takes from the
// environment. Only the name of a profile is shown. The others hold secrets or
// paths.
func environmentIdentity() setting {
	secret := os.Getenv("AWS_SECRET_ACCESS_KEY") != "" || os.Getenv("AWS_SECRET_KEY") != ""
	var keyAlone setting
	for _, name := range awsIdentityVariables {
		value := os.Getenv(name)
		switch {
		case value == "":
		case strings.HasPrefix(name, "AWS_ACCESS_KEY") && !secret:
			keyAlone.source = name // the SDK skips it, but somebody meant to sign with it
		case strings.HasSuffix(name, "_PROFILE"):
			return setting{value: value, source: name}
		default:
			return setting{source: name}
		}
	}
	return keyAlone
}

// beaconFlags choose a Beacon on the command line.
type beaconFlags struct{ profile, url string }

func (b *beaconFlags) register(f *flag.FlagSet) {
	requiredValue(f, "profile", "`NAME` of a profile that jaws configure saved", &b.profile)
	requiredValue(f, "beacon-url", "`URL` of the Beacon API, instead of the profile's", &b.url)
}

// requiredValue refuses an empty value. An unset shell variable would otherwise
// select another Beacon.
func requiredValue(f *flag.FlagSet, name, help string, target *string) {
	f.Func(name, help, func(value string) error {
		if value == "" {
			return fmt.Errorf("--%s needs a value", name)
		}
		*target = value
		return nil
	})
}

// profileSetting is the name of the profile to use.
func (b beaconFlags) profileSetting() setting {
	if b.profile != "" {
		return setting{value: b.profile, source: "--profile"}
	}
	if name := os.Getenv("JAWS_PROFILE"); name != "" {
		return setting{value: name, source: "JAWS_PROFILE"}
	}
	return setting{value: "default", source: "default"}
}

// setting is one value and where it came from. The source is empty when nothing
// sets it.
type setting struct {
	value, source string
	fromFile      bool
}

type beaconSettings struct{ profile, url, awsProfile setting }

// settings finds the value of each setting that wins. A flag beats the
// environment, and the environment beats the file. --profile is a flag, so the
// profile it names beats the environment too. The file is opened only when a
// value is still needed, or always for jaws configure list.
func (b beaconFlags) settings(always bool) (beaconSettings, error) {
	s := beaconSettings{profile: b.profileSetting()}
	asked := b.profile != ""
	named := s.profile.source != "default"

	identity := environmentIdentity()
	if !asked {
		s.awsProfile = identity
	}

	if b.url != "" {
		s.url = setting{value: b.url, source: "--beacon-url"}
	} else if raw := os.Getenv("JAWS_BEACON_URL"); raw != "" && !asked {
		s.url = setting{value: raw, source: "JAWS_BEACON_URL"}
	}
	signed := true // only a loopback address is not
	if s.url.source != "" {
		_, region, err := userconfig.ParseAddress(s.url.value)
		if err != nil {
			return s, fmt.Errorf("%s %w", s.url.source, err)
		}
		signed = region != ""
	}

	if always || named || s.url.source == "" || signed && s.awsProfile.source == "" {
		path, profile, err := savedProfile(s.profile.value, named)
		if err != nil {
			return s, err
		}
		if s.url.source == "" && profile.BeaconURL != "" {
			s.url = setting{profile.BeaconURL, path, true}
		}
		if s.awsProfile.source == "" && profile.AWSProfile != "" {
			s.awsProfile = setting{profile.AWSProfile, path, true}
		}
	}
	if s.awsProfile.source == "" {
		s.awsProfile = identity
	}
	return s, nil
}

// savedProfile reads one profile. Only a profile that somebody named, or a file
// that JAWS_CONFIG_FILE names, has to exist.
func savedProfile(name string, named bool) (string, userconfig.Profile, error) {
	none := userconfig.Profile{}
	path, explicit, err := userconfig.Path()
	if err != nil {
		if named {
			return "", none, fmt.Errorf("find the configuration file: %w", err)
		}
		return "", none, nil
	}
	if _, err := os.Stat(path); err != nil && !named && !explicit {
		return path, none, nil // nobody asked for it, and HOME may be out of reach
	}
	file, err := userconfig.Load(path)
	switch {
	case errors.Is(err, fs.ErrNotExist) && explicit:
		return path, none, missingConfigFile(path)
	case errors.Is(err, fs.ErrNotExist) && named:
		return path, none, fmt.Errorf("no profile %q: %s does not exist. Run jaws configure --profile %[1]s", name, path)
	case err != nil:
		return path, none, err
	}
	profile, ok := file.Profile(name)
	if !ok && named {
		var names []string
		for _, p := range file.Profiles {
			names = append(names, p.Name)
		}
		return path, none, fmt.Errorf("no profile %q in %s. It has: %s", name, path, strings.Join(names, ", "))
	}
	return path, profile, nil
}

func missingConfigFile(path string) error {
	return fmt.Errorf("JAWS_CONFIG_FILE names %s, which does not exist", path)
}

// beaconClient sends requests to one Beacon. awsProfile is set only when it came
// from the file and signs the requests. profile names the JAWS profile that holds it.
type beaconClient struct{ origin, region, profile, awsProfile string }

func (b beaconFlags) connect() (beaconClient, error) {
	s, err := b.settings(false)
	if err != nil {
		return beaconClient{}, err
	}
	if s.url.source == "" {
		if s.profile.source != "default" {
			return beaconClient{}, fmt.Errorf("profile %q has no beacon_url. Run jaws configure --profile %[1]s, or pass --beacon-url", s.profile.value)
		}
		return beaconClient{}, errors.New("No Beacon address. Run jaws configure, or set JAWS_BEACON_URL.")
	}
	c := beaconClient{profile: s.profile.value}
	if c.origin, c.region, err = userconfig.ParseAddress(s.url.value); err != nil {
		return beaconClient{}, fmt.Errorf("%s %w", s.url.source, err)
	}
	if s.awsProfile.fromFile && c.region != "" {
		c.awsProfile = s.awsProfile.value
	}
	return c, nil
}

func (c beaconClient) credentials(ctx context.Context) (aws.Credentials, error) {
	options := []func(*awsconfig.LoadOptions) error{awsconfig.WithRegion(c.region)}
	if c.awsProfile != "" {
		options = append(options, awsconfig.WithSharedConfigProfile(c.awsProfile))
	}
	var credentials aws.Credentials
	cfg, err := awsconfig.LoadDefaultConfig(ctx, options...)
	if err == nil {
		credentials, err = cfg.Credentials.Retrieve(ctx)
	}
	if err != nil && c.awsProfile != "" {
		err = fmt.Errorf("AWS profile %q from JAWS profile %q: %w", c.awsProfile, c.profile, err)
	}
	return credentials, err
}

// explain adds to a 403 which profiles signed the request. They are easy to
// mix up, and nothing else in the answer shows them.
func (c beaconClient) explain(err error) error {
	var refusal *beaconRefusal
	if c.awsProfile == "" || !errors.As(err, &refusal) || refusal.status != http.StatusForbidden {
		return err
	}
	return &beaconRefusal{refusal.status, fmt.Sprintf("%s. Signed with AWS profile %q from JAWS profile %q", refusal.text, c.awsProfile, c.profile)}
}

// request signs and sends one request, and returns Beacon's answer.
func (c beaconClient) request(method, path string, body []byte) (int, []byte, error) {
	req, err := http.NewRequest(method, c.origin+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.region == "" {
		token := os.Getenv("JAWS_BEACON_TOKEN")
		if !beaconBearerToken.MatchString(token) {
			return 0, nil, errors.New("JAWS_BEACON_TOKEN must contain a valid local bearer token")
		}
		req.Header.Set("Authorization", "Bearer "+token)
	} else {
		ctx := req.Context()
		credentials, err := c.credentials(ctx)
		if err != nil {
			return 0, nil, err
		}
		hash := sha256.Sum256(body)
		if err := v4.NewSigner().SignHTTP(ctx, credentials, req, hex.EncodeToString(hash[:]), "execute-api", c.region, time.Now()); err != nil {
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
