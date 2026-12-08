package releasetooling

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"
)

//go:embed all:postgresql-v0.2.0
var postgresqlFiles embed.FS

//go:embed postgresql-release.json
var postgresqlReleaseJSON []byte

const postgresqlProviderConfig = `terraform {
  backend "s3" {
    encrypt             = true
    use_lockfile        = true
    allowed_account_ids = [var.tooling_account]
  }
}

variable "tooling_account" { type = string }
variable "region" { type = string }

provider "aws" {
  region              = var.region
  allowed_account_ids = [var.tooling_account]
}
`

type postgresqlReleasePin struct {
	Module struct {
		SHA256 string `json:"sha256"`
	} `json:"module"`
	Images map[string]struct {
		Digest string `json:"manifest_digest"`
	} `json:"images"`
	Proxy struct {
		SHA256 string `json:"sha256_base64"`
	} `json:"proxy"`
}

// PreparePostgreSQL snapshots the exact released module and a paused set of inputs.
func PreparePostgreSQL(dir string, variables map[string]any, review any) error {
	var release postgresqlReleasePin
	if err := json.Unmarshal(postgresqlReleaseJSON, &release); err != nil {
		return fmt.Errorf("read PostgreSQL Tooling release pin: %w", err)
	}
	images, _ := variables["images"].(map[string]any)
	for _, component := range []string{"beacon", "postgres", "worker"} {
		image, _ := images[component].(string)
		pin := release.Images[component].Digest
		if pin == "" || !strings.HasSuffix(image, "@"+pin) {
			return fmt.Errorf("images.%s must use the pinned manifest digest %s", component, pin)
		}
	}
	proxy, _ := variables["proxy_package"].(map[string]any)
	if release.Proxy.SHA256 == "" || proxy["sha256_base64"] != release.Proxy.SHA256 {
		return errors.New("proxy_package.sha256_base64 must match the pinned proxy release")
	}
	variables = maps.Clone(variables)
	variables["runtime_count"] = 0
	return prepare(dir, variables, review, func(bundle *os.Root) error {
		digest, err := copyModule(bundle, postgresqlFiles, "postgresql-v0.2.0")
		if err != nil {
			return err
		}
		if digest != release.Module.SHA256 {
			return errors.New("embedded PostgreSQL Tooling module differs from the pinned release digest")
		}
		if err := bundle.WriteFile("core.tf", []byte(postgresqlProviderConfig), 0600); err != nil {
			return err
		}
		return bundle.WriteFile("tooling-release.json", postgresqlReleaseJSON, 0600)
	})
}
