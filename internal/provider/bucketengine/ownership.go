package bucketengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail"
	trailtypes "github.com/aws/aws-sdk-go-v2/service/cloudtrail/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

type event struct {
	EventSource, EventName, ErrorCode, AWSRegion, RecipientAccountID string
	EventTime                                                        time.Time
	RequestParameters                                                struct{ BucketName string }
	UserIdentity                                                     struct {
		Type, ARN      string
		SessionContext struct{ SessionIssuer struct{ ARN string } }
	}
}

func (v event) forBucket(i Intent) bool {
	return v.EventSource == "s3.amazonaws.com" && v.ErrorCode == "" && v.RequestParameters.BucketName == i.PhysicalName && v.AWSRegion == i.Region && v.RecipientAccountID == i.Account && (v.EventName == "CreateBucket" || v.EventName == "DeleteBucket")
}

func (v event) proves(i Intent) bool {
	return v.forBucket(i) && v.EventName == "CreateBucket" && v.UserIdentity.Type == "AssumedRole" && v.UserIdentity.SessionContext.SessionIssuer.ARN == i.ProvisionRole && v.UserIdentity.ARN == sessionARN(i)
}

func tag(ctx context.Context, c *s3.Client, i Intent) (string, error) {
	r, err := c.GetBucketTagging(ctx, &s3.GetBucketTaggingInput{Bucket: &i.PhysicalName, ExpectedBucketOwner: &i.Account})
	if code(err, "NoSuchTagSet") {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	for _, t := range r.TagSet {
		if aws.ToString(t.Key) == "JAWSBinding" {
			v := aws.ToString(t.Value)
			if v == "" {
				return "", errors.New("empty protected binding tag")
			}
			return v, nil
		}
	}
	return "", nil
}

func prove(ctx context.Context, c clients, i Intent, tracked bool) error {
	liveTag, err := tag(ctx, c.bucket, i)
	if err != nil {
		return err
	}
	if liveTag != "" && liveTag != i.BindingID {
		if !tracked && competingCreate(ctx, c, i, liveTag) {
			return ErrNameTaken
		}
		return errors.New("conflicting bucket ownership tag; reconcile reservation")
	}
	if liveTag != i.BindingID {
		return errors.New("live bucket lacks the protected reservation tag; hold for owner reconciliation")
	}
	if tracked {
		return nil
	}
	if i.Region == "us-east-1" {
		return errors.New("us-east-1 requires recorded bucket state and a matching ownership tag; hold for owner reconciliation")
	}
	return proveCreate(ctx, c, i)
}

// The other reservation's live protected tag and latest CloudTrail create must
// independently identify the same session of the trusted provisioning role.
func competingCreate(ctx context.Context, c clients, i Intent, otherID string) bool {
	if !bindingID.MatchString(otherID) || otherID == i.BindingID || i.Region == "us-east-1" {
		return false
	}
	i.BindingID = otherID
	return proveCreate(ctx, c, i) == nil
}

func proveCreate(ctx context.Context, c clients, i Intent) error {
	// A live name or a tag alone cannot authorize import. Require the most
	// recent successful create/delete event to be our unique role session.
	p := cloudtrail.NewLookupEventsPaginator(cloudtrail.NewFromConfig(c.target), &cloudtrail.LookupEventsInput{LookupAttributes: []trailtypes.LookupAttribute{{AttributeKey: trailtypes.LookupAttributeKeyResourceName, AttributeValue: &i.PhysicalName}}})
	var last event
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return fmt.Errorf("cannot verify CloudTrail create; reconcile reservation: %w", err)
		}
		for _, row := range page.Events {
			var v event
			if err := json.Unmarshal([]byte(aws.ToString(row.CloudTrailEvent)), &v); err != nil {
				return err
			}
			if !v.forBucket(i) {
				continue
			}
			if v.EventTime.IsZero() {
				return errors.New("incomplete CloudTrail event")
			}
			if v.EventTime.Equal(last.EventTime) && v.proves(i) != last.proves(i) {
				return errors.New("ambiguous bucket creation history")
			}
			if v.EventTime.After(last.EventTime) {
				last = v
			}
		}
		// CloudTrail returns events newest first. Include the entire second
		// containing the newest create/delete to reject ambiguous ordering.
		if len(page.Events) > 0 && !last.EventTime.IsZero() && aws.ToTime(page.Events[len(page.Events)-1].EventTime).Before(last.EventTime) {
			break
		}
	}
	if !last.proves(i) {
		return errors.New("ownership unproven; hold reservation for CloudTrail delivery or owner reconciliation")
	}
	return nil
}
