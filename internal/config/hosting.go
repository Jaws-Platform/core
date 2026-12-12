package config

import (
	"encoding/json"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

type HostingGrant struct {
	Site, URL, Hostname, ZoneID, ErrorPage, Deployment string
	Hosting, Origin                                    BucketGrant
	ExplicitOrigin                                     bool
}

func siteHostname(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" ||
		(u.Path != "" && u.Path != "/") || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return ""
	}
	if raw != "https://"+u.Host && raw != "https://"+u.Host+"/" {
		return ""
	}
	labels := strings.Split(u.Host, ".")
	if len(labels) < 2 || len(u.Host) > 253 {
		return ""
	}
	for _, label := range labels {
		if !dnsLabel.MatchString(label) {
			return ""
		}
	}
	if labels[len(labels)-1][0] < 'a' || labels[len(labels)-1][0] > 'z' {
		return ""
	}
	return u.Host
}

func (p *Platform) checkSiteHosting() error {
	for _, name := range slices.Sorted(maps.Keys(p.Offerings)) {
		off := p.Offerings[name]
		if off.Kind != "static-site" {
			continue
		}
		origin := p.Offerings[p.defaultOrigin(off)]
		if origin.Kind != "s3-bucket" || p.data["contract_version"] == "0.12.0" && !origin.SiteOrigin {
			return p.problem("infrastructure."+name+".origin", "select a registered s3-bucket offering eligible for this version")
		}
	}
	hostnames := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(p.Sites)) {
		entry := p.Sites[name]
		host := siteHostname(entry.URL)
		if entry.Hosting != nil && host == "" {
			return p.problem("site."+name+".url", "managed hosting requires an HTTPS root URL with a DNS hostname")
		}
		if previous := hostnames[host]; host != "" && previous != "" &&
			(entry.Hosting != nil || p.Sites[previous].Hosting != nil) {
			return p.problem("site."+name+".url", "hostname is already bound to %q", previous)
		}
		hostnames[host] = name
	}
	owners := map[string]string{}
	for _, project := range slices.Sorted(maps.Keys(p.Projects)) {
		site := p.Projects[project].Site
		if p.Sites[site].Hosting == nil {
			continue
		}
		if previous := owners[site]; previous != "" {
			return p.problem(p.projectPath(project)+".site", "managed site is already bound to project %q", previous)
		}
		owners[site] = project
	}
	return nil
}

func (p *Platform) HostingApprovalRequired(project, environment string) bool {
	grants := p.Projects[project].Grants
	return slices.Contains(grants["static-site"].ApprovalRequiredIn, environment) ||
		p.BucketApprovalRequired(project, environment)
}

func (p *Platform) ResolveHosting(proj *Project, name string) (HostingGrant, error) {
	grant, err := p.resolveInfrastructure(proj, name, proj.Resource[name].Uses)
	if err != nil {
		return HostingGrant{}, err
	}
	field := "resource." + name
	if grant.Kind != "static-site" {
		return HostingGrant{}, proj.problem(field+".uses", "select a static-site offering")
	}
	alias := p.Projects[proj.Name].Site
	site := p.Sites[alias]
	h := site.Hosting
	if h == nil || h.Resource != name || h.Environment != grant.Environment {
		return HostingGrant{}, proj.problem(field, "no owner hosting binding for this resource and environment")
	}
	var deployment string
	for name, op := range p.Projects[proj.Name].Deployments {
		switch p.Pipelines[op.Pipeline].Workload {
		case "private-site":
			return HostingGrant{}, proj.problem(field, "managed hosting is for public sites")
		case "site-publish":
			if deployment != "" {
				return HostingGrant{}, proj.problem(field, "managed hosting requires a single owner-bound publisher")
			}
			deployment = name
		}
	}
	origin, err := p.resolveHostingOrigin(proj, grant)
	if err != nil {
		return HostingGrant{}, err
	}
	return HostingGrant{Site: alias, URL: site.URL, Hostname: siteHostname(site.URL),
		ZoneID: h.ZoneID, ErrorPage: h.ErrorPage, Deployment: deployment, Hosting: grant, Origin: origin, ExplicitOrigin: proj.Resource[name].Origin != nil}, nil
}

func (p *Platform) defaultOrigin(off offering) string {
	if p.data["contract_version"] == "0.12.0" {
		var alias string
		_ = json.Unmarshal(off.Origin, &alias) // the versioned schema validated this value
		return alias
	}
	var origin struct{ Uses string }
	_ = json.Unmarshal(off.Origin, &origin)
	return origin.Uses
}

func (p *Platform) resolveHostingOrigin(proj *Project, site BucketGrant) (BucketGrant, error) {
	defaultAlias := p.defaultOrigin(p.Offerings[site.Offering])
	if p.data["contract_version"] == "0.12.0" {
		return p.resolveInfrastructure(proj, site.Name, defaultAlias)
	}
	ref := proj.Resource[site.Name].Origin
	if ref == nil {
		return p.resolveGrantedOffering(proj, site.Name, site.Name, defaultAlias, site.Offering)
	}
	field := "resource." + site.Name + ".origin"
	if ref.Resource == site.Name {
		return BucketGrant{}, proj.problem(field, "cannot reference the site itself")
	}
	declared, found := proj.Resource[ref.Resource]
	if !found || p.Offerings[declared.Uses].Kind != "s3-bucket" {
		return BucketGrant{}, proj.problem(field, "select a declared S3 bucket in this project")
	}
	if declared.Environment != site.Environment {
		return BucketGrant{}, proj.problem(field, "the origin must use the same environment as its site")
	}
	origin, err := p.ResolveBucket(proj, ref.Resource)
	if err != nil {
		return BucketGrant{}, err
	}
	return p.resolveGrantedOffering(proj, site.Name, origin.Name, origin.Offering, site.Offering)
}
