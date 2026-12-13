package accountcontacts

import (
	"context"
	"errors"
	"strings"

	"github.com/Jaws-Platform/core/internal/config"
	"github.com/Jaws-Platform/core/internal/workload/awsorganization"
	"github.com/Jaws-Platform/core/internal/workload/contacts"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/account"
	"github.com/aws/aws-sdk-go-v2/service/account/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

// Freeze the credentials used for STS so an expiring or rotating provider
// cannot silently switch principals between authorization and the request.
func freeze(ctx context.Context, cfg aws.Config) (aws.Config, error) {
	creds, err := cfg.Credentials.Retrieve(ctx)
	if err != nil {
		return aws.Config{}, errors.New("retrieve contact role credentials failed")
	}
	cfg.Credentials = credentials.NewStaticCredentialsProvider(creds.AccessKeyID, creds.SecretAccessKey, creds.SessionToken)
	return cfg, nil
}

// OpenWriter exposes just one member and one contact type. Only the workload
// may retry, after independent observation and a check of the saved plan.
func OpenWriter(ctx context.Context, cfg aws.Config, b contacts.Binding) (func(context.Context, config.ContactFields) error, error) {
	if err := b.ValidateAuthority(); err != nil {
		return nil, err
	}
	cfg, err := freeze(ctx, cfg)
	if err != nil {
		return nil, err
	}
	a := *b.Operation
	caller, err := sts.NewFromConfig(cfg).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil || aws.ToString(caller.Account) != b.ManagementID ||
		awsorganization.AuthorizeReader(a.WriterRoleARN, aws.ToString(caller.Arn)) != nil {
		return nil, errors.New("AWS caller does not match bound contact writer")
	}
	client := account.NewFromConfig(cfg, func(o *account.Options) { o.Retryer = aws.NopRetryer{} })
	return func(ctx context.Context, f config.ContactFields) error {
		if len(f) == 0 {
			return errors.New("refusing empty contact replacement")
		}
		var err error
		if a.Role == config.Primary {
			value := func(key string) *string {
				if v, ok := f[key]; ok {
					return &v
				}
				return nil
			}
			info := &types.ContactInformation{
				FullName: value("full_name"), PhoneNumber: value("phone"), CompanyName: value("company_name"), WebsiteUrl: value("website_url"),
				AddressLine1: value("address.line1"), AddressLine2: value("address.line2"), AddressLine3: value("address.line3"),
				City: value("address.city"), PostalCode: value("address.postal_code"), CountryCode: value("address.country_code"),
				StateOrRegion: value("address.state_or_region"), DistrictOrCounty: value("address.district_or_county"),
			}
			_, err = client.PutContactInformation(ctx, &account.PutContactInformationInput{AccountId: &a.AccountID, ContactInformation: info})
		} else {
			_, err = client.PutAlternateContact(ctx, &account.PutAlternateContactInput{
				AccountId: &a.AccountID, AlternateContactType: types.AlternateContactType(strings.ToUpper(string(a.Role))),
				Name: aws.String(f["name"]), Title: aws.String(f["title"]), EmailAddress: aws.String(f["email"]), PhoneNumber: aws.String(f["phone"]),
			})
		}
		if err != nil {
			return readError("write member contact", err)
		}
		return nil
	}, nil
}
