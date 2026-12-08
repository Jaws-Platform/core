package main

import (
	_ "embed"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/provider/releasetooling"
)

//go:embed service-postgresql.schema.json
var servicePostgreSQLSchema []byte

func preparePostgreSQLTooling(dir string, variables map[string]any, review config.ToolingReview, out io.Writer) error {
	if err := validatePostgreSQLOperator(variables, review); err != nil {
		return err
	}
	variables["tooling_account"] = review.ToolingAccount
	if err := releasetooling.PreparePostgreSQL(dir, variables, review); err != nil {
		return err
	}
	_, err := fmt.Fprintf(out, "Prepared paused PostgreSQL Tooling for account %s and %d project worker(s) in %s. Installed identities and artifact copies remain unverified.\n", review.ToolingAccount, len(review.Projects), dir)
	return err
}

func validatePostgreSQLOperator(variables map[string]any, review config.ToolingReview) error {
	if err := validateToolingSettings("service-postgresql.schema.json", servicePostgreSQLSchema, variables); err != nil {
		return fmt.Errorf("invalid PostgreSQL Tooling operator settings: %w", err)
	}
	region := variables["region"].(string)
	registry := review.ToolingAccount + ".dkr.ecr." + region + ".amazonaws.com/"
	images := variables["images"].(map[string]any)
	for _, component := range []string{"beacon", "postgres", "worker"} {
		image := images[component].(string)
		repository, matchesRegistry := strings.CutPrefix(image, registry)
		name, _, _ := strings.Cut(repository, "@")
		if !matchesRegistry || len(name) < 2 || len(name) > 256 {
			return fmt.Errorf("images.%s must be in private ECR in the enrolled Tooling account and region, with a 2 to 256 character repository name", component)
		}
	}

	storage := variables["storage"].(map[string]any)
	filesystem := storage["filesystem_arn"].(string)
	storagePrefix := "arn:aws:s3files:" + region + ":" + review.ToolingAccount + ":file-system/"
	if !strings.HasPrefix(filesystem, storagePrefix) || !strings.HasPrefix(storage["access_point_arn"].(string), filesystem+"/access-point/") {
		return errors.New("storage must bind the exact S3 Files access point in the enrolled Tooling account and region")
	}
	if storage["linked_bucket"] == storage["fence_bucket"] || storage["linked_bucket"] == storage["backup_bucket"] || storage["fence_bucket"] == storage["backup_bucket"] {
		return errors.New("storage must bind distinct linked, writer grant, and backup buckets")
	}
	secrets := variables["secrets"].(map[string]any)
	secretPrefix := "arn:aws:secretsmanager:" + region + ":" + review.ToolingAccount + ":secret:"
	seenSecrets := map[string]bool{}
	for _, field := range []string{"database_url_arn", "server_pem_arn", "proxy_secret_arn"} {
		secret := secrets[field].(string)
		if !strings.HasPrefix(secret, secretPrefix) || seenSecrets[secret] {
			return fmt.Errorf("secrets.%s must bind a distinct secret in the enrolled Tooling account and region", field)
		}
		seenSecrets[secret] = true
	}
	return validatePostgreSQLProjects(variables["installation"].(string), variables["projects"].(map[string]any), review.Projects)
}

func validatePostgreSQLProjects(installation string, projects map[string]any, enrolled map[string]config.ReleaseProject) error {
	expected := slices.Sorted(maps.Keys(enrolled))
	if !slices.Equal(expected, slices.Sorted(maps.Keys(projects))) {
		return fmt.Errorf("projects must bind exactly the enrolled release projects: %s", strings.Join(expected, ", "))
	}
	idsByRole := map[string]string{}
	rolesByID := map[string]string{}
	for _, project := range expected {
		// The pinned module derives each Worker function and role name from the installation.
		if prefix := enrolled[project].NamePrefix; prefix != "" && !strings.HasPrefix(installation+"-worker-", prefix+"-") {
			return fmt.Errorf("installation must give the %s Worker names the enrolled prefix %q", project, prefix+"-")
		}
		operators := projects[project].(map[string]any)["operators"].(map[string]any)
		for _, id := range slices.Sorted(maps.Keys(operators)) {
			role := operators[id].(map[string]any)["arn"].(string)
			if (idsByRole[role] != "" && idsByRole[role] != id) || (rolesByID[id] != "" && rolesByID[id] != role) {
				return fmt.Errorf("projects.%s.operators must use consistent IAM role ARNs and unique role IDs", project)
			}
			idsByRole[role], rolesByID[id] = id, role
		}
	}
	return nil
}
