// Package accountcontacts provides owner reads and scoped AWS member contact updates.
package accountcontacts

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/Jaws-Platform/core/internal/config"
	orgprovider "github.com/Jaws-Platform/core/internal/provider/awsorganization"
	"github.com/Jaws-Platform/core/internal/workload/awsorganization"
	"github.com/Jaws-Platform/core/internal/workload/contacts"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/account"
	accounttypes "github.com/aws/aws-sdk-go-v2/service/account/types"
	"github.com/aws/aws-sdk-go-v2/service/organizations"
	orgtypes "github.com/aws/aws-sdk-go-v2/service/organizations/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"
)

const accountService = "account.amazonaws.com"

func Observe(ctx context.Context, cfg aws.Config, b contacts.Binding, policy config.WorkforcePolicy) (awsorganization.Snapshot, contacts.Observed, error) {
	var empty awsorganization.Snapshot
	if err := b.Validate(); err != nil {
		return empty, nil, err
	}
	if err := b.ValidatePolicy(policy); err != nil {
		return empty, nil, err
	}
	cfg, err := freeze(ctx, cfg)
	if err != nil {
		return empty, nil, err
	}
	caller, err := sts.NewFromConfig(cfg).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return empty, nil, readError("verify AWS caller", err)
	}
	if aws.ToString(caller.Account) != b.ManagementID {
		return empty, nil, fmt.Errorf("AWS caller is outside the bound management account")
	}
	if err := awsorganization.AuthorizeReader(b.ReaderRoleARN, aws.ToString(caller.Arn)); err != nil {
		return empty, nil, err
	}

	org := organizations.NewFromConfig(cfg)
	topology, err := readTopology(ctx, org, b, policy)
	if err != nil {
		return empty, nil, err
	}
	client := account.NewFromConfig(cfg)
	observed := contacts.Observed{}
	for _, alias := range slices.Sorted(maps.Keys(b.Accounts)) {
		id := b.Accounts[alias]
		var target *string
		if id != b.ManagementID {
			target = &id
		}
		records, err := readAccount(ctx, client, target)
		if err != nil {
			return empty, nil, fmt.Errorf("contact observation for %q: %w", alias, err)
		}
		observed[id] = records
	}

	// Recheck membership and placement before using the reads, including any
	// alternate-contact 404s. A move or departing account invalidates the run.
	verified, err := readTopology(ctx, org, b, policy)
	if err != nil {
		return empty, nil, err
	}
	if !reflect.DeepEqual(topology, verified) {
		return empty, nil, fmt.Errorf("AWS organization or account placement changed during contact observation")
	}
	// The full observation can be slow in a large organization. Check the
	// selected member again at the end of the scan before relying on it.
	if a := b.Operation; a != nil && a.AccountID != b.ManagementID && observed[a.AccountID] != nil {
		final, err := readAccount(ctx, client, &a.AccountID)
		if err != nil {
			return empty, nil, err
		}
		if !reflect.DeepEqual(final, observed[a.AccountID]) {
			return empty, nil, errors.New("member contacts changed during observation")
		}
	}
	return verified, observed, nil
}

func readTopology(ctx context.Context, org *organizations.Client, b contacts.Binding, policy config.WorkforcePolicy) (awsorganization.Snapshot, error) {
	var empty awsorganization.Snapshot
	actual, err := orgprovider.Observe(ctx, org, b.OrganizationID, b.ManagementID, policy)
	if err != nil {
		return empty, readError("observe bound AWS organization and OU ancestry", err)
	}
	if _, err := contacts.VerifyTargets(policy, b, actual); err != nil {
		return empty, err
	}
	for _, id := range b.Accounts {
		if id != b.ManagementID {
			if err := verifyTrustedAccess(ctx, org, actual.AllFeatures); err != nil {
				return empty, err
			}
			break
		}
	}
	return actual, nil
}

func verifyTrustedAccess(ctx context.Context, org *organizations.Client, allFeatures bool) error {
	if !allFeatures {
		return fmt.Errorf("centralized member contact reads require AWS Organizations all features")
	}
	services, err := orgprovider.Collect(ctx, "list trusted AWS services",
		organizations.NewListAWSServiceAccessForOrganizationPaginator(org, &organizations.ListAWSServiceAccessForOrganizationInput{}),
		func(page *organizations.ListAWSServiceAccessForOrganizationOutput) []orgtypes.EnabledServicePrincipal {
			return page.EnabledServicePrincipals
		})
	if err != nil {
		return readError("verify AWS Account Management trusted access", err)
	}
	for _, service := range services {
		if aws.ToString(service.ServicePrincipal) == accountService {
			return nil
		}
	}
	return fmt.Errorf("centralized member contact reads require AWS Account Management trusted access")
}

func readAccount(ctx context.Context, client *account.Client, id *string) (map[config.ContactRole]config.ContactFields, error) {
	primary, err := client.GetContactInformation(ctx, &account.GetContactInformationInput{AccountId: id})
	if err != nil {
		return nil, readError("read primary contact", err)
	}
	if primary.ContactInformation == nil {
		return nil, fmt.Errorf("AWS returned no primary contact record")
	}
	records := map[config.ContactRole]config.ContactFields{config.Primary: primaryFields(*primary.ContactInformation)}
	for _, role := range config.ContactRoles() {
		if role == config.Primary {
			continue
		}
		kind := accounttypes.AlternateContactType(strings.ToUpper(string(role)))
		result, err := client.GetAlternateContact(ctx, &account.GetAlternateContactInput{AccountId: id, AlternateContactType: kind})
		var absent *accounttypes.ResourceNotFoundException
		switch {
		case errors.As(err, &absent):
			records[role] = nil
		case err != nil:
			return nil, readError("read "+string(role)+" contact", err)
		case result.AlternateContact == nil || !strings.EqualFold(string(result.AlternateContact.AlternateContactType), string(kind)):
			return nil, fmt.Errorf("AWS returned a missing or inconsistent %s contact record", role)
		default:
			data := result.AlternateContact
			records[role] = fields(map[string]*string{
				"name": data.Name, "title": data.Title, "email": data.EmailAddress, "phone": data.PhoneNumber,
			})
		}
	}
	return records, nil
}

func primaryFields(c accounttypes.ContactInformation) config.ContactFields {
	return fields(map[string]*string{
		"full_name": c.FullName, "phone": c.PhoneNumber, "company_name": c.CompanyName, "website_url": c.WebsiteUrl,
		"address.line1": c.AddressLine1, "address.line2": c.AddressLine2, "address.line3": c.AddressLine3,
		"address.city": c.City, "address.postal_code": c.PostalCode, "address.country_code": c.CountryCode,
		"address.state_or_region": c.StateOrRegion, "address.district_or_county": c.DistrictOrCounty,
	})
}

func fields(values map[string]*string) config.ContactFields {
	out := config.ContactFields{}
	for field, value := range values {
		if value != nil {
			out[field] = *value
		}
	}
	return out
}

func readError(operation string, err error) error {
	// Service and transport error messages can echo customer request data.
	var api smithy.APIError
	if errors.As(err, &api) {
		switch api.ErrorCode() {
		case "AccessDenied", "AccessDeniedException", "ExpiredToken", "ExpiredTokenException", "ValidationException",
			"ResourceNotFoundException", "TooManyRequestsException", "ThrottlingException", "InternalServerException":
			return fmt.Errorf("%s failed (%s)", operation, api.ErrorCode())
		}
	}
	return fmt.Errorf("%s failed", operation)
}
