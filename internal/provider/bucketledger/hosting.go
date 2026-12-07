package bucketledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Jaws-Platform/core/internal/workload/bucket"
	"github.com/Jaws-Platform/core/internal/workload/hosting"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

func members(pair hosting.Pair) []bucket.Binding {
	return []bucket.Binding{pair.Site, pair.Origin}
}

func checkPair(pair hosting.Pair) error {
	site, origin := pair.Site, pair.Origin
	if site.Kind != hosting.Kind || origin.Kind != bucket.Kind || site.ID == "" || origin.ID == "" ||
		origin.HostingOwner != site.ID || site.HostingOwner != site.ID || site.Project != origin.Project ||
		site.Account != origin.Account || site.Environment != origin.Environment || site.PhysicalName != origin.PhysicalName ||
		site.StateKey != origin.StateKey || site.StateBucket != origin.StateBucket || site.StateRegion != origin.StateRegion ||
		site.StateKMSKey != origin.StateKMSKey {
		return errors.New("invalid coupled hosting ownership")
	}
	if site.OriginName == "" {
		if site.ReusedOrigin || site.Name != origin.Name || site.ID != origin.ID {
			return errors.New("invalid implicit hosting origin")
		}
	} else if site.OriginName != origin.Name || site.Name == origin.Name || site.ID == origin.ID {
		return errors.New("invalid declared hosting origin")
	}
	return nil
}

func (s *Store) ReserveHosting(ctx context.Context, plan hosting.Plan) error {
	if err := checkPair(plan.Pair); err != nil {
		return err
	}
	originBefore := plan.Pair.Origin
	originBefore.HostingOwner = ""
	// A consistent read after an uncertain transaction can span the next
	// transaction. A disagreement is safe to retry against the same binding.
	observe := func() (bool, error) {
		var previous string
		for _, b := range members(plan.Pair) {
			r, err := s.Lookup(ctx, b.Project, b.Kind, b.Name)
			if err != nil {
				return false, err
			}
			status := "absent"
			if r != nil {
				if b.Kind == bucket.Kind && plan.Pair.Site.ReusedOrigin && previous == "absent" &&
					r.Binding == originBefore && r.Status == bucket.Ready {
					return false, nil
				}
				if r.Binding != b || r.Status != bucket.Ready && r.Status != bucket.InFlight {
					return false, fmt.Errorf("%s name %q already belongs to an existing or retained binding", b.Kind, b.Name)
				}
				status = r.Status
			}
			if previous != "" && (previous != status ||
				previous == "absent" && b.Kind == bucket.Kind && plan.Pair.Site.ReusedOrigin) {
				return false, errors.New("coupled ownership changed during reconciliation; recheck")
			}
			previous = status
		}
		return previous != "absent", nil
	}
	if held, err := observe(); held || err != nil {
		return err
	}
	var writes []types.TransactWriteItem
	for i, b := range members(plan.Pair) {
		if i == 1 && plan.Pair.Site.ReusedOrigin {
			before, _ := json.Marshal(originBefore)
			after, _ := json.Marshal(b)
			writes = append(writes, types.TransactWriteItem{Update: &types.Update{
				TableName: s.table, Key: key(b.Project, b.Kind, "binding/"+b.Name),
				UpdateExpression:    aws.String("SET binding = :attached, phase = :inflight"),
				ConditionExpression: aws.String("binding = :standalone AND phase = :ready"),
				ExpressionAttributeValues: item{":attached": str(string(after)), ":standalone": str(string(before)),
					":ready": str(bucket.Ready), ":inflight": str(bucket.InFlight)},
			}})
			continue
		}
		limit := []int{plan.SiteLimit, plan.OriginLimit}[i]
		if limit <= 0 {
			return fmt.Errorf("%s creation paused by project quota %d", b.Kind, limit)
		}
		binding, _ := json.Marshal(b)
		row := key(b.Project, b.Kind, "binding/"+b.Name)
		row["binding"], row["phase"] = str(string(binding)), str(bucket.InFlight)
		writes = append(writes, types.TransactWriteItem{Put: &types.Put{
			TableName: s.table, Item: row, ConditionExpression: aws.String("attribute_not_exists(pk)"),
		}}, types.TransactWriteItem{Update: &types.Update{
			TableName: s.table, Key: key(b.Project, b.Kind, "quota"),
			UpdateExpression:          aws.String("ADD occupied :one"),
			ConditionExpression:       aws.String("attribute_not_exists(pk) OR (occupied >= :zero AND occupied < :limit)"),
			ExpressionAttributeValues: item{":one": num(1), ":zero": num(0), ":limit": num(limit)},
		}})
	}
	claims := []string{"hostname/" + plan.Spec.Hostname, "adopted-bucket/" + plan.Pair.Origin.PhysicalName}
	if plan.Spec.Previous.Distribution != "" {
		claims = append(claims, "distribution/"+plan.Spec.Previous.Distribution)
	}
	for _, id := range claims {
		writes = append(writes, types.TransactWriteItem{Put: &types.Put{
			TableName: s.table, Item: item{"pk": str(id), "sk": str("owner"), "binding": str(plan.Pair.Site.ID)},
			ConditionExpression: aws.String("attribute_not_exists(pk)"),
		}})
	}
	if err := s.transact(ctx, writes...); err != nil {
		if held, lookupErr := observe(); held && lookupErr == nil {
			return nil
		}
		for i, b := range members(plan.Pair) {
			if i == 1 && plan.Pair.Site.ReusedOrigin {
				continue
			}
			limit := []int{plan.SiteLimit, plan.OriginLimit}[i]
			if count, readErr := s.Usage(ctx, b.Project, b.Kind); readErr == nil && count >= limit {
				return fmt.Errorf("%s quota reached: %d occupied, limit %d", b.Kind, count, limit)
			}
		}
		return fmt.Errorf("reserve coupled hosting and origin: %w", err)
	}
	return nil
}

func (s *Store) ReadyHosting(ctx context.Context, pair hosting.Pair) error {
	return s.transitionHosting(ctx, pair, bucket.InFlight, bucket.Ready)
}

func (s *Store) RetainHosting(ctx context.Context, pair hosting.Pair) error {
	return s.transitionHosting(ctx, pair, bucket.Ready, bucket.Retained)
}

func (s *Store) transitionHosting(ctx context.Context, pair hosting.Pair, from, to string) error {
	if err := checkPair(pair); err != nil {
		return err
	}
	var writes []types.TransactWriteItem
	for _, b := range members(pair) {
		data, _ := json.Marshal(b)
		writes = append(writes, types.TransactWriteItem{Update: &types.Update{
			TableName: s.table, Key: key(b.Project, b.Kind, "binding/"+b.Name),
			UpdateExpression:          aws.String("SET phase = :next"),
			ConditionExpression:       aws.String("binding = :binding AND (phase = :previous OR phase = :next)"),
			ExpressionAttributeValues: item{":binding": str(string(data)), ":previous": str(from), ":next": str(to)},
		}})
	}
	return s.transact(ctx, writes...)
}
